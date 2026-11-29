// Package updatertest is a fake release source for tests: a TLS server that
// answers like the KV server and the file server, with releases signed by a
// throw-away key that is installed as the trusted key for the test.
package updatertest

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/rpsoftech/golang-servers/utility/updater"
)

// Server serves KV entries under /kv/ and files under /files/.
type Server struct {
	t         *testing.T
	srv       *httptest.Server
	priv      ed25519.PrivateKey
	Component string

	mu    sync.Mutex
	kv    map[string][]byte // key -> JSON body
	files map[string][]byte // name -> gz bytes
	trunc map[string]bool   // file name -> send half of the body, then drop the connection
	hits  map[string]int
}

// New starts the server, trusts its signing key until the test ends and
// returns it.
func New(t *testing.T, component string) *Server {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{t: t, priv: priv, Component: component,
		kv: map[string][]byte{}, files: map[string][]byte{}, trunc: map[string]bool{}, hits: map[string]int{}}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	restore := updater.TestingSetPublicKey(pub)
	t.Cleanup(func() { restore(); s.srv.Close() })
	return s
}

// KVBaseURL is the value for updater.Config.KVBaseURL.
func (s *Server) KVBaseURL() string { return s.srv.URL + "/kv/" }

// Client trusts the server's certificate.
func (s *Server) Client() *http.Client { return s.srv.Client() }

// CertPEM is the server certificate, for a ca_file.
func (s *Server) CertPEM() []byte {
	c := s.srv.Certificate()
	return pemEncode(c.Raw)
}

// Hits counts requests per path, for assertions like "the file was never fetched".
func (s *Server) Hits(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.hits[r.URL.Path]++
	var body []byte
	var ok, trunc bool
	switch {
	case strings.HasPrefix(r.URL.Path, "/kv/"):
		body, ok = s.kv[strings.TrimPrefix(r.URL.Path, "/kv/")]
		w.Header().Set("Content-Type", "application/json")
	case strings.HasPrefix(r.URL.Path, "/files/"):
		name := strings.TrimPrefix(r.URL.Path, "/files/")
		body, ok = s.files[name]
		trunc = s.trunc[name]
	}
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	if trunc {
		w.Header().Set("Content-Length", itoa(len(body)))
		w.Write(body[:len(body)/2])
		panic(http.ErrAbortHandler)
	}
	w.Write(body)
}

// Release describes one published entry. Zero fields get valid values.
type Release struct {
	OS, Arch string // default: this machine
	Env      string // default STAGING
	Version  int
	Binary   []byte
	// Faults, applied after signing:
	BadSignature bool // sign with another key
	BadHash      bool // KV hash differs from the file
	Truncate     bool // file download is cut short
	Unsigned     bool
	OtherKey     string // sign for this KV key instead (replay of another platform's release)
}

// Publish stores the release and returns the KV key.
func (s *Server) Publish(r Release) string {
	s.t.Helper()
	if r.OS == "" {
		r.OS = runtime.GOOS
	}
	if r.Arch == "" {
		r.Arch = runtime.GOARCH
	}
	if r.Env == "" {
		r.Env = "STAGING"
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(r.Binary)
	zw.Close()
	sum := sha256.Sum256(gz.Bytes())
	hash := hex.EncodeToString(sum[:])

	key := updater.GetFileKey(r.Env, s.Component, r.OS, r.Arch)
	signKey := key
	if r.OtherKey != "" {
		signKey = r.OtherKey
	}
	priv := s.priv
	if r.BadSignature {
		_, priv, _ = ed25519.GenerateKey(rand.Reader)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, updater.SignedMessage(signKey, r.Version, hash)))
	if r.Unsigned {
		sig = ""
	}
	kvHash := hash
	if r.BadHash {
		kvHash = strings.Repeat("0", 64)
		sig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, updater.SignedMessage(signKey, r.Version, kvHash)))
	}
	name := key + "_" + itoa(r.Version) + ".gz"
	entry, _ := json.Marshal(updater.KVResponse{Version: r.Version, URL: s.srv.URL + "/files/" + name, SHA256: kvHash, Signature: sig})
	s.mu.Lock()
	s.kv[key] = entry
	s.files[name] = gz.Bytes()
	s.trunc[name] = r.Truncate
	s.mu.Unlock()
	return key
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// PublicKeyB64 is the trusted test key, for building a binary that trusts it
// (-ldflags "-X github.com/rpsoftech/golang-servers/utility/updater.releasePublicKeyB64=...").
func (s *Server) PublicKeyB64() string {
	return base64.StdEncoding.EncodeToString(s.priv.Public().(ed25519.PublicKey))
}
