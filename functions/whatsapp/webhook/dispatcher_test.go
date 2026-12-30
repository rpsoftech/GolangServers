package whatsapp_webhook

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
)

const (
	testToken  = "token-1234567"
	testSecret = "top-secret-value"
)

// received is one request as the portal saw it.
type received struct {
	path, secret, contentType, body string
}

// portal is a fake portal. answer picks the status code per request; nil
// answers 200.
type portal struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []received
	got    chan received
	answer func(r received, n int) int
}

func newPortal(t *testing.T, answer func(r received, n int) int) *portal {
	t.Helper()
	p := &portal{got: make(chan received, 100), answer: answer}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		call := received{r.URL.Path, r.Header.Get("X-Webhook-Secret"), r.Header.Get("Content-Type"), string(body)}
		p.mu.Lock()
		p.calls = append(p.calls, call)
		n := len(p.calls)
		p.mu.Unlock()
		status := http.StatusOK
		if p.answer != nil {
			status = p.answer(call, n)
		}
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		p.got <- call
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *portal) next(t *testing.T) received {
	t.Helper()
	select {
	case call := <-p.got:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("the portal got no call")
		return received{}
	}
}

func newTestDispatcher(t *testing.T, p *portal, delays ...time.Duration) *Dispatcher {
	t.Helper()
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
		testToken: {PortalURL: p.URL, Secret: testSecret},
	})
	d.delays = delays
	d.statusDelay = 0
	return d
}

// drain waits until every queued call is finished.
func drain(t *testing.T, d *Dispatcher) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		d.lanesWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the queue did not finish")
	}
}

func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	out := &lockedBuffer{}
	log.SetOutput(out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return out
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestCallShape(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.enqueue(testToken, "status", "a", "ID1", map[string]string{"message_id": "ID1"})
	want := received{"/api/v1/public/whatsapp/status", testSecret, "application/json", `{"message_id":"ID1"}`}
	if got := p.next(t); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestTokenWithoutWebhookSendsNothing(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.enqueue("other-token", "status", "a", "ID1", nil)
	drain(t, d)
	if len(p.calls) != 0 {
		t.Errorf("the portal got %d calls, want 0", len(p.calls))
	}
}

func TestRetryOnlyWhenTheFailureMayPass(t *testing.T) {
	cases := []struct {
		status, calls int
	}{
		{http.StatusInternalServerError, 3}, // first attempt and two retries
		{http.StatusServiceUnavailable, 3},
		{http.StatusBadRequest, 1},
		{http.StatusUnauthorized, 1},
		{http.StatusTooManyRequests, 3},
		{http.StatusFound, 1}, // a redirect is neither followed nor retried
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			p := newPortal(t, func(received, int) int { return tc.status })
			d := newTestDispatcher(t, p, time.Millisecond, time.Millisecond)
			d.enqueue(testToken, "incoming", "a", "ID1", "same body")
			drain(t, d)
			if len(p.calls) != tc.calls {
				t.Fatalf("the portal got %d calls, want %d", len(p.calls), tc.calls)
			}
			for _, call := range p.calls {
				if call != p.calls[0] {
					t.Errorf("a retry changed the call: %+v, first was %+v", call, p.calls[0])
				}
			}
		})
	}
}

func TestRetryAfterNoAnswer(t *testing.T) {
	p := newPortal(t, func(_ received, n int) int {
		if n == 1 {
			panic(http.ErrAbortHandler) // cuts the connection
		}
		return http.StatusOK
	})
	d := newTestDispatcher(t, p, time.Millisecond)
	d.enqueue(testToken, "incoming", "a", "ID1", nil)
	p.next(t)
}

// A chat keeps its order even when its first call has to be retried, and it
// does not hold up another chat.
func TestLanesKeepOrderAndDoNotBlockEachOther(t *testing.T) {
	release := make(chan struct{})
	p := newPortal(t, func(r received, _ int) int {
		if r.body == `"a1"` {
			select {
			case <-release:
			default:
				return http.StatusBadGateway
			}
		}
		return http.StatusOK
	})
	delays := make([]time.Duration, 1000)
	for i := range delays {
		delays[i] = 5 * time.Millisecond
	}
	d := newTestDispatcher(t, p, delays...)
	d.enqueue(testToken, "incoming", "a", "A1", "a1")
	d.enqueue(testToken, "incoming", "a", "A2", "a2")
	d.enqueue(testToken, "incoming", "b", "B1", "b1")
	for p.next(t).body != `"b1"` {
	}
	close(release)
	drain(t, d)

	var order []string
	for _, call := range p.calls {
		if len(order) == 0 || order[len(order)-1] != call.body {
			order = append(order, call.body)
		}
	}
	if last := order[len(order)-1]; last != `"a2"` {
		t.Errorf("order = %v, want a2 last", order)
	}
	if n := strings.Count(strings.Join(order, ","), "a2"); n != 1 {
		t.Errorf("a2 was sent %d times, want once and after a1: %v", n, order)
	}
}

func TestRetryAfterOfThePortalIsFollowed(t *testing.T) {
	cases := map[string]time.Duration{
		"":                     0,
		"-5":                   0,
		"soon":                 0,
		"7":                    7 * time.Second,
		"86400":                maxRetryAfter,
		"18446744074":          maxRetryAfter, // these three do not fit in a time.Duration
		"9223372036854775807":  maxRetryAfter,
		"99999999999999999999": maxRetryAfter,
	}
	for header, want := range cases {
		t.Run(header, func(t *testing.T) {
			portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", header)
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer portal.Close()
			d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
				testToken: {PortalURL: portal.URL, Secret: testSecret},
			})
			to := d.destinations[testToken]
			got, err := d.post(job{target: to.target, budget: to.messages, call: callIncoming})
			if err == nil || got != want {
				t.Errorf("got wait %s and error %v, want %s and an error", got, err, want)
			}
		})
	}
}

// A call that waits for a retry gets one last attempt when the server stops.
func TestFlushSendsACallThatWaitsForARetry(t *testing.T) {
	p := newPortal(t, func(_ received, n int) int {
		if n == 1 {
			return http.StatusBadGateway
		}
		return http.StatusOK
	})
	d := newTestDispatcher(t, p, time.Hour, time.Hour)
	d.enqueue(testToken, callIncoming, "a", "ID1", "one")
	p.next(t)
	d.Flush()
	p.next(t)
	d.enqueue(testToken, callIncoming, "a", "ID2", "two") // still taken
	if got := p.next(t); got.body != `"two"` {
		t.Errorf("got %s, want the call made after Flush", got.body)
	}
	drain(t, d)
}

func TestCloseCutsRetryWaitsAndRefusesNewCalls(t *testing.T) {
	p := newPortal(t, func(received, int) int { return http.StatusBadGateway })
	d := newTestDispatcher(t, p, time.Hour)
	d.enqueue(testToken, "incoming", "a", "ID1", nil)
	p.next(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d.Close(ctx)
	if ctx.Err() != nil {
		t.Fatal("Close waited for the retry")
	}
	d.enqueue(testToken, "incoming", "a", "ID2", nil)
	d.Close(ctx) // a second Close is harmless
	if len(p.calls) != 2 {
		t.Errorf("the portal got %d calls, want the first and one last attempt", len(p.calls))
	}
}

func TestQueueIsCapped(t *testing.T) {
	out := captureLog(t)
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.destinations[testToken].messages.pending = maxPending
	d.enqueue(testToken, "incoming", "a", "ID1", nil)
	drain(t, d)
	if len(p.calls) != 0 || !strings.Contains(out.String(), "ID1 dropped") {
		t.Errorf("calls = %d, log = %q; want no call and a log line", len(p.calls), out)
	}
}

func TestLogNeverHoldsSecretTokenOrText(t *testing.T) {
	out := captureLog(t)
	p := newPortal(t, func(received, int) int { return http.StatusBadGateway })
	d := newTestDispatcher(t, p, time.Millisecond)
	d.enqueue(testToken, "incoming", "a", "ID1", "private words")
	drain(t, d)
	p.Close() // now with no portal at all
	d.enqueue(testToken, "incoming", "a", "ID2", "private words")
	drain(t, d)
	for _, private := range []string{testSecret, testToken, "private words"} {
		if strings.Contains(out.String(), private) {
			t.Errorf("the log holds %q:\n%s", private, out)
		}
	}
	if !strings.Contains(out.String(), "ID2") {
		t.Errorf("the log does not name the dropped message:\n%s", out)
	}
}

// A lane that never gets empty must not keep the bodies it has already sent.
func TestLaneForgetsSentCalls(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	to := d.destinations[testToken]
	next := job{target: to.target, budget: to.messages, call: callIncoming, body: []byte("{}")}
	waiting := []job{next, next}
	d.lanes["lane"] = waiting
	d.lanesWG.Add(1)
	d.runLane("lane")
	for i, sent := range waiting {
		if sent.body != nil {
			t.Errorf("the body of call %d is still in memory", i)
		}
	}
}
