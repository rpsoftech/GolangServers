package soham_whatsapp_client_websocket

import (
	"testing"

	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
)

// A start call can replace the connection of a number. The websocket must not
// keep using the old one.
func TestWebsocketFollowsAReplacedConnection(t *testing.T) {
	const token = "replaced-connection"
	t.Cleanup(func() { whatsapp_core.ConnectionMap.Delete(token) })
	w := &WebsocketConnectionObject{UUID: token, WhatsappConnectionMap: whatsapp_core.ConnectionMap}

	if _, err := w.getWhatsappConnection(); err == nil {
		t.Error("a connection was found before there was one")
	}
	first := &whatsapp_core.WhatsappConnection{Token: token}
	whatsapp_core.ConnectionMap.Set(token, first)
	if got, err := w.getWhatsappConnection(); err != nil || got != first {
		t.Errorf("got %p, %v; want the first connection", got, err)
	}
	second := &whatsapp_core.WhatsappConnection{Token: token}
	whatsapp_core.ConnectionMap.Set(token, second)
	if got, err := w.getWhatsappConnection(); err != nil || got != second {
		t.Errorf("got %p, %v; want the second connection", got, err)
	}
	// Between two connections the last one still answers its status.
	whatsapp_core.ConnectionMap.Delete(token)
	if got, err := w.getWhatsappConnection(); err != nil || got != second {
		t.Errorf("got %p, %v; want the last connection", got, err)
	}
}
