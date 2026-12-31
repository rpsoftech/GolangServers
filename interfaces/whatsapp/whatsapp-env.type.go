package whatsapp_interfaces

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rpsoftech/golang-servers/env"
	"github.com/rpsoftech/golang-servers/validator"
)

type (
	EnvInterface struct {
		ALLOW_LOCAL_NO_AUTH      bool `json:"ALLOW_LOCAL_NO_AUTH" validate:"boolean"`
		AUTO_CONNECT_TO_WHATSAPP bool `json:"AUTO_CONNECT_TO_WHATSAPP" validate:"boolean"`
		OPEN_BROWSER_FOR_SCAN    bool `json:"OPEN_BROWSER_FOR_SCAN" validate:"boolean"`
	}
	// WebhookConfig says where one number's messages are reported.
	WebhookConfig struct {
		// PortalURL is the portal's address without a path, such as
		// https://portal.example.com.
		PortalURL string `json:"portalUrl"`
		// Secret goes out in the X-Webhook-Secret header. Never log it.
		Secret string `json:"secret"`
		// GroupMessages reports messages in groups and lets callers send to
		// groups. Off when missing.
		GroupMessages bool `json:"groupMessages,omitempty"`
	}
	// IServerConfig is shared between HTTP handlers and whatsmeow event
	// goroutines. Access Tokens and JID only through the methods below.
	IServerConfig struct {
		mu     sync.RWMutex
		Tokens map[string]string `json:"tokens" validate:"required"`
		JID    map[string]string `json:"JID"`
		// Webhooks maps a token to its webhook. A token without one reports
		// nothing. The server never changes them.
		Webhooks map[string]WebhookConfig `json:"webhooks,omitempty"`
		// webhooksInFile is the webhooks value as an admin typed it. Save
		// writes it back, so an entry with a mistake is not lost.
		webhooksInFile json.RawMessage
		// historySync has the tokens an admin set to true or false. Save writes
		// historySyncInFile, the value as typed.
		historySync       map[string]bool
		historySyncInFile json.RawMessage
		configFilePath    string `json:"-"`
	}
)

func ReadConfigFileAndReturniserverConfig(configFilePath string) *IServerConfig {
	config := new(IServerConfig)

	dat, err := os.ReadFile(configFilePath)
	env.Check(err)
	// A value of the wrong type is left out and does not stop the server.
	err = json.Unmarshal(dat, config)
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) {
		if field, _, _ := strings.Cut(wrongType.Field, "."); field != "webhooks" {
			log.Printf("[config] a value in %q has the wrong type and is ignored", field)
		}
	}
	config.readWebhooks(dat)
	config.readHistorySync(dat)
	if errs := validator.Validator.Validate(config); len(errs) > 0 {
		panic(fmt.Errorf("CONFIG_ERROR %#v", errs))
	}
	if config.JID == nil {
		config.JID = make(map[string]string)
	}
	config.configFilePath = configFilePath
	return config
}

// readWebhooks reads the webhooks entry by entry, so a mistake in one does not
// touch the others. Mistakes are logged without the value: it may be a secret.
func (sc *IServerConfig) readWebhooks(dat []byte) {
	var file struct {
		Webhooks json.RawMessage `json:"webhooks"`
	}
	sc.Webhooks = nil
	if json.Unmarshal(dat, &file) != nil || len(file.Webhooks) == 0 || string(file.Webhooks) == "null" {
		return
	}
	sc.webhooksInFile = file.Webhooks
	var entries map[string]json.RawMessage
	if json.Unmarshal(file.Webhooks, &entries) != nil {
		log.Print("[config] webhooks must be an object with one entry per token: all webhooks are off")
		return
	}
	sc.Webhooks = make(map[string]WebhookConfig, len(entries))
	for token, entry := range entries {
		var webhook WebhookConfig
		if json.Unmarshal(entry, &webhook) != nil {
			log.Printf("[config] webhooks: the entry of token %s is off: it must be an object with the texts portalUrl and secret, and groupMessages, if there, true or false", MaskToken(token))
			continue
		}
		sc.Webhooks[token] = webhook
	}
}

// readHistorySync reads who gets the old messages of the phone. Only a plain
// false turns it off; any other mistake leaves it on.
func (sc *IServerConfig) readHistorySync(dat []byte) {
	var file struct {
		HistorySync json.RawMessage `json:"historySync"`
	}
	sc.historySync = nil
	if json.Unmarshal(dat, &file) != nil || len(file.HistorySync) == 0 || string(file.HistorySync) == "null" {
		return
	}
	sc.historySyncInFile = file.HistorySync
	var entries map[string]json.RawMessage
	if json.Unmarshal(file.HistorySync, &entries) != nil {
		slog.Error("[config] historySync must be an object with true or false per token: history sync stays on for all")
		return
	}
	sc.historySync = make(map[string]bool, len(entries))
	for token, entry := range entries {
		on := true
		if json.Unmarshal(entry, &on) != nil {
			slog.Error("[config] historySync must be true or false: it stays on", "token", MaskToken(token))
			continue
		}
		if _, known := sc.Tokens[token]; !known {
			slog.Error("[config] historySync has a token that is not in tokens", "token", MaskToken(token))
		}
		sc.historySync[token] = on
	}
}

// MaskToken hides most of an API token so it can be logged. A short token is
// hidden completely.
func MaskToken(token string) string {
	const visible = 4
	if len(token) <= visible {
		return "***"
	}
	return token[:visible] + "***"
}

func (sc *IServerConfig) GetConfigPath() string {
	return sc.configFilePath
}
func (sc *IServerConfig) SetConfigPath(path string) *IServerConfig {
	sc.configFilePath = path
	return sc
}

// GetToken returns the value stored for token and whether the token exists.
func (sc *IServerConfig) GetToken(token string) (string, bool) {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	value, ok := sc.Tokens[token]
	return value, ok
}

// AddToken stores token with value. It returns false if the token already exists.
func (sc *IServerConfig) AddToken(token string, value string) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if _, ok := sc.Tokens[token]; ok {
		return false
	}
	sc.Tokens[token] = value
	return true
}

// TokensSnapshot returns a copy of the token map that is safe to range over.
func (sc *IServerConfig) TokensSnapshot() map[string]string {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	tokens := make(map[string]string, len(sc.Tokens))
	for k, v := range sc.Tokens {
		tokens[k] = v
	}
	return tokens
}

// WebhooksSnapshot returns a copy of the webhook map that is safe to range over.
func (sc *IServerConfig) WebhooksSnapshot() map[string]WebhookConfig {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return maps.Clone(sc.Webhooks)
}

// GroupMessagesOn reports whether token may use groups. Without a config or an
// entry for token it may not.
func (sc *IServerConfig) GroupMessagesOn(token string) bool {
	if sc == nil {
		return false
	}
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return sc.Webhooks[token].GroupMessages
}

// HistorySyncOn reports whether token gets the old messages of the phone after a
// QR scan. It does unless the config says false.
func (sc *IServerConfig) HistorySyncOn(token string) bool {
	if sc == nil {
		return true
	}
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	on, set := sc.historySync[token]
	return on || !set
}

func (sc *IServerConfig) GetJID(token string) string {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return sc.JID[token]
}

func (sc *IServerConfig) SetJID(token string, jid string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.JID[token] = jid
}

func (sc *IServerConfig) DeleteJID(token string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	delete(sc.JID, token)
}

// Save writes the config file. A failure is logged and does not stop the
// server: the values stay in memory and the next Save writes them. Save holds
// the write lock for the whole marshal and write so concurrent saves cannot
// interleave on disk.
func (sc *IServerConfig) Save() {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	webhooks := sc.webhooksInFile
	if webhooks == nil && len(sc.Webhooks) > 0 {
		var err error
		if webhooks, err = json.Marshal(sc.Webhooks); err != nil {
			log.Printf("[config] save failed: %v", err)
			return
		}
	}
	byteJson, err := json.MarshalIndent(struct {
		Tokens      map[string]string `json:"tokens"`
		JID         map[string]string `json:"JID"`
		Webhooks    json.RawMessage   `json:"webhooks,omitempty"`
		HistorySync json.RawMessage   `json:"historySync,omitempty"`
	}{sc.Tokens, sc.JID, webhooks, sc.historySyncInFile}, "", "    ")
	if err != nil {
		log.Printf("[config] save failed: %v", err)
		return
	}
	if err := replaceFile(sc.configFilePath, byteJson); err != nil {
		log.Printf("[config] save failed, the file is not up to date: %v", err)
	}
}

// replaceFile writes data to a temporary file next to path and renames it, so
// a crash or a full disk never leaves a file that is cut short. Where the
// folder does not allow that (no right to create files in it, or path is a
// mount of a single file), it writes in place.
func replaceFile(path string, data []byte) error {
	// A rename would replace a link and not the file behind it.
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	// A new file is for the owner only: it holds the API tokens.
	mode := os.FileMode(0600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if errors.Is(err, os.ErrPermission) {
		return os.WriteFile(path, data, mode)
	}
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		// The disk had room for a full copy, so writing in place is safe
		// enough once the copy is gone.
		os.Remove(tmp.Name())
		return os.WriteFile(path, data, mode)
	}
	return nil
}
