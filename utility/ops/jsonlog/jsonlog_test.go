package jsonlog

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/utility/ops/requestid"
)

func TestRedaction(t *testing.T) {
	var buf bytes.Buffer
	l := New(Options{Out: &buf})
	l.Info("x", "password", "SENT1", "Token", "SENT2", "api_key", "SENT3", "Authorization", "SENT4", "cookie", "SENT5", "x-secret", "SENT6", "user", "bob", "monkey", "visible")
	out := buf.String()
	for _, s := range []string{"SENT1", "SENT2", "SENT3", "SENT4", "SENT5", "SENT6"} {
		if strings.Contains(out, s) {
			t.Errorf("%s leaked: %s", s, out)
		}
	}
	if !strings.Contains(out, "bob") || !strings.Contains(out, "visible") {
		t.Fatalf("normal attrs lost: %s", out)
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("not json: %v", err)
	}
}

func TestParseLevel(t *testing.T) {
	if l, err := ParseLevel("DEBUG"); err != nil || l != slog.LevelDebug {
		t.Fatal(l, err)
	}
	if l, _ := ParseLevel(""); l != slog.LevelInfo {
		t.Fatal(l)
	}
	if _, err := ParseLevel("loud"); err == nil {
		t.Fatal("invalid level accepted")
	}
	t.Setenv("OPS_TEST_LEVEL", "warn")
	if LevelFromEnv("OPS_TEST_LEVEL") != slog.LevelWarn {
		t.Fatal("env level")
	}
}

func TestStdLogRoutedThroughHandler(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(New(Options{Out: &buf}))
	log.Print("hello from std log")
	if !strings.Contains(buf.String(), `"msg":"hello from std log"`) {
		t.Fatal(buf.String())
	}
}

func accessSetup(buf *bytes.Buffer, level slog.Level) http.Handler {
	l := New(Options{Out: buf, Level: level})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/servers/{name}", func(w http.ResponseWriter, r *http.Request) {
		SetUser(r.Context(), "alice")
		w.WriteHeader(201)
		w.Write([]byte("hello"))
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	return requestid.Middleware(AccessLog(l, AccessOptions{}, mux))
}

func TestAccessLogLine(t *testing.T) {
	var buf bytes.Buffer
	h := accessSetup(&buf, slog.LevelInfo)
	req := httptest.NewRequest("GET", "/api/servers/web-1?token=SENT_QUERY", strings.NewReader("SENT_BODY"))
	req.Header.Set("Authorization", "Bearer SENT_AUTH")
	req.Header.Set("Cookie", "sid=SENT_COOKIE")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out := buf.String()
	for _, s := range []string{"SENT_QUERY", "SENT_BODY", "SENT_AUTH", "SENT_COOKIE", "web-1"} {
		if strings.Contains(out, s) {
			t.Errorf("%s in access log: %s", s, out)
		}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &m); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if m["route"] != "GET /api/servers/{name}" || m["status"].(float64) != 201 || m["bytes"].(float64) != 5 || m["user"] != "alice" || m["method"] != "GET" {
		t.Fatalf("bad line: %v", m)
	}
	if m["request_id"] != rec.Header().Get(requestid.Header) || m["request_id"] == "" {
		t.Fatalf("request id mismatch: %v vs %q", m["request_id"], rec.Header().Get(requestid.Header))
	}
	if m["client_ip"] == "" {
		t.Fatal("no client ip")
	}
}

func TestHealthzOnlyAtDebug(t *testing.T) {
	var buf bytes.Buffer
	accessSetup(&buf, slog.LevelInfo).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	if buf.Len() != 0 {
		t.Fatalf("healthz logged at info: %s", buf.String())
	}
	accessSetup(&buf, slog.LevelDebug).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	if !strings.Contains(buf.String(), "/healthz") {
		t.Fatal("healthz missing at debug")
	}
}

func TestUnmatchedRouteHidesPath(t *testing.T) {
	var buf bytes.Buffer
	accessSetup(&buf, slog.LevelInfo).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/secret/path/12345", nil))
	if strings.Contains(buf.String(), "12345") || !strings.Contains(buf.String(), "unmatched") {
		t.Fatal(buf.String())
	}
}

func TestPathForLog(t *testing.T) {
	if PathForLog("/a/b?token=x#f") != "/a/b" {
		t.Fatal("query kept")
	}
}
