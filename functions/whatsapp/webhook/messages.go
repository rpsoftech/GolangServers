package whatsapp_webhook

import (
	"log"

	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	callIncoming = "incoming"
	callOutgoing = "outgoing"
)

type (
	incomingMessage struct {
		MessageID string `json:"message_id"`
		From      string `json:"from"`
		Name      string `json:"name"`
		Text      string `json:"text"`
		Timestamp int64  `json:"timestamp"`
	}
	outgoingMessage struct {
		MessageID string `json:"message_id"`
		To        string `json:"to"`
		Text      string `json:"text"`
		Timestamp int64  `json:"timestamp"`
	}
	// phoneOf returns the phone number behind the first address that has
	// one, or "".
	phoneOf func(addresses ...types.JID) string
)

// HandleEvent reports an event of token's number, when token has a
// webhook and the event is one the portal wants. It does not wait for the
// portal.
func (d *Dispatcher) HandleEvent(token string, phone phoneOf, evt any) {
	if !d.Enabled(token) {
		return
	}
	switch evt := evt.(type) {
	case *events.Message:
		d.handleMessage(token, phone, evt)
	case *events.Receipt:
		d.handleReceipt(token, evt)
	case *whatsapp_core.SendStarted:
		d.handleSendStarted(token, evt)
	case *whatsapp_core.MessageSent:
		d.handleSent(token, evt)
	case *whatsapp_core.SendFinished:
		d.handleSendFinished(token, evt)
	}
}

// handleMessage reports a message to the number, or one sent by hand from the
// phone or another linked device. WhatsApp does not play back the messages
// this server sends itself.
func (d *Dispatcher) handleMessage(token string, phone phoneOf, evt *events.Message) {
	info := &evt.Info
	if !isDirect(&info.MessageSource) || evt.IsEdit || info.Edit != types.EditAttributeEmpty {
		return
	}
	text, ok := messageText(evt.Message)
	if !ok {
		return
	}
	if info.IsFromMe {
		to := phone(info.Chat, info.RecipientAlt)
		if to == "" {
			log.Printf("[webhook] %s %s dropped: no phone number for %s", callOutgoing, info.ID, info.Chat)
			return
		}
		// A note to oneself is not an answer to a visitor.
		if info.Chat.User == info.Sender.User || phone(info.Sender, info.SenderAlt) == to {
			return
		}
		d.enqueue(token, callOutgoing, to, info.ID, outgoingMessage{
			MessageID: info.ID, To: to, Text: text, Timestamp: info.Timestamp.Unix(),
		})
		return
	}
	from := phone(info.Sender, info.SenderAlt)
	if from == "" {
		log.Printf("[webhook] %s %s dropped: no phone number for %s", callIncoming, info.ID, info.Sender)
		return
	}
	d.enqueue(token, callIncoming, from, info.ID, incomingMessage{
		MessageID: info.ID, From: from, Name: info.PushName, Text: text, Timestamp: info.Timestamp.Unix(),
	})
}

// isDirect reports whether a message or receipt belongs to a chat with one
// person: not a group, a status update, a channel or a WhatsApp bot. A
// message someone sent to their broadcast list shows up as a direct message,
// so it counts; one this number sent to its own list has no single receiver.
func isDirect(source *types.MessageSource) bool {
	if source.Chat.IsBot() || source.Sender.IsBot() {
		return false
	}
	switch source.Chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.HostedServer, types.HostedLIDServer, types.LegacyUserServer:
		return true
	case types.BroadcastServer:
		return source.Chat.IsBroadcastList() && !source.IsFromMe
	}
	return false
}

// messageText returns what a person wrote: the text, the caption of a picture
// or file, or the label of the button they pressed. It is empty for a message
// without words, such as a voice note. ok is false for things that are not a
// message in the chat, such as reactions, deletes and key exchanges.
func messageText(msg *waE2E.Message) (text string, ok bool) {
	// One picture of an album comes wrapped.
	if child := msg.GetAssociatedChildMessage().GetMessage(); child != nil {
		msg = child
	}
	switch {
	case msg == nil:
		return "", false
	case msg.Conversation != nil:
		return msg.GetConversation(), true
	case msg.ExtendedTextMessage != nil:
		return msg.GetExtendedTextMessage().GetText(), true
	case msg.ImageMessage != nil:
		return msg.GetImageMessage().GetCaption(), true
	case msg.VideoMessage != nil:
		return msg.GetVideoMessage().GetCaption(), true
	case msg.DocumentMessage != nil:
		return msg.GetDocumentMessage().GetCaption(), true
	case msg.ButtonsResponseMessage != nil:
		return msg.GetButtonsResponseMessage().GetSelectedDisplayText(), true
	case msg.TemplateButtonReplyMessage != nil:
		return msg.GetTemplateButtonReplyMessage().GetSelectedDisplayText(), true
	case msg.ListResponseMessage != nil:
		return msg.GetListResponseMessage().GetTitle(), true
	case msg.InteractiveResponseMessage != nil:
		return msg.GetInteractiveResponseMessage().GetBody().GetText(), true
	case msg.AudioMessage != nil, msg.PtvMessage != nil, msg.StickerMessage != nil,
		msg.LocationMessage != nil, msg.LiveLocationMessage != nil,
		msg.ContactMessage != nil, msg.ContactsArrayMessage != nil,
		msg.ProductMessage != nil, msg.OrderMessage != nil:
		return "", true
	}
	return "", false
}
