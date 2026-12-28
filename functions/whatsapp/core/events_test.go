package whatsapp_core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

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

func TestPhoneNumber(t *testing.T) {
	phone := types.NewJID("919876543210", types.DefaultUserServer)
	lid := types.NewJID("555", types.HiddenUserServer)
	lookup := fakeLookup{"555": "911111111111"}
	cases := []struct {
		name      string
		lookup    phoneLookup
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

func TestEventTapSeesSentMessages(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	var got []string
	EventTap = func(connection *WhatsappConnection, evt any) {
		switch evt := evt.(type) {
		case *MessageSent:
			got = append(got, connection.Token+" "+evt.ID)
		case *SendFinished:
			got = append(got, "finished "+strings.Join(evt.IDs, "+"))
		}
	}
	t.Cleanup(func() { EventTap = nil })
	connection := &WhatsappConnection{Token: "token-1"}

	client := &fakeClient{}
	reporting := &reportingClient{mediaClient: client, connection: connection}
	sendTextWith(context.Background(), reporting, []string{"111", "222"}, "hi")
	reporting.finish()
	if want := "token-1 ID-1,token-1 ID-2,finished ID-1+ID-2"; strings.Join(got, ",") != want {
		t.Errorf("tap got %v, want %s", got, want)
	}

	got = nil
	client.sendErr = errors.New("send boom")
	reporting = &reportingClient{mediaClient: client, connection: connection}
	sendTextWith(context.Background(), reporting, []string{"111"}, "hi")
	reporting.finish()
	if len(got) != 0 {
		t.Errorf("tap got %v for a failed send, want nothing", got)
	}
}
