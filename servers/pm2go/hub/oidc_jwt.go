package hub

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// Minimal JWT (JWS compact) verification for OpenID Connect ID tokens, standard
// library only. Only asymmetric signatures from the issuer's JWKS are accepted:
// the algorithm allow-list below has no "none" and no HMAC, so a token signed
// with the client secret (or with the public key used as an HMAC key) is
// refused. See docs/knowledge-base/pm2go-sso.md.

// maxJWTSize bounds the token before any parsing (ID tokens with many group
// names can be large, but not this large).
const maxJWTSize = 64 << 10

// jwtAlgs is the allow-list: signature algorithm to key type and hash.
var jwtAlgs = map[string]struct {
	kty  string
	hash crypto.Hash
}{
	"RS256": {"RSA", crypto.SHA256}, "RS384": {"RSA", crypto.SHA384}, "RS512": {"RSA", crypto.SHA512},
	"ES256": {"EC", crypto.SHA256}, "ES384": {"EC", crypto.SHA384}, "ES512": {"EC", crypto.SHA512},
}

// jwk is one key of a JWKS document.
type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// jwtKey is a parsed public key with the constraints its JWK declared.
type jwtKey struct {
	kid string
	alg string // "" = any algorithm that fits the key type
	pub crypto.PublicKey
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

func b64u(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

// parseJWKS reads a JWKS document. Keys it cannot use (unknown type, wrong
// use, malformed) are skipped, not fatal: one odd key must not break sign-in.
func parseJWKS(data []byte) ([]jwtKey, error) {
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("jwks is not valid json: %w", err)
	}
	var out []jwtKey
	for _, k := range doc.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		var pub crypto.PublicKey
		switch k.Kty {
		case "RSA":
			n, err1 := b64u(k.N)
			e, err2 := b64u(k.E)
			if err1 != nil || err2 != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 { // 2048 bits minimum
				continue
			}
			pub = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
			if pub.(*rsa.PublicKey).E < 3 {
				continue
			}
		case "EC":
			var c elliptic.Curve
			switch k.Crv {
			case "P-256":
				c = elliptic.P256()
			case "P-384":
				c = elliptic.P384()
			case "P-521":
				c = elliptic.P521()
			default:
				continue
			}
			x, err1 := b64u(k.X)
			y, err2 := b64u(k.Y)
			if err1 != nil || err2 != nil {
				continue
			}
			pk := &ecdsa.PublicKey{Curve: c, X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
			if !c.IsOnCurve(pk.X, pk.Y) {
				continue
			}
			pub = pk
		default:
			continue
		}
		out = append(out, jwtKey{kid: k.Kid, alg: k.Alg, pub: pub})
	}
	return out, nil
}

// splitJWT parses the header of a compact token and returns its parts.
func splitJWT(tok string) (hdr jwtHeader, parts [3]string, err error) {
	if len(tok) == 0 || len(tok) > maxJWTSize {
		return hdr, parts, errors.New("token missing or too large")
	}
	p := strings.Split(tok, ".")
	if len(p) != 3 {
		return hdr, parts, errors.New("token is not a signed JWT")
	}
	copy(parts[:], p)
	raw, err := b64u(p[0])
	if err != nil || json.Unmarshal(raw, &hdr) != nil {
		return hdr, parts, errors.New("bad token header")
	}
	if _, ok := jwtAlgs[hdr.Alg]; !ok {
		return hdr, parts, fmt.Errorf("signature algorithm %q is not allowed", clip(hdr.Alg, 20))
	}
	return hdr, parts, nil
}

// pickKeys returns the candidate keys for a header: matching kid (any key when
// the token has no kid and the set is a single key), right key type, and the
// key's own alg when it declares one.
func pickKeys(keys []jwtKey, h jwtHeader) []jwtKey {
	want := jwtAlgs[h.Alg].kty
	var out []jwtKey
	for _, k := range keys {
		if h.Kid != "" && k.kid != h.Kid {
			continue
		}
		if k.alg != "" && k.alg != h.Alg {
			continue
		}
		switch k.pub.(type) {
		case *rsa.PublicKey:
			if want != "RSA" {
				continue
			}
		case *ecdsa.PublicKey:
			if want != "EC" {
				continue
			}
		}
		out = append(out, k)
	}
	if h.Kid == "" && len(out) > 1 {
		return nil // ambiguous: refuse instead of trying every key
	}
	return out
}

// verifySignature checks the signature of a split token against one key.
func verifySignature(h jwtHeader, parts [3]string, pub crypto.PublicKey) bool {
	sig, err := b64u(parts[2])
	if err != nil {
		return false
	}
	spec := jwtAlgs[h.Alg]
	var sum []byte
	switch spec.hash {
	case crypto.SHA256:
		d := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		sum = d[:]
	case crypto.SHA384:
		d := sha512.Sum384([]byte(parts[0] + "." + parts[1]))
		sum = d[:]
	default:
		d := sha512.Sum512([]byte(parts[0] + "." + parts[1]))
		sum = d[:]
	}
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(k, spec.hash, sum, sig) == nil
	case *ecdsa.PublicKey:
		// JWS ECDSA signatures are r||s, fixed width.
		size := (k.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		return ecdsa.Verify(k, sum, new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:]))
	}
	return false
}

// idClaims are the ID token claims the hub reads. Everything else, including
// the groups claim, is read from Raw.
type idClaims struct {
	Iss           string                     `json:"iss"`
	Sub           string                     `json:"sub"`
	Aud           json.RawMessage            `json:"aud"`
	Azp           string                     `json:"azp"`
	Exp           json.Number                `json:"exp"`
	Nbf           json.Number                `json:"nbf"`
	Iat           json.Number                `json:"iat"`
	Nonce         string                     `json:"nonce"`
	Email         string                     `json:"email"`
	EmailVerified json.RawMessage            `json:"email_verified"`
	Name          string                     `json:"name"`
	Raw           map[string]json.RawMessage `json:"-"`
}

// claimLeeway is the allowed clock difference between the hub and the issuer.
const claimLeeway = 2 * time.Minute

func (c idClaims) audiences() []string {
	var one string
	if json.Unmarshal(c.Aud, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(c.Aud, &many)
	return many
}

func numTime(n json.Number) (time.Time, bool) {
	if n == "" {
		return time.Time{}, false
	}
	f, err := n.Float64()
	if err != nil || f < 0 || f > 1e12 {
		return time.Time{}, false
	}
	return time.Unix(int64(f), 0), true
}

// emailVerified accepts a JSON true or the string "true" (some issuers send it as text).
func (c idClaims) emailVerified() bool {
	var b bool
	if json.Unmarshal(c.EmailVerified, &b) == nil {
		return b
	}
	var s string
	return json.Unmarshal(c.EmailVerified, &s) == nil && strings.EqualFold(s, "true")
}

// checkClaims validates iss, aud (and azp), exp, nbf, iat and nonce.
func checkClaims(c idClaims, issuer, clientID, nonce string, now time.Time) error {
	if c.Iss != issuer {
		return errors.New("issuer mismatch")
	}
	aud := c.audiences()
	found := false
	for _, a := range aud {
		if a == clientID {
			found = true
		}
	}
	if !found {
		return errors.New("audience mismatch")
	}
	if len(aud) > 1 && c.Azp != clientID {
		return errors.New("authorized party mismatch")
	}
	if c.Azp != "" && c.Azp != clientID {
		return errors.New("authorized party mismatch")
	}
	exp, ok := numTime(c.Exp)
	if !ok {
		return errors.New("token has no expiry")
	}
	if !now.Before(exp.Add(claimLeeway)) {
		return errors.New("token expired")
	}
	if nbf, ok := numTime(c.Nbf); ok && now.Add(claimLeeway).Before(nbf) {
		return errors.New("token not valid yet")
	}
	if iat, ok := numTime(c.Iat); ok && now.Add(claimLeeway).Before(iat) {
		return errors.New("token issued in the future")
	}
	if c.Nonce == "" || !eq(c.Nonce, nonce) {
		return errors.New("nonce mismatch")
	}
	if c.Sub == "" || len(c.Sub) > 255 {
		return errors.New("token has no usable subject")
	}
	return nil
}

// decodeClaims parses the payload of a split token.
func decodeClaims(payload string) (idClaims, error) {
	var c idClaims
	raw, err := b64u(payload)
	if err != nil {
		return c, errors.New("bad token payload")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&c); err != nil {
		return c, errors.New("bad token payload")
	}
	if err := json.Unmarshal(raw, &c.Raw); err != nil {
		return c, errors.New("bad token payload")
	}
	return c, nil
}
