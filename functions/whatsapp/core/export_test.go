package whatsapp_core

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

// Statuses for the tests outside the package.
const (
	StatusWaiting      = statusWaiting
	StatusReconnecting = statusReconnecting
	StatusLoggedOut    = statusLoggedOut
	StatusStopped      = statusStopped
)

// UseTempLog is useTempLog for the tests outside the package.
var UseTempLog = useTempLog

// NewTestConnection returns a connection in the given status that has no socket.
func NewTestConnection(token string, status int, wasConnected bool) *WhatsappConnection {
	jid := types.NewJID("919876543210", types.DefaultUserServer)
	return &WhatsappConnection{
		Token:            token,
		client:           whatsmeow.NewClient(&store.Device{ID: &jid}, nil),
		connectionStatus: status,
		wasConnected:     wasConnected,
	}
}

// slowClient takes a while for each message and answers the id it was given, as
// whatsmeow does. The other person's phone gets the message at once.
type slowClient struct {
	*fakeClient
	takes   time.Duration
	started int
	receive func(id types.MessageID)
}

func (c *slowClient) GenerateMessageID() types.MessageID {
	c.started++
	return fmt.Sprintf("MSG-%d", c.started)
}

func (c *slowClient) SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	id := extra[0].ID
	c.receive(id)
	time.Sleep(c.takes)
	_, err := c.fakeClient.SendMessage(ctx, to, message)
	return whatsmeow.SendResponse{ID: id, Timestamp: time.Now()}, err
}

// UseSlowClient makes every send go to a fake that takes a while per message.
// receive runs while a message is on its way.
func UseSlowClient(t *testing.T, takes time.Duration, receive func(id types.MessageID)) {
	old := clientFor
	client := &slowClient{fakeClient: &fakeClient{}, takes: takes, receive: receive}
	clientFor = func(*WhatsappConnection) sendingClient { return client }
	t.Cleanup(func() { clientFor = old })
}
