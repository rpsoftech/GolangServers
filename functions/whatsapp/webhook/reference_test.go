package whatsapp_webhook

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow/types"
)

// sendWith plays the events of a send of one message.
func sendWith(d *Dispatcher, token, id, reference, to string) {
	d.HandleEvent(token, noPairs, &whatsapp_core.SendStarted{ID: id, Reference: reference, To: to})
	d.HandleEvent(token, noPairs, &whatsapp_core.MessageSent{ID: id, Timestamp: sentAt})
	d.HandleEvent(token, noPairs, &whatsapp_core.SendFinished{IDs: []types.MessageID{id}})
}

func TestStatusBodyWithAndWithoutAReference(t *testing.T) {
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	for _, tc := range []struct{ id, reference, want string }{
		{"ID1", "order-7", `{"message_id":"ID1","status":"sent","timestamp":1798349400,"reference":"order-7","to":"911111111111","lid":"","group_id":"","from_me":true}`},
		{"ID2", "", `{"message_id":"ID2","status":"sent","timestamp":1798349400,"lid":"","group_id":"","from_me":true}`},
	} {
		sendWith(d, testToken, tc.id, tc.reference, "911111111111")
		if got := p.next(t); got.body != tc.want {
			t.Errorf("got %s, want %s", got.body, tc.want)
		}
	}
	if known := d.destinations[testToken].references.age.Len(); known != 1 {
		t.Errorf("%d messages remembered, want only the one with a reference", known)
	}
}

// Message ids are only looked up within their token, and a token that sends
// much does not push out what another one remembers.
func TestReferencesPerToken(t *testing.T) {
	const other = "other-token-99"
	p := newPortal(t, nil)
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
		testToken: {PortalURL: p.URL, Secret: testSecret},
		other:     {PortalURL: p.URL, Secret: testSecret},
	})
	d.statusDelay = 0
	d.destinations[other].references.max = 2

	d.HandleEvent(testToken, noPairs, &whatsapp_core.SendStarted{ID: "MINE", Reference: "a", To: "911111111111"})
	d.HandleEvent(testToken, noPairs, &whatsapp_core.SendFinished{IDs: []types.MessageID{"MINE"}})
	for i := range 5 {
		id := fmt.Sprint("OTHER", i)
		d.HandleEvent(other, noPairs, &whatsapp_core.SendStarted{ID: id, Reference: "b", To: "922222222222"})
		d.HandleEvent(other, noPairs, &whatsapp_core.SendFinished{IDs: []types.MessageID{id}})
	}

	d.HandleEvent(other, noPairs, receipt(types.ReceiptTypeRead, "MINE"))
	if got := p.next(t); strings.Contains(got.body, "reference") {
		t.Errorf("the other token got %s", got.body)
	}
	d.HandleEvent(testToken, noPairs, receipt(types.ReceiptTypeRead, "MINE"))
	if got := p.next(t); !strings.Contains(got.body, `"reference":"a"`) {
		t.Errorf("the reference was pushed out: %s", got.body)
	}
	// The oldest go first, and a status without its reference still goes out.
	for id, known := range map[string]bool{"OTHER2": false, "OTHER4": true} {
		d.HandleEvent(other, noPairs, receipt(types.ReceiptTypeRead, id))
		if got := p.next(t); strings.Contains(got.body, `"reference":"b"`) != known || !strings.Contains(got.body, id) {
			t.Errorf("got %s, want the reference: %v", got.body, known)
		}
	}
}

func TestReferencesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newReferences(maxReferences)
		for i := range maxReferences + 10 {
			r.remember(fmt.Sprint(i), sendReference{Reference: "x"})
		}
		if len(r.byID) != maxReferences || r.age.Len() != maxReferences {
			t.Errorf("%d and %d remembered, want %d", len(r.byID), r.age.Len(), maxReferences)
		}
		if r.of("9").Reference != "" || r.of("10").Reference != "x" {
			t.Error("the oldest were not the ones that were forgotten")
		}

		time.Sleep(referenceAge - time.Second)
		r.remember("late", sendReference{Reference: "y"})
		r.remember("late", sendReference{Reference: "z"}) // the same id twice counts once
		if r.of("20").Reference != "x" {
			t.Error("forgotten before its time")
		}
		time.Sleep(time.Second)
		if r.of("20").Reference != "" || r.of("late").Reference != "z" || len(r.byID) != 1 || r.age.Len() != 1 {
			t.Errorf("%d and %d remembered after a week, want only the late one", len(r.byID), r.age.Len())
		}
	})
}
