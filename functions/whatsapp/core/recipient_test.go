package whatsapp_core

import (
	"context"
	"testing"
	"time"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow/types"
)

func TestParseAddress(t *testing.T) {
	good := map[string]types.JID{
		"123456789012345@lid":          types.NewJID("123456789012345", types.HiddenUserServer),
		"120363012345678901@g.us":      types.NewJID("120363012345678901", types.GroupServer),
		"919876543210-1600000000@g.us": types.NewJID("919876543210-1600000000", types.GroupServer),
	}
	for text, want := range good {
		if got, ok := ParseAddress(text); !ok || got != want {
			t.Errorf("%q = %v %v, want %v", text, got, ok, want)
		}
	}
	for _, text := range []string{
		"", "919876543210", "@lid", "@g.us", "123456@lid", "+123456789012345@lid", "123456789012345:5@lid", "12345678901-2345@lid",
		"123456789012345@LID", "123456789012345@lid@lid", "abc@g.us", "-120363012345@g.us", "120363012345-@g.us",
		"1203630-123-45@g.us", "919876543210@s.whatsapp.net", "status@broadcast", "123456789@newsletter", "123456789@hosted.lid",
	} {
		if got, ok := ParseAddress(text); ok {
			t.Errorf("%q was taken as %v", text, got)
		}
	}
}

// useGroupMessages sets groupMessages for the token of the test connection.
func useGroupMessages(t *testing.T, on bool) {
	old := whatsapp_config.WhatsappNumberConfigMap
	t.Cleanup(func() { whatsapp_config.WhatsappNumberConfigMap = old })
	whatsapp_config.WhatsappNumberConfigMap = &whatsapp_interfaces.IServerConfig{
		Webhooks: map[string]whatsapp_interfaces.WebhookConfig{"token-1": {GroupMessages: on}, "token-2": {GroupMessages: !on}},
	}
}

// numbersOnly fails the test when WhatsApp is asked about an address.
type numbersOnly struct {
	*slowClient
	t *testing.T
}

func (c numbersOnly) IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	if len(phones) != 1 || phones[0] != "+919876543210" {
		c.t.Errorf("WhatsApp was asked for the number %v", phones)
	}
	return c.slowClient.IsOnWhatsApp(ctx, phones)
}

// A number is looked up as before. A LID and a group are addresses already, and
// each message names its own recipient to the tap.
func TestSendToAddresses(t *testing.T) {
	const lid, group = "123456789012345@lid", "120363012345678901@g.us"
	to := []string{"919876543210", lid, group}
	sends := map[string]func(*WhatsappConnection) SendResults{
		"text": func(c *WhatsappConnection) SendResults { return c.SendTextMessage(context.Background(), to, "hi") },
		"media": func(c *WhatsappConnection) SendResults {
			return c.SendMediaFileBase64(context.Background(), to, "AAAA", "a.txt", "hi")
		},
	}
	for name, send := range sends {
		for _, groups := range []bool{true, false} {
			t.Run(name+map[bool]string{true: " groups on", false: " groups off"}[groups], func(t *testing.T) {
				useTempLog(t, time.Now())
				useGroupMessages(t, groups)
				fake := &fakeClient{}
				old := clientFor
				clientFor = func(*WhatsappConnection) sendingClient {
					return numbersOnly{&slowClient{fakeClient: fake, receive: func(types.MessageID) {}}, t}
				}
				var started []string
				var sentTo []types.JID
				EventTap = func(_ *WhatsappConnection, evt any) {
					switch evt := evt.(type) {
					case *SendStarted:
						started = append(started, evt.To)
					case *MessageSent:
						sentTo = append(sentTo, evt.To)
					}
				}
				t.Cleanup(func() { clientFor, EventTap = old, nil })

				results := send(&WhatsappConnection{Token: "token-1"})
				want := to
				if !groups {
					want = to[:2]
				}
				if len(results) != 3 || results[to[0]].ID == "" || results[lid].ID == "" || (results[group].ID != "") != groups {
					t.Errorf("results = %v", results)
				}
				if len(started) != len(want) || len(fake.sent) != len(want) || len(sentTo) != len(want) {
					t.Fatalf("started %v, sent %v, tap got %v, want %v", started, fake.sent, sentTo, want)
				}
				for i, recipient := range want {
					address, ok := ParseAddress(recipient)
					if !ok {
						address = types.NewJID(recipient, types.DefaultUserServer)
					}
					if started[i] != recipient || fake.sent[i].to != address || sentTo[i] != address {
						t.Errorf("message %d: started for %s, sent to %v, tap got %v, want %s", i, started[i], fake.sent[i].to, sentTo[i], recipient)
					}
				}
			})
		}
	}
}

// Without a setting nothing goes to a group, and nothing is uploaded for it.
func TestGroupIsOffWithoutASetting(t *testing.T) {
	useTempLog(t, time.Now())
	old, oldClient := whatsapp_config.WhatsappNumberConfigMap, clientFor
	t.Cleanup(func() { whatsapp_config.WhatsappNumberConfigMap, clientFor = old, oldClient })
	fake := &fakeClient{}
	clientFor = func(*WhatsappConnection) sendingClient { return &slowClient{fakeClient: fake} }
	for name, config := range map[string]*whatsapp_interfaces.IServerConfig{"no config": nil, "no webhook": {}} {
		whatsapp_config.WhatsappNumberConfigMap = config
		const group = "120363012345678901@g.us"
		results := (&WhatsappConnection{Token: "token-1"}).SendMediaFileBase64(context.Background(), []string{group}, "AAAA", "a.txt", "")
		if results[group].ID != "" || fake.uploads != 0 || len(fake.sent) != 0 {
			t.Errorf("%s: results %v, %d uploads, %d sent", name, results, fake.uploads, len(fake.sent))
		}
	}
}
