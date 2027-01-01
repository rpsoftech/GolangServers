package whatsapp_interfaces

import (
	"encoding/json"
	"log/slog"
)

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
