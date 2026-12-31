package whatsapp_core

import (
	"context"
	"errors"
	"testing"
	"time"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// pairedDevice stores a device that has scanned a QR code and returns its JID.
func pairedDevice(t *testing.T, container *sqlstore.Container) string {
	t.Helper()
	device := container.NewDevice()
	jid := types.NewADJID("919876543210", 0, 7)
	device.ID = &jid
	device.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{},
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	if err := device.Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	return jid.String()
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// After a logout, a QR code that nobody scans used to leave the token
// "already connected" until a restart.
func TestLogoutThenExpiredQRCodeReleasesTheToken(t *testing.T) {
	const token = "logout-then-expired"
	container := useTestStore(t)
	jid := pairedDevice(t, container)
	whatsapp_config.WhatsappNumberConfigMap.SetJID(token, jid)
	t.Cleanup(func() { ConnectionMap.Delete(token) })

	clients := make(chan *whatsmeow.Client, 1)
	useConnectClient(t, func(client *whatsmeow.Client) error {
		clients <- client
		return nil
	})

	connection := newConnection(jid, token, container)
	connection.setStatus(1)
	ConnectionMap.Set(token, connection)
	connection.eventHandler(&events.LoggedOut{})

	// A new QR code is on show. The token stays taken, or a start call would
	// open a second client.
	client := <-clients
	client.DangerousInternals().DispatchEvent(&events.QR{Codes: []string{"new code"}})
	waitFor(t, "the new QR code", func() bool { return connection.QRCode() == "new code" })
	if ConnectionMap.Reserve(token) {
		t.Fatal("a start call can open a second client while the QR code is on show")
	}
	if connection.Status() != -1 {
		t.Errorf("status = %d, want -1", connection.Status())
	}
	if got := whatsapp_config.WhatsappNumberConfigMap.GetJID(token); got != "" {
		t.Errorf("stored JID = %q, want none", got)
	}

	// Nobody scans it: WhatsApp closes the connection.
	client.DangerousInternals().DispatchEvent(&events.Disconnected{})
	waitFor(t, "the release of the token", func() bool { return ConnectionMap.Reserve(token) })

	// A new start works without a restart, and a scan keeps the token.
	done := make(chan struct{})
	go func() {
		defer close(done)
		ConnectReserved("", token, container)
	}()
	client = <-clients
	scanned := types.NewADJID("919876543210", 0, 8)
	client.Store.ID = &scanned
	client.DangerousInternals().DispatchEvent(&events.PairSuccess{ID: scanned})
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the start did not return after the scan")
	}
	if current, ok := ConnectionMap.Get(token); !ok || current == nil || current == connection {
		t.Errorf("connection after the scan = %p, %v; want the new one", current, ok)
	}
}

// The token must not be free at any moment while the old connection is
// replaced.
func TestTokenStaysTakenDuringALogout(t *testing.T) {
	const token = "taken-during-logout"
	container := useTestStore(t)
	jid := pairedDevice(t, container)
	t.Cleanup(func() { ConnectionMap.Delete(token) })
	connecting, testOver := make(chan bool, 1), make(chan struct{})
	useConnectClient(t, func(*whatsmeow.Client) error {
		connecting <- true
		<-testOver
		return errors.New("test over")
	})
	// The failed connect releases the token, which shows that the goroutine of
	// the logout is done.
	t.Cleanup(func() {
		close(testOver)
		waitFor(t, "the end of the blocked connect", func() bool {
			_, taken := ConnectionMap.Get(token)
			return !taken
		})
	})
	connection := newConnection(jid, token, container)
	ConnectionMap.Set(token, connection)

	stop, won := make(chan struct{}), make(chan bool, 1)
	go func() {
		for {
			select {
			case <-stop:
				won <- false
				return
			default:
				if ConnectionMap.Reserve(token) {
					won <- true
					return
				}
			}
		}
	}()
	connection.eventHandler(&events.LoggedOut{})
	<-connecting
	close(stop)
	if <-won {
		t.Error("a start call got the token during the logout")
	}
}
