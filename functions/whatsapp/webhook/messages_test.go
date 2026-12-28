package whatsapp_webhook

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

var (
	visitor    = types.NewJID("919876543210", types.DefaultUserServer)
	visitorLID = types.NewJID("555", types.HiddenUserServer)
	stallPhone = types.NewJID("911234567890", types.DefaultUserServer)
	sentAt     = time.Unix(1798349400, 0)
)

// testPhone knows phone addresses only, like a store without LID mappings.
func testPhone(addresses ...types.JID) string {
	for _, address := range addresses {
		if address.Server == types.DefaultUserServer {
			return address.User
		}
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
	p := newPortal(t, nil)
	d := newTestDispatcher(t, p)
	d.HandleEvent(testToken, testPhone, evt)
	drain(t, d)
	return p.calls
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
	want := `{"message_id":"3EB0AA","from":"919876543210","name":"Mehta Jewellers","text":"Hi (EXH4)","timestamp":1798349400}`
	wantCall(t, report(t, toStall(text("Hi (EXH4)"))), "incoming", want)

	t.Run("chat addressed by LID", func(t *testing.T) {
		evt := toStall(text("Hi (EXH4)"))
		evt.Info.Chat, evt.Info.Sender, evt.Info.SenderAlt = visitorLID, visitorLID, visitor
		wantCall(t, report(t, evt), "incoming", want)
	})
	t.Run("from a broadcast list", func(t *testing.T) {
		evt := toStall(text("Hi (EXH4)"))
		evt.Info.Chat, evt.Info.IsGroup = types.NewJID("123", types.BroadcastServer), true
		wantCall(t, report(t, evt), "incoming", want)
	})
}

func TestOutgoingMessageByHand(t *testing.T) {
	want := `{"message_id":"3EB0BB","to":"919876543210","text":"Yes, 999 silver","timestamp":1798349400}`
	wantCall(t, report(t, byHand(text("Yes, 999 silver"))), "outgoing", want)

	t.Run("chat addressed by LID", func(t *testing.T) {
		evt := byHand(text("Yes, 999 silver"))
		evt.Info.Chat, evt.Info.RecipientAlt = visitorLID, visitor
		wantCall(t, report(t, evt), "outgoing", want)
	})
}

func TestSkippedMessages(t *testing.T) {
	inChat := func(chat types.JID, evt *events.Message) *events.Message {
		evt.Info.Chat = chat
		return evt
	}
	edited := toStall(text("new words"))
	edited.IsEdit = true
	noNumber := toStall(text("hi"))
	noNumber.Info.Chat, noNumber.Info.Sender = visitorLID, visitorLID

	toSelfByLID := inChat(visitorLID, byHand(text("note")))
	toSelfByLID.Info.Sender, toSelfByLID.Info.RecipientAlt = visitorLID, visitor

	cases := map[string]any{
		"note to oneself":        inChat(stallPhone, byHand(text("note"))),
		"note to oneself by LID": toSelfByLID,
		"group":                  inChat(types.NewJID("1-2", types.GroupServer), toStall(text("hi"))),
		"group, by hand":         inChat(types.NewJID("1-2", types.GroupServer), byHand(text("hi"))),
		"status update":          inChat(types.StatusBroadcastJID, toStall(text("hi"))),
		"channel":                inChat(types.NewJID("9", types.NewsletterServer), toStall(text("hi"))),
		"own broadcast list":     inChat(types.NewJID("123", types.BroadcastServer), byHand(text("hi"))),
		"WhatsApp bot":           inChat(types.NewJID("9", types.BotServer), byHand(text("hi"))),
		"edit":                   edited,
		"unknown phone number":   noNumber,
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
