package whatsapp_webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func receipt(kind types.ReceiptType, ids ...string) *events.Receipt {
	return &events.Receipt{
		MessageSource: types.MessageSource{Chat: visitor, Sender: visitor},
		MessageIDs:    ids, Timestamp: sentAt, Type: kind,
	}
}

func TestStatus(t *testing.T) {
	cases := []struct {
		name string
		evt  any
		want string
	}{
		{"delivered", receipt(types.ReceiptTypeDelivered, "3EB0CC"), "delivered"},
		{"read", receipt(types.ReceiptTypeRead, "3EB0CC"), "read"},
		{"voice note played", receipt(types.ReceiptTypePlayed, "3EB0CC"), "read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := `{"message_id":"3EB0CC","status":"` + tc.want + `","timestamp":1798349400,"lid":"","group_id":"","from_me":true}`
			wantCall(t, report(t, tc.evt), "status", want)
		})
	}
}

// A status says which chat the message is in. The number itself always wrote it.
func TestStatusNamesTheChat(t *testing.T) {
	sent := func(to types.JID) *whatsapp_core.MessageSent {
		return &whatsapp_core.MessageSent{ID: "3EB0CC", Timestamp: sentAt, To: to}
	}
	fromLID := receipt(types.ReceiptTypeRead, "3EB0CC")
	fromLID.Chat, fromLID.Sender, fromLID.SenderAlt = visitorLID, visitorLID, visitor
	cases := []struct {
		name               string
		evt                any
		book               addressBook
		status, lid, group string
	}{
		{"sent to a LID", sent(visitorLID), noPairs, "sent", "555@lid", ""},
		{"sent to a number", sent(visitor), addressBook{visitor: visitorLID}, "sent", "555@lid", ""},
		{"sent to a number without a known LID", sent(visitor), noPairs, "sent", "", ""},
		{"sent to a group", sent(group), noPairs, "sent", "", "1203630@g.us"},
		{"read by a LID", fromLID, noPairs, "read", "555@lid", ""},
		{"read by a number", receipt(types.ReceiptTypeRead, "3EB0CC"), addressBook{visitor: visitorLID}, "read", "555@lid", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPortal(t, nil)
			d := newTestDispatcher(t, p)
			d.HandleEvent(testToken, tc.book, tc.evt)
			d.HandleEvent(testToken, tc.book, &whatsapp_core.SendFinished{IDs: []types.MessageID{"3EB0CC"}})
			drain(t, d)
			wantCall(t, p.calls, "status", `{"message_id":"3EB0CC","status":"`+tc.status+
				`","timestamp":1798349400,"lid":"`+tc.lid+`","group_id":"`+tc.group+`","from_me":true}`)
		})
	}
}

// One person of many got or read it, which says nothing about the group. This
// holds also where group messages are on.
func TestGroupReceiptsAreNotReported(t *testing.T) {
	for _, kind := range []types.ReceiptType{types.ReceiptTypeDelivered, types.ReceiptTypeRead, types.ReceiptTypePlayed} {
		evt := receipt(kind, "ID1")
		evt.Chat, evt.IsGroup = group, true
		if calls := reportWith(t, noPairs, true, evt); len(calls) != 0 {
			t.Errorf("receipt %q: the portal got %+v, want nothing", kind, calls)
		}
	}
}

// A receipt from a member proves that a message WhatsApp did not confirm in time
// reached the group. It is reported once, as sent, however many members answer.
func TestFirstGroupReceiptReportsAnUnconfirmedMessageAsSent(t *testing.T) {
	const want = `{"message_id":"ID1","status":"sent","timestamp":1798349400,"reference":"order-7","to":"1203630@g.us","lid":"","group_id":"1203630@g.us","from_me":true}`
	groupReceipt := func(kind types.ReceiptType) *events.Receipt {
		evt := receipt(kind, "ID1")
		evt.Chat, evt.IsGroup = group, true
		return evt
	}
	ownDevice := groupReceipt(types.ReceiptTypeRead)
	ownDevice.IsFromMe = true
	started := &whatsapp_core.SendStarted{ID: "ID1", Reference: "order-7", To: "1203630@g.us"}
	confirmed := &whatsapp_core.MessageSent{ID: "ID1", Timestamp: sentAt, To: group}
	finished := &whatsapp_core.SendFinished{IDs: []types.MessageID{"ID1"}}
	delivered, read := groupReceipt(types.ReceiptTypeDelivered), groupReceipt(types.ReceiptTypeRead)

	cases := []struct {
		name string
		evts []any
		sent bool
	}{
		{"receipts after the send call", []any{started, finished, delivered, delivered, read}, true},
		{"receipts during the send call", []any{started, delivered, read, finished, read}, true},
		{"a receipt before WhatsApp's answer", []any{started, delivered, confirmed, read, finished, read}, true},
		{"confirmed, then receipts", []any{started, confirmed, finished, delivered, read}, true},
		{"no receipt", []any{started, finished}, false},
		{"a receipt that proves nothing", []any{started, finished, ownDevice, groupReceipt(types.ReceiptTypeRetry)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPortal(t, nil)
			d := newTestDispatcher(t, p)
			for _, evt := range tc.evts {
				d.HandleEvent(testToken, noPairs, evt)
			}
			drain(t, d)
			if tc.sent {
				wantCall(t, p.calls, "status", want)
			} else if len(p.calls) != 0 {
				t.Errorf("the portal got %+v, want nothing", p.calls)
			}
			if len(d.held) != 0 {
				t.Errorf("%d messages are still held", len(d.held))
			}
		})
	}
}

func TestReceiptForSeveralMessagesMakesOneCallEach(t *testing.T) {
	calls := report(t, receipt(types.ReceiptTypeRead, "ID1", "ID2", "ID3"))
	if len(calls) != 3 {
		t.Fatalf("the portal got %d calls, want 3", len(calls))
	}
	all := calls[0].body + calls[1].body + calls[2].body
	for _, id := range []string{"ID1", "ID2", "ID3"} {
		if strings.Count(all, id) != 1 {
			t.Errorf("%s is not reported exactly once: %s", id, all)
		}
	}
}

func TestSkippedReceipts(t *testing.T) {
	ownDevice := receipt(types.ReceiptTypeRead, "ID1")
	ownDevice.IsFromMe = true
	group := receipt(types.ReceiptTypeRead, "ID1")
	group.Chat, group.IsGroup = types.NewJID("1-2", types.GroupServer), true
	ownList := receipt(types.ReceiptTypeRead, "ID1")
	ownList.Chat, ownList.IsGroup = types.NewJID("123", types.BroadcastServer), true

	cases := map[string]*events.Receipt{
		"read on an own device": ownDevice,
		"group":                 group,
		"own broadcast list":    ownList,
		"copy to own device":    receipt(types.ReceiptTypeSender, "ID1"),
		"could not decrypt":     receipt(types.ReceiptTypeRetry, "ID1"),
	}
	for name, evt := range cases {
		t.Run(name, func(t *testing.T) {
			if calls := report(t, evt); len(calls) != 0 {
				t.Errorf("the portal got %+v, want nothing", calls)
			}
		})
	}
}

func TestStatusWaitsAndKeepsOrder(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.statusDelay = 200 * time.Millisecond
	start := time.Now()
	d.HandleEvent(testToken, noPairs, &whatsapp_core.MessageSent{ID: "ID1", Timestamp: sentAt})
	d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeDelivered, "ID1"))
	d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeRead, "ID1"))
	d.HandleEvent(testToken, noPairs, &whatsapp_core.SendFinished{IDs: []types.MessageID{"ID1"}})

	for _, want := range []string{"sent", "delivered", "read"} {
		if got := p.next(t); !strings.Contains(got.body, want) {
			t.Fatalf("got %s, want status %s", got.body, want)
		}
	}
	if waited := time.Since(start); waited < d.statusDelay {
		t.Errorf("the statuses came after %s, want at least %s", waited, d.statusDelay)
	}
}

// The caller learns the ids when the whole send call is over. For audio with a
// text that is after the text, however long it takes.
func TestStatusWaitsForTheEndOfTheSendCall(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.HandleEvent(testToken, noPairs, &whatsapp_core.MessageSent{ID: "AUDIO", Timestamp: sentAt})
	d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeDelivered, "AUDIO"))
	drain(t, d)
	if len(p.calls) != 0 {
		t.Fatalf("the portal got %+v before the send call was over", p.calls)
	}
	d.HandleEvent(testToken, noPairs, &whatsapp_core.SendFinished{IDs: []types.MessageID{"AUDIO", "TEXT"}})
	drain(t, d)
	want := []string{
		`{"message_id":"AUDIO","status":"sent","timestamp":1798349400,"lid":"","group_id":"","from_me":true}`,
		`{"message_id":"AUDIO","status":"delivered","timestamp":1798349400,"lid":"","group_id":"","from_me":true}`,
	}
	if len(p.calls) != 2 || p.calls[0].body != want[0] || p.calls[1].body != want[1] {
		t.Errorf("the portal got %+v, want %v", p.calls, want)
	}
	if len(d.held) != 0 {
		t.Errorf("%d messages are still held", len(d.held))
	}
}

// A receipt can come while the send still waits for WhatsApp's answer, also for
// a send that then ends without one.
func TestReceiptDuringTheSendIsHeld(t *testing.T) {
	for name, confirmed := range map[string]bool{"confirmed": true, "unconfirmed": false} {
		t.Run(name, func(t *testing.T) {
			p := newPortal(t, nil)
			d := newTestDispatcher(t, p)
			d.HandleEvent(testToken, noPairs, &whatsapp_core.SendStarted{ID: "ID1"})
			d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeDelivered, "ID1"))
			want := []string{"delivered"}
			if confirmed {
				d.HandleEvent(testToken, noPairs, &whatsapp_core.MessageSent{ID: "ID1", Timestamp: sentAt})
				want = []string{"sent", "delivered"}
			}
			drain(t, d)
			if len(p.calls) != 0 {
				t.Fatalf("the portal got %+v before the send call was over", p.calls)
			}
			d.HandleEvent(testToken, noPairs, &whatsapp_core.SendFinished{IDs: []types.MessageID{"ID1"}})
			for _, status := range want {
				if got := p.next(t); !strings.Contains(got.body, status) {
					t.Errorf("got %s, want status %s", got.body, status)
				}
			}
			drain(t, d)
			if len(d.held) != 0 {
				t.Errorf("%d messages are still held", len(d.held))
			}
		})
	}
}

// The portal needs its time to store the id also while the server stops.
func TestStatusKeepsItsDelayAtShutdown(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.statusDelay = 300 * time.Millisecond
	d.Flush()
	start := time.Now()
	d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeRead, "ID1"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d.Close(ctx)
	p.next(t)
	if waited := time.Since(start); waited < d.statusDelay {
		t.Errorf("the status came after %s, want at least %s", waited, d.statusDelay)
	}
}

// A status that waits longer than Close may take does not hold up the stop.
func TestCloseEndsInTimeWithAWaitingStatus(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.statusDelay = time.Hour
	d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeRead, "ID1"))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	d.Close(ctx)
	drain(t, d)
	if len(p.calls) != 0 {
		t.Errorf("the portal got %+v, want nothing", p.calls)
	}
}

// Statuses have their own limit, so a flood of them cannot push out what
// visitors write.
func TestStatusesLeaveRoomForMessages(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.destinations[testToken].statuses.pending = maxPendingStatus
	d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeRead, "ID1"))
	d.HandleEvent(testToken, noPairs, toStall(text("hi")))
	drain(t, d)
	if len(p.calls) != 1 || !strings.HasSuffix(p.calls[0].path, "/incoming") {
		t.Errorf("the portal got %+v, want only the message", p.calls)
	}
}

// A receipt can come at the moment the send call ends. It must not overtake the
// statuses that were held until then.
func TestReceiptAtTheEndOfTheSendCallKeepsOrder(t *testing.T) {
	// Two statuses each: more would not fit in the queue when it empties slowly.
	const messages = maxPendingStatus / 2
	var mu sync.Mutex
	first := make(map[string]string, messages)
	portal := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var status messageStatus
		if err := json.NewDecoder(r.Body).Decode(&status); err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if _, ok := first[status.MessageID]; !ok {
			first[status.MessageID] = status.Status
		}
	}))
	defer portal.Close()
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
		testToken: {PortalURL: portal.URL, Secret: testSecret},
	})
	d.statusDelay = 0

	for i := range messages {
		id := strconv.Itoa(i)
		d.HandleEvent(testToken, noPairs, &whatsapp_core.SendStarted{ID: id})
		d.HandleEvent(testToken, noPairs, &whatsapp_core.MessageSent{ID: id, Timestamp: sentAt})
		var both sync.WaitGroup
		both.Go(func() {
			d.HandleEvent(testToken, noPairs, &whatsapp_core.SendFinished{IDs: []types.MessageID{id}})
		})
		both.Go(func() {
			d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeDelivered, id))
		})
		both.Wait()
	}
	drain(t, d)

	mu.Lock()
	defer mu.Unlock()
	wrong := 0
	for _, status := range first {
		if status != statusSent {
			wrong++
		}
	}
	if len(first) != messages || wrong != 0 {
		t.Errorf("%d of %d messages reported, %d of them did not start with sent", len(first), messages, wrong)
	}
}
