package hub

// Secrets in the export file (issue #196). They never appear in clear:
//
//   - Every secret field holds the placeholder "<secret>".
//   - With a passphrase the real values go into the "sealed" block (AES-256-GCM,
//     key from PBKDF2-HMAC-SHA256 with a random salt), so the file alone still
//     reveals nothing and the passphrase brings the values back.
//   - On import a placeholder is filled from the values given with the import
//     (key "channels/<id>/<field>" or "settings/<key>/<field>"), then from the
//     sealed block, then from the value this hub already has. Anything still
//     missing is an error and is listed in the plan, so the caller can ask for it.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
)

const (
	secretPlaceholder = "<secret>"
	minPassphrase     = 8
	pbkdfIter         = 300000
	pbkdfMaxIter      = 5000000
	sealedKDF         = "pbkdf2-sha256"
	sealedAAD         = "pm2go-config-v1"
)

// destSecretFields lists the secret fields of a channel (the names are the json names used in the file).
var destSecretFields = []struct {
	name string
	ptr  func(*Destination) *string
}{
	{"bot_token", func(d *Destination) *string { return &d.BotToken }},
	{"url", func(d *Destination) *string { return &d.URL }},
	{"secret", func(d *Destination) *string { return &d.Secret }},
	{"smtp_password", func(d *Destination) *string { return &d.SMTPPassword }},
}

// secretKey names one secret, for the sealed block, the import options and the list of missing secrets.
func secretKey(section, id, field string) string { return section + "/" + id + "/" + field }

type sealedBlock struct {
	KDF  string `json:"kdf"`
	Iter int    `json:"iter"`
	Salt string `json:"salt"`
	Data string `json:"data"`
}

// pbkdf2 is RFC 8018 PBKDF2 with HMAC-SHA256 (the standard library has none and go.mod stays as it is).
func pbkdf2(pass, salt []byte, iter, keyLen int) []byte {
	var out []byte
	for block := uint32(1); len(out) < keyLen; block++ {
		mac := hmac.New(sha256.New, pass)
		mac.Write(salt)
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], block)
		mac.Write(b[:])
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iter; i++ {
			mac = hmac.New(sha256.New, pass)
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// kdfSem bounds concurrent key derivations: an import chooses its own
// iteration count, so a burst of requests must not pin every CPU.
var kdfSem = make(chan struct{}, 2)

func sealAEAD(pass string, salt []byte, iter int) (cipher.AEAD, error) {
	kdfSem <- struct{}{}
	key := pbkdf2([]byte(pass), salt, iter, 32)
	<-kdfSem
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func sealSecrets(m map[string]string, pass string) (*sealedBlock, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	aead, err := sealAEAD(pass, salt, pbkdfIter)
	if err != nil {
		return nil, err
	}
	plain, _ := json.Marshal(m)
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	data := aead.Seal(nonce, nonce, plain, []byte(sealedAAD))
	return &sealedBlock{KDF: sealedKDF, Iter: pbkdfIter, Salt: base64.StdEncoding.EncodeToString(salt), Data: base64.StdEncoding.EncodeToString(data)}, nil
}

func openSecrets(b *sealedBlock, pass string) (map[string]string, error) {
	if b.KDF != sealedKDF || b.Iter < 1 || b.Iter > pbkdfMaxIter {
		return nil, errors.New("unknown sealing method")
	}
	salt, err1 := base64.StdEncoding.DecodeString(b.Salt)
	data, err2 := base64.StdEncoding.DecodeString(b.Data)
	if err1 != nil || err2 != nil {
		return nil, errors.New("the sealed block is damaged")
	}
	aead, err := sealAEAD(pass, salt, b.Iter)
	if err != nil {
		return nil, err
	}
	if len(data) < aead.NonceSize()+aead.Overhead() {
		return nil, errors.New("the sealed block is damaged")
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], []byte(sealedAAD))
	if err != nil {
		return nil, errors.New("wrong passphrase, or the sealed block was changed")
	}
	m := map[string]string{}
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, errors.New("the sealed block is damaged")
	}
	return m, nil
}

// secretSource fills placeholders during an import.
type secretSource struct {
	given    map[string]string
	sealed   map[string]string
	plan     *ImportPlan
	reported map[string]bool // item paths that already have a missing-secret error
}

func newSecretSource(doc *ConfigDoc, o ImportOptions, plan *ImportPlan, pf *parsedFile) *secretSource {
	s := &secretSource{given: o.Secrets, plan: plan, reported: map[string]bool{}}
	if doc.Sealed != nil && o.Passphrase != "" {
		m, err := openSecrets(doc.Sealed, o.Passphrase)
		if err != nil {
			plan.errAt("sealed", pf.line("sealed"), "%v", err)
		}
		s.sealed = m
	}
	return s
}

// resolve returns the value for a placeholder: given, sealed, then the one the hub already has.
func (s *secretSource) resolve(key, existing, path string, line int) string {
	if v := s.given[key]; v != "" {
		return v
	}
	if v := s.sealed[key]; v != "" {
		return v
	}
	if existing != "" {
		return existing
	}
	s.plan.Missing = append(s.plan.Missing, key)
	s.plan.errAt(path, line, "secret is not in the file and this hub has none: give %q with the import (or the passphrase of the sealed block)", key)
	if i := strings.LastIndex(path, "."); i > 0 {
		s.reported[path[:i]] = true
	}
	return ""
}

func (s *secretSource) reportedFor(itemPath string) bool { return s.reported[itemPath] }
