package whatsapp_core

import (
	"context"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// EventTap, when set, gets every whatsmeow event of every connection before
// the connection handles it, and a MessageSent for every message this server
// sends. Set it once at startup, before anything connects. It runs on the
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

// MessageSent is given to EventTap when WhatsApp has taken a message that
// this server sent. whatsmeow has no event for that.
type MessageSent struct {
	ID        types.MessageID
	Timestamp time.Time
}

// reportingClient tells EventTap about each message it sends.
type reportingClient struct {
	mediaClient
	connection *WhatsappConnection
}

func (c reportingClient) SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	sent, err := c.mediaClient.SendMessage(ctx, to, message, extra...)
	if err == nil && EventTap != nil {
		EventTap(c.connection, &MessageSent{ID: sent.ID, Timestamp: sent.Timestamp})
	}
	return sent, err
}

// sender returns the client to send messages with.
func (connection *WhatsappConnection) sender() mediaClient {
	return reportingClient{mediaClient: connection.getClient(), connection: connection}
}
