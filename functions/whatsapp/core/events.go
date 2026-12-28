package whatsapp_core

import (
	"context"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// EventTap, when set, gets every whatsmeow event of every connection before
// the connection handles it, and SendStarted, MessageSent and SendFinished for
// the messages this server sends. Set it once at startup, before anything connects. It runs on the
// goroutine that reads from WhatsApp or sends, so it must return quickly.
var EventTap func(connection *WhatsappConnection, evt any)

// phoneLookup finds the phone number behind a hidden user id (LID).
type phoneLookup interface {
	GetPNForLID(ctx context.Context, lid types.JID) (types.JID, error)
}

// PhoneNumber returns the phone number, digits with the country code, of the
// first address that has one. WhatsApp addresses many users by a hidden id
// (LID); those are looked up in the device store. It returns "" when no
// address leads to a number.
func (connection *WhatsappConnection) PhoneNumber(addresses ...types.JID) string {
	var lookup phoneLookup
	if client := connection.getClient(); client != nil && client.Store != nil {
		lookup = client.Store.LIDs
	}
	return phoneNumber(lookup, addresses)
}

func phoneNumber(lookup phoneLookup, addresses []types.JID) string {
	for _, address := range addresses {
		switch address.Server {
		case types.DefaultUserServer, types.HostedServer, types.LegacyUserServer:
			return address.User
		}
	}
	if lookup == nil {
		return ""
	}
	for _, address := range addresses {
		if address.Server != types.HiddenUserServer && address.Server != types.HostedLIDServer {
			continue
		}
		found, err := lookup.GetPNForLID(context.Background(), types.NewJID(address.User, types.HiddenUserServer))
		if err == nil && found.User != "" {
			return found.User
		}
	}
	return ""
}

type (
	// SendStarted is given to EventTap before a message goes out. Receipts can
	// come before the send returns, and also for a send that ends in an error.
	// A SendFinished with the same id always follows.
	SendStarted struct {
		ID types.MessageID
	}
	// MessageSent is given to EventTap when WhatsApp has taken a message that
	// this server sent. whatsmeow has no event for that.
	MessageSent struct {
		ID        types.MessageID
		Timestamp time.Time
	}
	// SendFinished is given to EventTap when a send call is over, with the ids
	// of all messages it started. Only now can the caller learn these ids.
	SendFinished struct {
		IDs []types.MessageID
	}
)

// reportingClient tells EventTap about each message of one send call. Call
// finish when the call is over.
type reportingClient struct {
	mediaClient
	connection *WhatsappConnection
	newID      func() types.MessageID
	started    []types.MessageID
}

func (c *reportingClient) SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	if EventTap == nil {
		return c.mediaClient.SendMessage(ctx, to, message, extra...)
	}
	var options whatsmeow.SendRequestExtra
	if len(extra) > 0 {
		options = extra[0]
	}
	if options.ID == "" {
		options.ID = c.newID()
	}
	c.started = append(c.started, options.ID)
	EventTap(c.connection, &SendStarted{ID: options.ID})
	sent, err := c.mediaClient.SendMessage(ctx, to, message, options)
	if err == nil {
		EventTap(c.connection, &MessageSent{ID: sent.ID, Timestamp: sent.Timestamp})
	}
	return sent, err
}

func (c *reportingClient) finish() {
	if len(c.started) > 0 && EventTap != nil {
		EventTap(c.connection, &SendFinished{IDs: c.started})
	}
}

// sender returns the client for one send call.
func (connection *WhatsappConnection) sender() *reportingClient {
	client := connection.getClient()
	return &reportingClient{mediaClient: client, connection: connection, newID: client.GenerateMessageID}
}
