package whatsapp_core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type fakeLookup map[string]string

func (f fakeLookup) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	if lid.Server != types.HiddenUserServer {
		return types.JID{}, errors.New("not a LID")
	}
	if number, ok := f[lid.User]; ok {
		return types.NewJID(number, types.DefaultUserServer), nil
	}
	return types.JID{}, nil
}

func (f fakeLookup) GetLIDForPN(_ context.Context, number types.JID) (types.JID, error) {
	if number.Server != types.DefaultUserServer {
		return types.JID{}, errors.New("not a phone number")
	}
	for lid, known := range f {
		if known == number.User {
			return types.NewJID(lid, types.HiddenUserServer), nil
		}
	}
	return types.JID{}, nil
}

func TestLID(t *testing.T) {
	phone := types.NewJID("911111111111", types.DefaultUserServer)
	device := types.NewADJID("555", 0, 3)
	device.Server = types.HiddenUserServer
	lookup := fakeLookup{"555": "911111111111"}
	cases := []struct {
		name      string
		lookup    addressLookup
		addresses []types.JID
		want      string
	}{
		{"LID", nil, []types.JID{types.NewJID("555", types.HiddenUserServer)}, "555@lid"},
		{"LID of a linked device", nil, []types.JID{device}, "555@lid"},
		{"hosted LID", nil, []types.JID{types.NewJID("555", types.HostedLIDServer)}, "555@lid"},
		{"LID wins over an earlier phone number", nil, []types.JID{phone, types.NewJID("666", types.HiddenUserServer)}, "666@lid"},
		{"phone number from the store", lookup, []types.JID{phone, {}}, "555@lid"},
		{"hosted phone number from the store", lookup, []types.JID{types.NewJID("911111111111", types.HostedServer)}, "555@lid"},
		{"unknown phone number", fakeLookup{}, []types.JID{phone}, ""},
		{"phone number without a store", nil, []types.JID{phone}, ""},
		{"group", lookup, []types.JID{types.NewJID("555", types.GroupServer)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hiddenID(tc.lookup, tc.addresses); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// countingLookup counts the lookups of a hidden id.
type countingLookup struct {
	fakeLookup
	asked int
}

func (c *countingLookup) GetLIDForPN(ctx context.Context, number types.JID) (types.JID, error) {
	c.asked++
	return c.fakeLookup.GetLIDForPN(ctx, number)
}

// An address without a user leads nowhere, so the store is not asked for it.
func TestHiddenIDSkipsEmptyAddresses(t *testing.T) {
	lookup := &countingLookup{fakeLookup: fakeLookup{}}
	empty := []types.JID{{}, types.NewJID("", types.DefaultUserServer), types.NewJID("", types.HostedServer)}
	if got := hiddenID(lookup, empty); got != "" || lookup.asked != 0 {
		t.Errorf("got %q after %d lookups, want none", got, lookup.asked)
	}
}

func TestPhoneNumber(t *testing.T) {
	phone := types.NewJID("919876543210", types.DefaultUserServer)
	lid := types.NewJID("555", types.HiddenUserServer)
	lookup := fakeLookup{"555": "911111111111"}
	cases := []struct {
		name      string
		lookup    addressLookup
		addresses []types.JID
		want      string
	}{
		{"phone address", nil, []types.JID{phone}, "919876543210"},
		{"phone wins over an earlier LID", lookup, []types.JID{lid, phone}, "919876543210"},
		{"LID from the store", lookup, []types.JID{lid, {}}, "911111111111"},
		{"hosted LID from the store", lookup, []types.JID{types.NewJID("555", types.HostedLIDServer)}, "911111111111"},
		{"unknown LID", fakeLookup{}, []types.JID{lid}, ""},
		{"LID without a store", nil, []types.JID{lid}, ""},
		{"group", lookup, []types.JID{types.NewJID("555", types.GroupServer)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := phoneNumber(tc.lookup, tc.addresses); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEventTapSeesEvents(t *testing.T) {
	var gotToken string
	var gotEvent any
	EventTap = func(connection *WhatsappConnection, evt any) {
		gotToken, gotEvent = connection.Token, evt
	}
	t.Cleanup(func() { EventTap = nil })

	evt := &events.OfflineSyncCompleted{}
	connection := &WhatsappConnection{Token: "token-1"}
	connection.eventHandler(evt)
	if gotToken != "token-1" || gotEvent != evt {
		t.Errorf("tap got %q %v", gotToken, gotEvent)
	}
	if !connection.SyncFinished() {
		t.Error("the connection did not handle the event itself")
	}
}

// idClient answers the id it was given, as whatsmeow does.
type idClient struct{ *fakeClient }

func (c idClient) SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	sent, err := c.fakeClient.SendMessage(ctx, to, message)
	sent.ID = extra[0].ID
	return sent, err
}

// The tap learns the id before the message goes out, because a receipt can come
// before the send returns. SendFinished names the ids of failed sends too.
func TestEventTapSeesTheWholeSendCall(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	var got []string
	EventTap = func(connection *WhatsappConnection, evt any) {
		switch evt := evt.(type) {
		case *SendStarted:
			got = append(got, connection.Token+" started "+evt.ID)
		case *MessageSent:
			got = append(got, "sent "+evt.ID)
		case *SendFinished:
			got = append(got, "finished "+strings.Join(evt.IDs, "+"))
		}
	}
	t.Cleanup(func() { EventTap = nil })

	client := &fakeClient{}
	send := func(to ...string) (string, SendResults) {
		got = nil
		n := 0
		reporting := &reportingClient{
			mediaClient: idClient{client}, connection: &WhatsappConnection{Token: "token-1"},
			newID: func() string { n++; return fmt.Sprintf("NEW-%d", n) },
		}
		results := sendTextWith(context.Background(), reporting, to, "hi")
		reporting.finish()
		return strings.Join(got, ","), results
	}

	events, results := send("111", "222")
	if want := "token-1 started NEW-1,sent NEW-1,token-1 started NEW-2,sent NEW-2,finished NEW-1+NEW-2"; events != want {
		t.Errorf("tap got %s, want %s", events, want)
	}
	if results["111"].ID != "NEW-1" || results["222"].ID != "NEW-2" {
		t.Errorf("results = %v, want the ids the tap got", results)
	}

	client.sendErr = whatsmeow.ErrMessageTimedOut
	if events, _ := send("111"); events != "token-1 started NEW-1,finished NEW-1" {
		t.Errorf("tap got %s for a send without an answer", events)
	}
}
