package daemon

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Run an app as another Windows account (run_as, issue #231). This file is the
// part that needs no Win32 call, so it builds and is tested on every OS: the
// credential store and the checks before a start. The Win32 parts (sealing
// with DPAPI, LogonUser, the primary token) are in runas_windows.go.
// See docs/knowledge-base/pm2go-run-as.md.

// ErrNoCredential is returned when no password is stored for an account.
var ErrNoCredential = errors.New("no stored credential")

// maxPassword is the longest password accepted; Windows allows 127.
const maxPassword = 256

// credSealer protects a secret on disk. The Windows build seals with DPAPI;
// tests use a fake one. Nil where the platform has none.
type credSealer interface {
	seal(plain, entropy []byte) ([]byte, error)
	open(sealed, entropy []byte) ([]byte, error)
}

// Seams of the store. Tests replace them.
var (
	runAsSealer   credSealer = platformSealer() // nil outside Windows
	credDirFn                = func() string { return filepath.Join(common.Home(), "credentials") }
	secureCredDir            = platformSecureDir // restricts the directory to SYSTEM and Administrators
)

// errRunAsPlatform is the refusal on a system without run_as.
var errRunAsPlatform = errors.New("run_as is only supported on Windows (use uid and gid on Linux)")

// credFile is the file of one account. The name is a hash, so no account name
// has to be a safe file name; the account is also inside, to list it.
type credFile struct {
	Account string `json:"account"` // as the operator typed it
	Key     string `json:"key"`
	Sealed  string `json:"sealed"` // base64 of the sealed password
}

func credPath(a common.Account) string {
	sum := sha256.Sum256([]byte(a.Key()))
	return filepath.Join(credDirFn(), hex.EncodeToString(sum[:16])+".cred")
}

// credEntropy binds a sealed password to its account: a file copied to the
// name of another account does not open.
func credEntropy(a common.Account) []byte { return []byte("pm2go run_as v1\x00" + a.Key()) }

func parseRunAs(account string) (common.Account, error) {
	a, err := common.ParseAccount(account)
	if err != nil {
		return a, fmt.Errorf("run_as %q: %w", account, err)
	}
	return a, nil
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// StoreCredential seals the password of an account and saves it on this
// host. It replaces an earlier one. The password is not kept after the call.
func StoreCredential(account string, password []byte) error {
	if runAsSealer == nil {
		return errRunAsPlatform
	}
	a, err := parseRunAs(account)
	if err != nil {
		return err
	}
	switch {
	case len(password) == 0:
		return errors.New("the password is empty")
	case len(password) > maxPassword:
		return fmt.Errorf("the password is longer than %d bytes", maxPassword)
	case strings.ContainsRune(string(password), 0):
		return errors.New("the password contains a NUL byte")
	}
	dir := credDirFn()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := secureCredDir(dir); err != nil {
		return fmt.Errorf("restrict %s to administrators: %w", dir, err)
	}
	sealed, err := runAsSealer.seal(password, credEntropy(a))
	if err != nil {
		return fmt.Errorf("seal the password: %w", err)
	}
	data, err := json.Marshal(credFile{Account: account, Key: a.Key(), Sealed: base64.StdEncoding.EncodeToString(sealed)})
	if err != nil {
		return err
	}
	path := credPath(a)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// loadCredential returns the stored password of an account. The caller zeroes
// it after use.
func loadCredential(a common.Account) ([]byte, error) {
	if runAsSealer == nil {
		return nil, errRunAsPlatform
	}
	data, err := os.ReadFile(credPath(a))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w for %s: run `pm2go credential set %s` in an elevated shell", ErrNoCredential, a, a)
	}
	if err != nil {
		return nil, err
	}
	var f credFile
	if err := json.Unmarshal(data, &f); err != nil || f.Key != a.Key() {
		return nil, fmt.Errorf("credential file of %s is damaged: run `pm2go credential set %s` again", a, a)
	}
	sealed, err := base64.StdEncoding.DecodeString(f.Sealed)
	if err != nil {
		return nil, fmt.Errorf("credential file of %s is damaged: run `pm2go credential set %s` again", a, a)
	}
	pw, err := runAsSealer.open(sealed, credEntropy(a))
	if err != nil {
		return nil, fmt.Errorf("open the stored credential of %s (it was made on another machine, or the file was changed): run `pm2go credential set %s` again: %w", a, a, err)
	}
	return pw, nil
}

// HasCredential reports whether a password is stored for the account, without
// opening it.
func HasCredential(account string) (bool, error) {
	a, err := parseRunAs(account)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(credPath(a))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// DeleteCredential removes the stored password of an account. It reports
// whether there was one.
func DeleteCredential(account string) (bool, error) {
	a, err := parseRunAs(account)
	if err != nil {
		return false, err
	}
	err = os.Remove(credPath(a))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// ListCredentials returns the accounts that have a stored password, sorted.
// Names only: the passwords are not opened.
func ListCredentials() ([]string, error) {
	ents, err := os.ReadDir(credDirFn())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() || filepath.Ext(e.Name()) != ".cred" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(credDirFn(), e.Name()))
		if err != nil {
			continue
		}
		var f credFile
		if json.Unmarshal(data, &f) == nil && f.Account != "" {
			out = append(out, f.Account)
		}
	}
	sort.Strings(out)
	return out, nil
}

// VerifyCredential logs the account on with its stored password, and says why
// not when that fails. Windows only.
func VerifyCredential(account string) error {
	a, err := parseRunAs(account)
	if err != nil {
		return err
	}
	pw, err := loadCredential(a)
	if err != nil {
		return err
	}
	defer zero(pw)
	return verifyLogon(a, pw)
}

// checkRunAs is the start-time check of run_as: right system, a stored
// credential. It runs before anything is started, so a missing password is an
// error at start and not a failure at the first restart.
func checkRunAs(goos string, cfg common.AppConfig, has func(string) (bool, error)) error {
	if cfg.RunAs == "" || cfg.IsMonitor() {
		return nil
	}
	if goos != "windows" {
		return fmt.Errorf("%q: %w", cfg.Name, errRunAsPlatform)
	}
	if _, err := parseRunAs(cfg.RunAs); err != nil {
		return fmt.Errorf("%q: %w", cfg.Name, err)
	}
	ok, err := has(cfg.RunAs)
	if err != nil {
		return fmt.Errorf("%q: run_as %q: %w", cfg.Name, cfg.RunAs, err)
	}
	if !ok {
		return fmt.Errorf("%q: run_as %q: %w: run `pm2go credential set %s` in an elevated shell", cfg.Name, cfg.RunAs, ErrNoCredential, cfg.RunAs)
	}
	return nil
}

// runAsPreflight is checkRunAs for this host.
func runAsPreflight(cfg common.AppConfig) error {
	return checkRunAs(runtime.GOOS, cfg, HasCredential)
}

// releaseCred closes the logon token a command was prepared with (Windows;
// a no-op elsewhere). It is safe to call more than once.
func releaseCred(cmd *exec.Cmd) { releaseCredPlatform(cmd) }

// userEnvKeys are the variables that describe the account and not the machine.
// The child gets them from its own account, not from the daemon (which is
// usually LocalSystem), unless the app sets them itself.
var userEnvKeys = []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "USERNAME", "USERDOMAIN", "HOMEDRIVE", "HOMEPATH"}

// mergeUserEnv replaces the per-user variables of env with the ones of the
// account (userEnv, NAME=value entries). Names compare without case, as
// Windows does. A name in explicit (set by the app's env or env_file) stays.
func mergeUserEnv(env, userEnv []string, explicit map[string]bool) []string {
	isUser := map[string]bool{}
	for _, k := range userEnvKeys {
		isUser[k] = true
	}
	skip := map[string]bool{}
	for k := range explicit {
		skip[strings.ToUpper(k)] = true
	}
	out := make([]string, 0, len(env)+len(userEnvKeys))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k = strings.ToUpper(k); isUser[k] && !skip[k] {
			continue
		}
		out = append(out, kv)
	}
	for _, kv := range userEnv {
		k, _, _ := strings.Cut(kv, "=")
		if k = strings.ToUpper(k); isUser[k] && !skip[k] {
			out = append(out, kv)
		}
	}
	return out
}
