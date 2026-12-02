package requestid

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMiddlewareGeneratesAndEchoes(t *testing.T) {
	var seen string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = FromRequest(r)
		if FromResponse(w) != seen {
			t.Errorf("response header %q != context %q", FromResponse(w), seen)
		}
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if len(seen) != 16 || rec.Header().Get(Header) != seen {
		t.Fatalf("generated id %q, header %q", seen, rec.Header().Get(Header))
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(Header, "client-id-123")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if seen != "client-id-123" || rec.Header().Get(Header) != "client-id-123" {
		t.Fatalf("inbound id not reused: %q", seen)
	}
}

func TestInvalidInboundReplaced(t *testing.T) {
	for _, bad := range []string{"short", strings.Repeat("a", 65), "has space 12345", "new\nline12345", "semi;colon1234", "<script>alert"} {
		if Valid(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(Header, "bad id with spaces")
	rec := httptest.NewRecorder()
	Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, req)
	if got := rec.Header().Get(Header); got == "bad id with spaces" || !Valid(got) {
		t.Fatalf("got %q", got)
	}
}

func TestFromContextEmpty(t *testing.T) {
	if FromRequest(httptest.NewRequest("GET", "/", nil)) != "" {
		t.Fatal("expected empty id")
	}
}
