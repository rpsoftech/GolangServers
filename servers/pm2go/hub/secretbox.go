package hub

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Encryption of stored secrets at rest, see docs/knowledge-base/pm2go-secrets.md.
//
// Settings that hold secrets (alert channel tokens, SMTP passwords, webhook
// signing secrets, heartbeat URLs) are stored in the settings table as
// "enc:v1:<base64url(nonce|ciphertext)>", AES-256-GCM with the setting key as
// additional data, so a value cannot be moved to another setting. The key comes
// from PMGO_SECRET_KEY, PMGO_SECRET_KEY_FILE or <home>/secret.key.

const (
	// SecretKeyEnv holds the key itself (64 hex characters or base64 of 32 bytes).
	SecretKeyEnv = "PMGO_SECRET_KEY"
	// SecretKeyFileEnv names a file that holds the key in the same format.
	SecretKeyFileEnv = "PMGO_SECRET_KEY_FILE"
	// SecretKeyFileName is the default key file inside the hub home.
	SecretKeyFileName = "secret.key"

	secretPrefix = "enc:v1:"
	secretCheck  = "pm2go-secrets-v1" // sealed into secret_meta so a wrong key is found at start
)

// secretSettings are the settings-table keys whose whole value is encrypted.
var secretSettings = map[string]bool{
	settingChannels:    true, // channel tokens, SMTP passwords, webhook URLs and signing secrets
	settingOps:         true, // heartbeat URL (holds a token)
	setBackupHeartbeat: true, // backup heartbeat URL (holds a token)
	settingOIDC:        true, // single sign-on client secret (oidc.go)
}

// ErrSecretKey is wrapped by every error about a missing, malformed or wrong key.
var ErrSecretKey = errors.New("secret key")

// secretBox seals and opens values with AES-256-GCM.
type secretBox struct{ aead cipher.AEAD }

func newSecretBox(key []byte) (*secretBox, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("%w: need 32 bytes, got %d", ErrSecretKey, len(key))
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	return &secretBox{aead: g}, nil
}

// seal encrypts plain; aad binds the value to its setting name.
func (b *secretBox) seal(plain []byte, aad string) string {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		panic(err) // the system random source failing is not recoverable
	}
	out := b.aead.Seal(nonce, nonce, plain, []byte(aad))
	return secretPrefix + base64.RawURLEncoding.EncodeToString(out)
}

// open reverses seal. A wrong key or a changed value fails.
func (b *secretBox) open(s, aad string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, secretPrefix))
	if err != nil || len(raw) < b.aead.NonceSize()+b.aead.Overhead() {
		return nil, fmt.Errorf("%w: stored value is damaged", ErrSecretKey)
	}
	n := b.aead.NonceSize()
	plain, err := b.aead.Open(nil, raw[:n], raw[n:], []byte(aad))
	if err != nil {
		return nil, fmt.Errorf("%w: cannot decrypt (wrong key or damaged value)", ErrSecretKey)
	}
	return plain, nil
}

func isSealed(s string) bool { return strings.HasPrefix(s, secretPrefix) }

// ParseSecretKey accepts 64 hex characters or base64 (standard or URL, padded
// or not) of exactly 32 bytes. Generate one with: openssl rand -hex 32
func ParseSecretKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, fmt.Errorf("%w: must be 32 random bytes as 64 hex characters or base64 (generate with: openssl rand -hex 32)", ErrSecretKey)
}

// GenerateSecretKey returns a new random key as 64 hex characters.
func GenerateSecretKey() string {
	return randHex(32)
}

// secretKeySource says where a key was found.
type secretKeySource struct {
	key  []byte
	from string // human readable: "PMGO_SECRET_KEY", a file path
	file string // path when the key lives in a file
}

// findSecretKey looks for the key in the environment, PMGO_SECRET_KEY_FILE and
// <home>/secret.key, in that order. found is false when there is none.
func findSecretKey(home string) (src secretKeySource, found bool, err error) {
	if v := strings.TrimSpace(os.Getenv(SecretKeyEnv)); v != "" {
		k, err := ParseSecretKey(v)
		if err != nil {
			return src, false, fmt.Errorf("%s: %w", SecretKeyEnv, err)
		}
		return secretKeySource{key: k, from: SecretKeyEnv}, true, nil
	}
	path := strings.TrimSpace(os.Getenv(SecretKeyFileEnv))
	explicit := path != ""
	if !explicit {
		path = filepath.Join(home, SecretKeyFileName)
	}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		k, err := ParseSecretKey(string(b))
		if err != nil {
			return src, false, fmt.Errorf("%s: %w", path, err)
		}
		return secretKeySource{key: k, from: path, file: path}, true, nil
	case os.IsNotExist(err) && !explicit:
		return src, false, nil
	default:
		return src, false, fmt.Errorf("%w: cannot read key file %s: %v", ErrSecretKey, path, err)
	}
}

// secretMeta reads the key check value; ok is false before the first start with a key.
func secretMeta(db *sql.DB) (check string, ok bool, err error) {
	err = db.QueryRow(`SELECT check_value FROM secret_meta WHERE id=1`).Scan(&check)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return check, err == nil, err
}

// errNoKey explains how to give the hub its key.
func errNoKey(home string) error {
	return fmt.Errorf("%w: this hub database holds encrypted secrets but no key was found. Set %s (or %s) to the key that was used, or put it in %s. A backup does not contain the key: restore it from your key store", ErrSecretKey, SecretKeyEnv, SecretKeyFileEnv, filepath.Join(home, SecretKeyFileName))
}

func errWrongKey(from string) error {
	return fmt.Errorf("%w: the key from %s does not match this hub database (wrong key). Use the key the database was encrypted with, or restore it from your key store", ErrSecretKey, from)
}

// CheckSecretKeyFor tells whether the key in the environment or the home
// matches the database at dbPath (opened read-only). Nil when the database has
// no encrypted secrets yet. Used by restore and by --check-config.
func CheckSecretKeyFor(home, dbPath string) error {
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer db.Close()
	check, ok, err := secretMeta(db)
	if err != nil || !ok {
		return nil // no table (older schema) or no key set yet: nothing to match
	}
	src, found, err := findSecretKey(home)
	if err != nil {
		return err
	}
	if !found {
		return errNoKey(home)
	}
	box, err := newSecretBox(src.key)
	if err != nil {
		return err
	}
	if _, err := box.open(check, "secret_meta"); err != nil {
		return errWrongKey(src.from)
	}
	return nil
}

// loadSecretBox is called by OpenStore after the migrations. With a verifier in
// the database the key must be there and must fit. Without one (first start,
// or a database from before encryption) it uses the key it finds, or creates
// <home>/secret.key, then seals the existing plain secret settings.
func loadSecretBox(db *sql.DB, home string) (*secretBox, error) {
	check, hasMeta, err := secretMeta(db)
	if err != nil {
		return nil, err
	}
	src, found, err := findSecretKey(home)
	if err != nil {
		return nil, err
	}
	if hasMeta {
		if !found {
			return nil, errNoKey(home)
		}
		box, err := newSecretBox(src.key)
		if err != nil {
			return nil, err
		}
		if _, err := box.open(check, "secret_meta"); err != nil {
			return nil, errWrongKey(src.from)
		}
		return box, sealPlainSettings(db, box)
	}
	if !found {
		if src, err = createKeyFile(home); err != nil {
			return nil, err
		}
	}
	box, err := newSecretBox(src.key)
	if err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := sealPlainSettingsTx(tx, box); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO secret_meta(id,check_value,created_at) VALUES(1,?,?)`,
		box.seal([]byte(secretCheck), "secret_meta"), time.Now().UnixMilli()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return box, nil
}

// createKeyFile makes <home>/secret.key (mode 0600) on the first start. If
// another process won the race its key is used.
func createKeyFile(home string) (secretKeySource, error) {
	path := filepath.Join(home, SecretKeyFileName)
	if p := strings.TrimSpace(os.Getenv(SecretKeyFileEnv)); p != "" {
		path = p // PMGO_SECRET_KEY_FILE names a file that does not exist yet: create it there
	}
	key := GenerateSecretKey()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			if s, ok, e := findSecretKey(home); ok && e == nil {
				return s, nil
			}
		}
		return secretKeySource{}, fmt.Errorf("%w: cannot create key file %s: %v", ErrSecretKey, path, err)
	}
	_, werr := f.WriteString(key + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(path)
		return secretKeySource{}, werr
	}
	k, _ := ParseSecretKey(key)
	log.Printf("WARNING: created a new secret key in %s (mode 0600). Stored alert channel secrets are encrypted with it. A hub backup does NOT contain this file: copy it to a safe place separate from the backups, or you cannot read the secrets of a restored database. To manage the key yourself set %s or %s.", path, SecretKeyEnv, SecretKeyFileEnv)
	return secretKeySource{key: k, from: path, file: path}, nil
}

func sealPlainSettings(db *sql.DB, box *secretBox) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sealPlainSettingsTx(tx, box); err != nil {
		return err
	}
	return tx.Commit()
}

// sealPlainSettingsTx encrypts every secret setting that is still plain text,
// for example the channels written by migration 4 or by an older version.
func sealPlainSettingsTx(tx *sql.Tx, box *secretBox) error {
	rows, err := tx.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return err
	}
	type kv struct{ k, v string }
	var todo []kv
	for rows.Next() {
		var x kv
		if err := rows.Scan(&x.k, &x.v); err != nil {
			rows.Close()
			return err
		}
		if secretSettings[x.k] && !isSealed(x.v) {
			todo = append(todo, x)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, x := range todo {
		if _, err := tx.Exec(`UPDATE settings SET value=? WHERE key=?`, box.seal([]byte(x.v), x.k), x.k); err != nil {
			return err
		}
	}
	return nil
}

// settingJSON returns the stored JSON of a setting, decrypting it when it is
// sealed (a plain value is returned as is, it only exists before the first
// start with a key).
func (b *secretBox) settingJSON(key, stored string) ([]byte, error) {
	if !isSealed(stored) {
		return []byte(stored), nil
	}
	if b == nil {
		return nil, errNoKeyShort
	}
	return b.open(stored, key)
}

var errNoKeyShort = fmt.Errorf("%w: setting is encrypted and no key is loaded", ErrSecretKey)

// RotateSecretKey re-encrypts every secret setting with newKey and replaces the
// key check, in one transaction. The old key must be the one the database
// uses. The hub must be stopped.
func RotateSecretKey(db *sql.DB, oldKey, newKey []byte) (n int, err error) {
	ob, err := newSecretBox(oldKey)
	if err != nil {
		return 0, err
	}
	nb, err := newSecretBox(newKey)
	if err != nil {
		return 0, err
	}
	check, ok, err := secretMeta(db)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("%w: this database has no encrypted secrets yet; start the hub once first", ErrSecretKey)
	}
	if _, err := ob.open(check, "secret_meta"); err != nil {
		return 0, errWrongKey("the current key")
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return 0, err
	}
	type kv struct{ k, v string }
	var all []kv
	for rows.Next() {
		var x kv
		if err := rows.Scan(&x.k, &x.v); err != nil {
			rows.Close()
			return 0, err
		}
		if secretSettings[x.k] {
			all = append(all, x)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, x := range all {
		plain := []byte(x.v)
		if isSealed(x.v) {
			if plain, err = ob.open(x.v, x.k); err != nil {
				return 0, fmt.Errorf("setting %q: %w", x.k, err)
			}
		}
		if _, err := tx.Exec(`UPDATE settings SET value=? WHERE key=?`, nb.seal(plain, x.k), x.k); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE secret_meta SET check_value=?, rotated_at=? WHERE id=1`,
		nb.seal([]byte(secretCheck), "secret_meta"), time.Now().UnixMilli()); err != nil {
		return 0, err
	}
	return len(all), tx.Commit()
}

// schemaV15 holds the key check: a known text sealed with the key, so a wrong
// key is found when the hub opens the database, before anything is decrypted.
// The existing plain secret settings are sealed by OpenStore (loadSecretBox):
// a migration has no access to the key.
const schemaV15 = `
CREATE TABLE IF NOT EXISTS secret_meta (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  check_value TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  rotated_at INTEGER NOT NULL DEFAULT 0
);
`
