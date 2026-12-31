package whatsapp_core

import (
	"go.mau.fi/whatsmeow"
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
