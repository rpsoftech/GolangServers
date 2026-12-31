package whatsapp_webhook

import (
	"strings"
	"testing"
	"time"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

var (
	visitor    = types.NewJID("919876543210", types.DefaultUserServer)
	visitorLID = types.NewJID("555", types.HiddenUserServer)
	stallPhone = types.NewJID("911234567890", types.DefaultUserServer)
	stallLID   = types.NewJID("777", types.HiddenUserServer)
	group      = types.NewJID("1203630", types.GroupServer)
	sentAt     = time.Unix(1798349400, 0)
)

// addressBook knows the addresses of the message itself and the pairs of LID
// and phone number in it, like the device store.
type addressBook map[types.JID]types.JID

// noPairs is a store without LID mappings.
var noPairs = addressBook{}

func (b addressBook) find(server string, addresses []types.JID) types.JID {
	for _, address := range addresses {
		if address.Server == server {
			return address
		}
	}
	for _, address := range addresses {
		if other := b[address]; other.Server == server {
			return other
		}
	}
	return types.JID{}
}

func (b addressBook) PhoneNumber(addresses ...types.JID) string {
	return b.find(types.DefaultUserServer, addresses).User
}

func (b addressBook) LID(addresses ...types.JID) string {
	if found := b.find(types.HiddenUserServer, addresses); !found.IsEmpty() {
		return found.String()
	}
	return ""
}

func text(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }

func toStall(msg *waE2E.Message) *events.Message {
	return &events.Message{Message: msg, Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: visitor, Sender: visitor},
		ID:            "3EB0AA", PushName: "Mehta Jewellers", Timestamp: sentAt,
	}}
}

func byHand(msg *waE2E.Message) *events.Message {
	return &events.Message{Message: msg, Info: types.MessageInfo{
		MessageSource: types.MessageSource{Chat: visitor, Sender: stallPhone, IsFromMe: true},
		ID:            "3EB0BB", PushName: "Stall", Timestamp: sentAt,
	}}
}

// report hands evt to a dispatcher and returns the calls the portal got.
func report(t *testing.T, evt any) []received {
	t.Helper()
	return reportWith(t, noPairs, false, evt)
}

func reportWith(t *testing.T, book addressBook, groupMessages bool, evt any) []received {
	t.Helper()
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	to := d.destinations[testToken]
	to.groupMessages = groupMessages
	d.destinations[testToken] = to
	d.HandleEvent(testToken, book, evt)
	drain(t, d)
	return p.calls
}

func inGroup(evt *events.Message) *events.Message {
	evt.Info.Chat, evt.Info.IsGroup = group, true
	return evt
}

func wantCall(t *testing.T, calls []received, call, body string) {
	t.Helper()
	if len(calls) != 1 {
		t.Fatalf("the portal got %d calls, want 1: %+v", len(calls), calls)
	}
	if calls[0].path != basePath+call || calls[0].body != body {
		t.Errorf("got  %s %s\nwant %s %s", calls[0].path, calls[0].body, basePath+call, body)
	}
}

func TestIncomingMessage(t *testing.T) {
	const old = `{"message_id":"3EB0AA","from":"919876543210","name":"Mehta Jewellers","text":"Hi (EXH4)","timestamp":1798349400`
	want := old + `,"lid":"","group_id":"","from_me":false}`
	wantWithLID := old + `,"lid":"555@lid","group_id":"","from_me":false}`
	wantCall(t, report(t, toStall(text("Hi (EXH4)"))), "incoming", want)

	t.Run("chat addressed by LID", func(t *testing.T) {
		evt := toStall(text("Hi (EXH4)"))
		evt.Info.Chat, evt.Info.Sender, evt.Info.SenderAlt = visitorLID, visitorLID, visitor
		wantCall(t, report(t, evt), "incoming", wantWithLID)
	})
	t.Run("chat addressed by phone number, LID in the message", func(t *testing.T) {
		evt := toStall(text("Hi (EXH4)"))
		evt.Info.SenderAlt = visitorLID
		wantCall(t, report(t, evt), "incoming", wantWithLID)
	})
	t.Run("LID from the device store", func(t *testing.T) {
		wantCall(t, reportWith(t, addressBook{visitor: visitorLID}, false, toStall(text("Hi (EXH4)"))), "incoming", wantWithLID)
	})
	t.Run("only a LID", func(t *testing.T) {
		evt := toStall(text("Hi (EXH4)"))
		evt.Info.Chat, evt.Info.Sender = visitorLID, visitorLID
		wantCall(t, report(t, evt), "incoming", `{"message_id":"3EB0AA","from":"","name":"Mehta Jewellers","text":"Hi (EXH4)","timestamp":1798349400,"lid":"555@lid","group_id":"","from_me":false}`)
	})
	t.Run("from a broadcast list", func(t *testing.T) {
		evt := toStall(text("Hi (EXH4)"))
		evt.Info.Chat, evt.Info.IsGroup = types.NewJID("123", types.BroadcastServer), true
		wantCall(t, report(t, evt), "incoming", want)
	})
}

func TestOutgoingMessageByHand(t *testing.T) {
	const old = `{"message_id":"3EB0BB","to":"919876543210","text":"Yes, 999 silver","timestamp":1798349400`
	want := old + `,"lid":"","group_id":"","from_me":true}`
	wantCall(t, report(t, byHand(text("Yes, 999 silver"))), "outgoing", want)

	t.Run("chat addressed by LID", func(t *testing.T) {
		evt := byHand(text("Yes, 999 silver"))
		evt.Info.Chat, evt.Info.RecipientAlt = visitorLID, visitor
		wantCall(t, report(t, evt), "outgoing", old+`,"lid":"555@lid","group_id":"","from_me":true}`)
	})
	// Neither side has a phone number, which must not look like a note to oneself.
	t.Run("only a LID", func(t *testing.T) {
		evt := byHand(text("Yes, 999 silver"))
		evt.Info.Chat, evt.Info.Sender = visitorLID, stallLID
		wantCall(t, report(t, evt), "outgoing", `{"message_id":"3EB0BB","to":"","text":"Yes, 999 silver","timestamp":1798349400,"lid":"555@lid","group_id":"","from_me":true}`)
	})
}

func TestGroupMessagesWhenTurnedOn(t *testing.T) {
	t.Run("incoming", func(t *testing.T) {
		evt := inGroup(toStall(text("hi")))
		evt.Info.Sender, evt.Info.SenderAlt = visitorLID, visitor
		wantCall(t, reportWith(t, noPairs, true, evt), "incoming", `{"message_id":"3EB0AA","from":"919876543210","name":"Mehta Jewellers","text":"hi","timestamp":1798349400,"lid":"555@lid","group_id":"1203630@g.us","from_me":false}`)
	})
	t.Run("incoming, only a LID", func(t *testing.T) {
		evt := inGroup(toStall(text("hi")))
		evt.Info.Sender = visitorLID
		wantCall(t, reportWith(t, noPairs, true, evt), "incoming", `{"message_id":"3EB0AA","from":"","name":"Mehta Jewellers","text":"hi","timestamp":1798349400,"lid":"555@lid","group_id":"1203630@g.us","from_me":false}`)
	})
	// "to" is the group: the portal leaves such an address alone.
	t.Run("by hand", func(t *testing.T) {
		wantCall(t, reportWith(t, noPairs, true, inGroup(byHand(text("hi")))), "outgoing", `{"message_id":"3EB0BB","to":"1203630@g.us","text":"hi","timestamp":1798349400,"lid":"","group_id":"1203630@g.us","from_me":true}`)
	})

	t.Run("still left out", func(t *testing.T) {
		status := toStall(text("hi"))
		status.Info.Chat, status.Info.IsGroup = types.StatusBroadcastJID, true
		channel := toStall(text("hi"))
		channel.Info.Chat = types.NewJID("9", types.NewsletterServer)
		bot := inGroup(toStall(text("hi")))
		bot.Info.Sender = types.NewJID("9", types.BotServer)
		receipt := &events.Receipt{MessageSource: types.MessageSource{Chat: group, Sender: visitor, IsGroup: true}, MessageIDs: []string{"A"}, Type: types.ReceiptTypeRead}
		for name, evt := range map[string]any{
			"status update": status, "channel": channel, "WhatsApp bot": bot, "receipt in a group": receipt,
			"reaction": inGroup(toStall(&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{}})),
		} {
			if calls := reportWith(t, noPairs, true, evt); len(calls) != 0 {
				t.Errorf("%s: the portal got %+v, want nothing", name, calls)
			}
		}
	})
}

// The setting of one number must not turn on groups for another.
func TestGroupMessagesArePerToken(t *testing.T) {
	p := newPortal(t, nil)
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
		"on":  {PortalURL: p.URL, Secret: testSecret, GroupMessages: true},
		"off": {PortalURL: p.URL, Secret: testSecret},
	})
	for _, token := range []string{"off", "on"} {
		evt := inGroup(toStall(text(token)))
		d.HandleEvent(token, noPairs, evt)
	}
	drain(t, d)
	if len(p.calls) != 1 || !strings.Contains(p.calls[0].body, `"text":"on"`) {
		t.Errorf("the portal got %+v, want only the message of the number with groups on", p.calls)
	}
}

func TestSkippedMessages(t *testing.T) {
	inChat := func(chat types.JID, evt *events.Message) *events.Message {
		evt.Info.Chat = chat
		return evt
	}
	edited := toStall(text("new words"))
	edited.IsEdit = true
	noAddress := toStall(text("hi"))
	noAddress.Info.Sender = types.JID{}
	toSelfOnlyLID := inChat(stallLID, byHand(text("note")))
	toSelfOnlyLID.Info.Sender = stallLID

	toSelfByLID := inChat(visitorLID, byHand(text("note")))
	toSelfByLID.Info.Sender, toSelfByLID.Info.RecipientAlt = visitorLID, visitor

	cases := map[string]any{
		"note to oneself":        inChat(stallPhone, byHand(text("note"))),
		"note to oneself by LID": toSelfByLID,
		"note to self, LID only": toSelfOnlyLID,
		"group":                  inChat(types.NewJID("1-2", types.GroupServer), toStall(text("hi"))),
		"group, by hand":         inChat(types.NewJID("1-2", types.GroupServer), byHand(text("hi"))),
		"status update":          inChat(types.StatusBroadcastJID, toStall(text("hi"))),
		"channel":                inChat(types.NewJID("9", types.NewsletterServer), toStall(text("hi"))),
		"own broadcast list":     inChat(types.NewJID("123", types.BroadcastServer), byHand(text("hi"))),
		"WhatsApp bot":           inChat(types.NewJID("9", types.BotServer), byHand(text("hi"))),
		"edit":                   edited,
		"no number and no LID":   noAddress,
		"reaction":               toStall(&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("+1")}}),
		"delete":                 toStall(&waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{}}),
		"album header":           toStall(&waE2E.Message{AlbumMessage: &waE2E.AlbumMessage{}}),
		"message without parts":  toStall(nil),
		"other event":            &events.Connected{},
	}
	for name, evt := range cases {
		t.Run(name, func(t *testing.T) {
			if calls := report(t, evt); len(calls) != 0 {
				t.Errorf("the portal got %+v, want nothing", calls)
			}
		})
	}
}

func TestMessageText(t *testing.T) {
	image := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("my card")}}
	cases := []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{"plain", text("hi"), "hi"},
		{"reply or link", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hi")}}, "hi"},
		{"picture with caption", image, "my card"},
		{"picture in an album", &waE2E.Message{AssociatedChildMessage: &waE2E.FutureProofMessage{Message: image}}, "my card"},
		{"picture", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, ""},
		{"voice note", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, ""},
		{"sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}, ""},
		{"list choice", &waE2E.Message{ListResponseMessage: &waE2E.ListResponseMessage{Title: proto.String("Rings")}}, "Rings"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := messageText(tc.msg); !ok || got != tc.want {
				t.Errorf("got %q, %v; want %q, true", got, ok, tc.want)
			}
		})
	}
}
