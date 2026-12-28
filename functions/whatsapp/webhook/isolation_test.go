package whatsapp_webhook

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow/types"
)

const hungToken = "token-hung"

// newHungPortal is a portal that takes calls and does not answer until the
// test ends. started gets the path of each call. hangs picks the calls that
// hang; nil means all.
func newHungPortal(t *testing.T, hangs func(path string) bool) (server *httptest.Server, started chan string) {
	t.Helper()
	release := make(chan struct{})
	started = make(chan string, 1000)
	server = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		started <- r.URL.Path
		if hangs == nil || hangs(r.URL.Path) {
			<-release
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) }) // runs before server.Close
	return server, started
}

// closeNow stops d without waiting for calls that hang.
func closeNow(t *testing.T, d *Dispatcher) {
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d.Close(ctx)
	})
}

func waitFor(t *testing.T, started <-chan string, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d calls reached the portal", i, n)
		}
	}
}

func TestHungPortalDoesNotHoldUpAnotherToken(t *testing.T) {
	hung, started := newHungPortal(t, nil)
	healthy := newPortal(t, nil)
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
		hungToken: {PortalURL: hung.URL, Secret: testSecret},
		testToken: {PortalURL: healthy.URL, Secret: testSecret},
	})
	d.statusDelay = 0
	closeNow(t, d)

	for i := range 3 * maxParallel {
		id := fmt.Sprintf("ID%d", i)
		d.enqueue(hungToken, callIncoming, id, id, nil)
		d.HandleEvent(hungToken, testPhone, receipt(types.ReceiptTypeRead, id))
	}
	waitFor(t, started, maxParallel+maxParallelStatus) // every slot of the token is taken

	d.HandleEvent(testToken, testPhone, toStall(text("hi")))
	d.HandleEvent(testToken, testPhone, receipt(types.ReceiptTypeRead, "ID1"))
	healthy.next(t)
	healthy.next(t)
}

func TestHungStatusesDoNotHoldUpMessages(t *testing.T) {
	portal, started := newHungPortal(t, func(path string) bool { return strings.HasSuffix(path, "/"+callStatus) })
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{testToken: {PortalURL: portal.URL, Secret: testSecret}})
	d.statusDelay = 0
	closeNow(t, d)

	for i := range 3 * maxParallel {
		d.HandleEvent(testToken, testPhone, receipt(types.ReceiptTypeRead, fmt.Sprintf("ID%d", i)))
	}
	waitFor(t, started, maxParallelStatus)

	d.HandleEvent(testToken, testPhone, toStall(text("hi")))
	select {
	case path := <-started:
		if !strings.HasSuffix(path, "/"+callIncoming) {
			t.Errorf("got a call to %s, want the message: too many statuses are open", path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message waited for the statuses")
	}
}

func TestFullQueueOfOneTokenDoesNotDropAnother(t *testing.T) {
	p := newPortal(t, nil)
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
		hungToken: {PortalURL: p.URL, Secret: testSecret},
		testToken: {PortalURL: p.URL, Secret: testSecret},
	})
	d.destinations[hungToken].messages.pending = maxPending
	d.enqueue(hungToken, callIncoming, "a", "ID1", "full")
	d.enqueue(testToken, callIncoming, "a", "ID2", "other")
	drain(t, d)
	if len(p.calls) != 1 || p.calls[0].body != `"other"` {
		t.Errorf("the portal got %+v, want only the call of the other token", p.calls)
	}
	if left := d.destinations[testToken].messages.pending; left != 0 {
		t.Errorf("%d calls still count as waiting, want 0", left)
	}
}
