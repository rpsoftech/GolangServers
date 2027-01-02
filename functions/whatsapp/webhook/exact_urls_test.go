package whatsapp_webhook

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
)

// newApp is a server without our standard paths. Its calls hold the request
// line as sent, and it repeats the address in the answer, as many servers do.
func newApp(t *testing.T, status int) *portal {
	t.Helper()
	p := &portal{got: make(chan received, 100)}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		call := received{r.RequestURI, r.Header.Get("X-Webhook-Secret"), r.Header.Get("Content-Type"), string(body)}
		p.mu.Lock()
		p.calls = append(p.calls, call)
		p.mu.Unlock()
		http.Error(w, "Cannot POST "+r.RequestURI, status)
		p.got <- call
	}))
	t.Cleanup(p.Close)
	return p
}

func exactDispatcher(t *testing.T, urls whatsapp_interfaces.WebhookURLs, delays ...time.Duration) *Dispatcher {
	t.Helper()
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{testToken: {URLs: urls, Secret: testSecret}})
	d.delays = delays
	d.statusDelay = 0
	return d
}

// readConfig loads webhooks the way the server does at start.
func readConfig(t *testing.T, webhooks string) map[string]whatsapp_interfaces.WebhookConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.config.json")
	if err := os.WriteFile(path, []byte(`{"tokens":{"`+testToken+`":"","other":""},"webhooks":`+webhooks+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return whatsapp_interfaces.ReadConfigFileAndReturniserverConfig(path).WebhooksSnapshot()
}

func TestPortalURLFromAConfigFileCallsTheStandardPaths(t *testing.T) {
	out := captureLog(t)
	p := newPortal(t, nil)
	d := NewDispatcher(readConfig(t, `{"`+testToken+`":{"portalUrl":"`+p.URL+`","secret":"`+testSecret+`","groupMessages":false}}`))
	for _, call := range []string{"incoming", "outgoing", "status"} {
		d.enqueue(testToken, call, "a", "ID1", map[string]string{"message_id": "ID1"})
		want := received{"/api/v1/public/whatsapp/" + call, testSecret, "application/json", `{"message_id":"ID1"}`}
		if got := p.next(t); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
	if want := "reporting to " + p.URL + "/api/v1/public/whatsapp/, group messages: false"; !strings.Contains(out.String(), want) {
		t.Errorf("log = %q, want %q", out, want)
	}
}

func TestExactAddressesAreCalledAsTyped(t *testing.T) {
	p := newApp(t, http.StatusOK)
	d := exactDispatcher(t, whatsapp_interfaces.WebhookURLs{
		Incoming: "  " + p.URL + "/hooks/wa-in?key=a%2Fb&x=1 ",
		Outgoing: p.URL + "/hooks/wa-out/",
		Status:   p.URL + "/hooks/a%2Fb",
	})
	for call, path := range map[string]string{
		callIncoming: "/hooks/wa-in?key=a%2Fb&x=1", callOutgoing: "/hooks/wa-out/", callStatus: "/hooks/a%2Fb",
	} {
		d.enqueue(testToken, call, "a", "ID1", map[string]string{"message_id": "ID1"})
		want := received{path, testSecret, "application/json", `{"message_id":"ID1"}`}
		if got := p.next(t); got != want {
			t.Errorf("%s: got %+v, want %+v", call, got, want)
		}
	}
}

func TestEventWithoutAnAddressIsNotSent(t *testing.T) {
	out := captureLog(t)
	p := newApp(t, http.StatusOK)
	d := exactDispatcher(t, whatsapp_interfaces.WebhookURLs{Status: p.URL + "/hooks/wa-status", Outgoing: " "})
	d.HandleEvent(testToken, noPairs, toStall(text("Hi")))
	d.HandleEvent(testToken, noPairs, byHand(text("Hello")))
	to := d.destinations[testToken]
	d.mu.Lock()
	if d.pending != 0 || to.messages.pending != 0 || len(d.lanes) != 0 {
		t.Errorf("%d calls and %d lanes are waiting, want none", d.pending, len(d.lanes))
	}
	d.mu.Unlock()

	d.HandleEvent(testToken, noPairs, &whatsapp_core.SendStarted{ID: "ID1"})
	d.HandleEvent(testToken, noPairs, &whatsapp_core.MessageSent{ID: "ID1", To: visitor, Timestamp: sentAt})
	d.HandleEvent(testToken, noPairs, &whatsapp_core.SendFinished{IDs: []string{"ID1"}})
	drain(t, d)
	if len(p.calls) != 1 || p.calls[0].path != "/hooks/wa-status" {
		t.Errorf("calls = %+v, want only the status", p.calls)
	}
	if want := "incoming off, outgoing off, status " + p.URL + ")"; !strings.Contains(out.String(), want) {
		t.Errorf("log = %q, want %q", out, want)
	}
}

func TestRefusedExactAddresses(t *testing.T) {
	const good = "https://app.example.com/good"
	status := func(address string) whatsapp_interfaces.WebhookConfig {
		return whatsapp_interfaces.WebhookConfig{Secret: testSecret, URLs: whatsapp_interfaces.WebhookURLs{Incoming: good, Status: address}}
	}
	cases := map[string]struct {
		config whatsapp_interfaces.WebhookConfig
		reason string
	}{
		"both options": {whatsapp_interfaces.WebhookConfig{
			PortalURL: "https://portal.example.com", Secret: testSecret, URLs: whatsapp_interfaces.WebhookURLs{Status: good},
		}, "not both"},
		"neither option":    {whatsapp_interfaces.WebhookConfig{Secret: testSecret}, "set portalUrl, or"},
		"only empty events": {whatsapp_interfaces.WebhookConfig{Secret: testSecret, URLs: whatsapp_interfaces.WebhookURLs{Status: " "}}, "set portalUrl, or"},
		"empty secret":      {whatsapp_interfaces.WebhookConfig{Secret: " ", URLs: whatsapp_interfaces.WebhookURLs{Status: good}}, "secret is empty"},
		"remote http":       {status("http://app.example.com/hidden-key"), "status address in urls must start with https://"},
		"no scheme":         {status("app.example.com/hidden-key"), "status address in urls is not"},
		"key as scheme":     {status("hidden-key:443/x"), "status address in urls is not"},
		"no host":           {status("https:///hidden-key"), "status address in urls is not"},
		"only a port":       {status("https://:443/hidden-key"), "status address in urls is not"},
		"bad escape":        {status("https://app.example.com/hidden-key%zz"), "status address in urls is not"},
		"login":             {status("https://user:hidden-key@app.example.com/x"), "status address in urls must not hold a login"},
		"fragment":          {status("https://app.example.com/x#hidden-key"), "status address in urls must not hold a #"},
		"empty fragment":    {status("https://app.example.com/hidden-key#"), "status address in urls must not hold a #"},
		"space":             {status("https://app.example.com/x?k=hidden-key b"), "status address in urls holds a space"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out := captureLog(t)
			d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
				testToken: tc.config,
				"other":   {URLs: whatsapp_interfaces.WebhookURLs{Status: good}, Secret: testSecret},
			})
			if d.Enabled(testToken) || !d.Enabled("other") {
				t.Errorf("enabled: bad %v, other %v; want only the other token", d.Enabled(testToken), d.Enabled("other"))
			}
			if !strings.Contains(out.String(), "toke***: webhook is off") || !strings.Contains(out.String(), tc.reason) {
				t.Errorf("log = %q, want the reason %q", out, tc.reason)
			}
			for _, private := range []string{"hidden-key", testSecret, "/good"} {
				if strings.Contains(out.String(), private) {
					t.Errorf("the log holds %q:\n%s", private, out)
				}
			}
		})
	}
}

func TestBothOptionsWorkSideBySide(t *testing.T) {
	p, app := newPortal(t, nil), newApp(t, http.StatusOK)
	d := NewDispatcher(readConfig(t, `{
		"`+testToken+`":{"portalUrl":"`+p.URL+`","secret":"s1"},
		"other":{"urls":{"incoming":"`+app.URL+`/in?a=1&b=2"},"secret":"s2"}}`))
	d.enqueue(testToken, callIncoming, "a", "ID1", 1)
	d.enqueue("other", callIncoming, "a", "ID2", 2)
	if got, want := p.next(t), (received{basePath + callIncoming, "s1", "application/json", "1"}); got != want {
		t.Errorf("portal got %+v, want %+v", got, want)
	}
	if got, want := app.next(t), (received{"/in?a=1&b=2", "s2", "application/json", "2"}); got != want {
		t.Errorf("app got %+v, want %+v", got, want)
	}
	drain(t, d)
	if len(p.calls) != 1 || len(app.calls) != 1 {
		t.Errorf("portal got %d calls and the app %d, want 1 each", len(p.calls), len(app.calls))
	}
}

func TestLogNeverHoldsAnExactAddress(t *testing.T) {
	out := captureLog(t)
	p := newApp(t, http.StatusBadGateway)
	d := exactDispatcher(t, whatsapp_interfaces.WebhookURLs{Incoming: p.URL + "/path-key?q=query-key"}, time.Millisecond)
	d.enqueue(testToken, callIncoming, "a", "ID1", "private words")
	drain(t, d)
	if len(p.calls) != 2 {
		t.Errorf("the app got %d calls, want the first and a retry", len(p.calls))
	}
	p.Close() // now with no server at all
	d.enqueue(testToken, callIncoming, "a", "ID2", "private words")
	drain(t, d)

	// The error about a redirect to a broken address holds that address.
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.RequestURI+"%zz")
		w.WriteHeader(http.StatusFound)
	}))
	defer redirect.Close()
	d = exactDispatcher(t, whatsapp_interfaces.WebhookURLs{Incoming: redirect.URL + "/path-key"})
	d.enqueue(testToken, callIncoming, "a", "ID3", "private words")
	drain(t, d)
	for _, private := range []string{"path-key", "query-key", testSecret, testToken, "private words"} {
		if strings.Contains(out.String(), private) {
			t.Errorf("the log holds %q:\n%s", private, out)
		}
	}
	for _, want := range []string{"incoming " + p.URL + ",", "ID1 dropped after 2 attempts: the app answered 502", "ID2 dropped after 2 attempts: dial",
		"ID3 dropped after 1 attempts: the app answered with a redirect to a broken address"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the log does not hold %q:\n%s", want, out)
		}
	}
}
