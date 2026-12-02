package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/hub"
)

// Children are this test binary started again with E2E_CHILD set, so they are
// real processes on every OS and need no shell, script or extra build step.
func TestMain(m *testing.M) {
	switch os.Getenv("E2E_CHILD") {
	case "":
		os.Exit(m.Run())
	case "serve": // log a line every 50 ms until killed
		for i := 0; ; i++ {
			fmt.Printf("e2e-line %d\n", i)
			time.Sleep(50 * time.Millisecond)
		}
	case "chatty": // soak: a numbered line every E2E_PERIOD_MS, every 50th one an error
		period := 20 * time.Millisecond
		if ms, err := strconv.Atoi(os.Getenv("E2E_PERIOD_MS")); err == nil && ms > 0 {
			period = time.Duration(ms) * time.Millisecond
		}
		for i := 0; ; i++ {
			if i%50 == 49 {
				fmt.Fprintf(os.Stderr, "ERROR soak-boom %d code %d\n", i, i%7)
			} else {
				fmt.Printf("soak-line %d payload 0123456789abcdef0123456789abcdef\n", i)
			}
			time.Sleep(period)
		}
	case "crash":
		fmt.Fprintln(os.Stderr, "ERROR e2e-boom")
		os.Exit(1)
	}
	os.Exit(2)
}

// deadline is generous on purpose: CI runners are slow and loaded. Conditions
// are polled every few milliseconds, so a fast machine does not wait for it.
const deadline = 20 * time.Second

// eventually polls cond until it returns "" (done) or the deadline passes;
// the string cond returns when not done is the reason, shown in the failure.
func eventually(t *testing.T, what string, cond func() string) {
	t.Helper()
	end := time.Now().Add(deadline)
	last := ""
	for time.Now().Before(end) {
		if last = cond(); last == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s: %s", deadline, what, last)
}

// ---- fake Telegram ----

type fakeTelegram struct {
	URL  string
	mu   sync.Mutex
	msgs []string // texts of sendMessage calls
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !strings.HasSuffix(r.URL.Path, "/sendMessage") || !strings.HasPrefix(r.URL.Path, "/bot"+telegramToken+"/") {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.msgs = append(f.msgs, body.Text)
		f.mu.Unlock()
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

const telegramToken = "123456:E2E-TEST-TOKEN"

func (f *fakeTelegram) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.msgs...)
}

// ---- hub that can be stopped and started again on the same address and data ----

type testHub struct {
	t     *testing.T
	home  string
	cfg   hub.Config
	opts  hub.InstanceOptions
	addr  string
	inst  *hub.Instance
	srv   *http.Server
	mu    sync.Mutex
	conns map[net.Conn]struct{} // every accepted connection, hijacked ones included
}

func newTestHub(t *testing.T, tg *fakeTelegram) *testHub {
	t.Helper()
	// Port 0 gives a free port; it is released and reused on restart, which is
	// retried below for the short window an OS may keep it busy.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &testHub{t: t, home: t.TempDir(), addr: ln.Addr().String(),
		cfg:  hub.Config{AdminPassword: "e2e-initial-pw", AgentKey: "e2e-agent-key-0123456789abcdef", SessionSecret: "e2e-session-secret-0123456789abcdef", RetentionDays: 1},
		opts: hub.InstanceOptions{TelegramBase: tg.URL}, conns: map[net.Conn]struct{}{}}
	ln.Close()
	t.Cleanup(h.stop)
	return h
}

func (h *testHub) url() string { return "http://" + h.addr }

func (h *testHub) start() {
	h.t.Helper()
	inst, err := hub.NewInstance(h.home, h.cfg, h.opts)
	if err != nil {
		h.t.Fatal(err)
	}
	var ln net.Listener
	eventually(h.t, "the hub port to be free", func() string {
		var err error
		if ln, err = net.Listen("tcp", h.addr); err != nil {
			return err.Error()
		}
		return ""
	})
	h.inst = inst
	h.srv = &http.Server{Handler: inst.Handler(), ReadHeaderTimeout: 10 * time.Second,
		// http.Server.Close does not close hijacked (WebSocket) connections: track and close them in stop.
		ConnState: func(c net.Conn, st http.ConnState) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if st == http.StateNew {
				h.conns[c] = struct{}{}
			} else if st == http.StateClosed {
				delete(h.conns, c)
			}
		}}
	go h.srv.Serve(ln)
}

// stop closes the listener and every open connection (agents see a dropped
// socket, like a crashed hub), then the databases. Safe to call twice.
func (h *testHub) stop() {
	if h.srv == nil {
		return
	}
	h.srv.Close()
	h.mu.Lock()
	for c := range h.conns {
		c.Close()
	}
	h.conns = map[net.Conn]struct{}{}
	h.mu.Unlock()
	h.inst.Close()
	h.srv, h.inst = nil, nil
}

// ---- HTTP client with a session ----

type client struct {
	t    *testing.T
	base string
	http *http.Client
}

func newClient(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: base, http: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

func (c *client) do(method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != "GET" && path != "/api/login" && path != "/api/logout" {
		if tok := c.csrf(); tok != "" { // like the dashboard: the CSRF token of the session in the jar
			req.Header.Set("X-CSRF-Token", tok)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, nil
}

// csrf fetches the CSRF token of the current session ("" without one).
func (c *client) csrf() string {
	resp, err := c.http.Get(c.base + "/api/csrf")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var out struct{ Token string }
	json.NewDecoder(resp.Body).Decode(&out)
	return out.Token
}

func (c *client) mustDo(method, path string, body any) []byte {
	c.t.Helper()
	code, b, err := c.do(method, path, body)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	if code != 200 {
		c.t.Fatalf("%s %s = %d %s", method, path, code, strings.TrimSpace(string(b)))
	}
	return b
}

func (c *client) getJSON(path string, v any) error {
	code, b, err := c.do("GET", path, nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("GET %s = %d %s", path, code, strings.TrimSpace(string(b)))
	}
	return json.Unmarshal(b, v)
}

func (c *client) login(password string) {
	c.t.Helper()
	c.mustDo("POST", "/api/login", map[string]string{"username": "admin", "password": password})
}

// scratchDir is t.TempDir without the failure on Windows, where a log file that
// the daemon still holds open (an errored process keeps its log handles until
// it is deleted) makes the removal fail after the test body has passed.
// Removal is retried briefly and then ignored.
func scratchDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pm2go-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 20; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return dir
}
