package whatsapp_core

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	"github.com/rpsoftech/golang-servers/interfaces"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestConnectionStatusPerEvent(t *testing.T) {
	cases := []struct {
		name       string
		before     int
		event      any
		wantStatus int
		wantHTTP   int
		wantName   string
		wantText   string
	}{
		{"lost", statusConnected, &events.Disconnected{}, statusReconnecting, http.StatusServiceUnavailable, "ERROR_CONNECTION_RECONNECTING", "reconnecting"},
		{"lost twice", statusReconnecting, &events.Disconnected{}, statusReconnecting, http.StatusServiceUnavailable, "ERROR_CONNECTION_RECONNECTING", "reconnecting"},
		{"replaced", statusConnected, &events.StreamReplaced{}, statusStopped, http.StatusConflict, "ERROR_CONNECTION_STOPPED", "stream replaced"},
		{"banned", statusConnected, &events.TemporaryBan{Code: events.TempBanBlockedByUsers, Expire: time.Hour}, statusStopped, http.StatusConflict, "ERROR_CONNECTION_STOPPED", "too many people blocked you"},
		{"outdated", statusReconnecting, &events.ClientOutdated{}, statusStopped, http.StatusConflict, "ERROR_CONNECTION_STOPPED", "client outdated"},
		{"refused", statusReconnecting, &events.ConnectFailure{Reason: 418}, statusStopped, http.StatusConflict, "ERROR_CONNECTION_STOPPED", "418"},
		{"lost after a ban", statusStopped, &events.Disconnected{}, statusStopped, http.StatusConflict, "ERROR_CONNECTION_STOPPED", ""},
		{"lost while a QR code is shown", statusWaiting, &events.Disconnected{}, statusWaiting, http.StatusNotFound, "ERROR_CONNECTION_NOT_INITIALIZED", ""},
		{"lost after a logout", statusLoggedOut, &events.Disconnected{}, statusLoggedOut, http.StatusNotFound, "ERROR_CONNECTION_LOGGED_OUT", ""},
		{"refused after a logout", statusLoggedOut, &events.ConnectFailure{Reason: 418}, statusLoggedOut, http.StatusNotFound, "ERROR_CONNECTION_LOGGED_OUT", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			connection := &WhatsappConnection{Token: "status-token", connectionStatus: tc.before}
			connection.eventHandler(tc.event)
			if got := connection.Status(); got != tc.wantStatus {
				t.Errorf("status = %d, want %d", got, tc.wantStatus)
			}
			var answer *interfaces.RequestError
			if !errors.As(connection.ReturnStatusError(), &answer) {
				t.Fatal("a send is still accepted")
			}
			if answer.StatusCode != tc.wantHTTP || answer.Name != tc.wantName || !strings.Contains(answer.Message, tc.wantText) {
				t.Errorf("answer = %d %s %q, want %d %s with %q", answer.StatusCode, answer.Name, answer.Message, tc.wantHTTP, tc.wantName, tc.wantText)
			}
		})
	}
}

// Version 1 callers must see an offline number as they always have: connected,
// with false for each number of a send.
func TestOfflineNumberForVersion1(t *testing.T) {
	useTempLog(t, time.Now())
	jid := types.NewJID("919876543210", types.DefaultUserServer)
	for _, event := range []any{&events.Disconnected{}, &events.StreamReplaced{}, &events.ClientOutdated{}} {
		connection := &WhatsappConnection{
			client:           whatsmeow.NewClient(&store.Device{ID: &jid}, nil),
			connectionStatus: statusConnected,
			wasConnected:     true,
		}
		connection.eventHandler(event)
		if connection.StatusV1() != statusConnected || connection.ReturnStatusErrorV1() != nil {
			t.Errorf("%T: status = %d, error = %v; want 1 without an error", event, connection.StatusV1(), connection.ReturnStatusErrorV1())
		}
		if connection.ReturnStatusError() == nil {
			t.Errorf("%T: version 2 gets no error", event)
		}
		sent := connection.SendTextMessage(context.Background(), []string{"911111111111"}, "hi").Sent()
		if ok, listed := sent["911111111111"]; !listed || ok {
			t.Errorf("%T: send = %v, want false for the number", event, sent)
		}

		// A number that was never online still answers "not initialized".
		connection.wasConnected = false
		var answer *interfaces.RequestError
		if !errors.As(connection.ReturnStatusErrorV1(), &answer) || answer.Name != "ERROR_CONNECTION_NOT_INITIALIZED" {
			t.Errorf("%T: error of a number that was never online = %v", event, answer)
		}
	}
	for _, status := range []int{statusWaiting, statusConnected, statusLoggedOut} {
		connection := &WhatsappConnection{connectionStatus: status, wasConnected: true}
		if got := connection.StatusV1(); got != status {
			t.Errorf("StatusV1 = %d, want %d", got, status)
		}
	}
}

// A paired number needs no scan, also when it never got online.
func TestPairedNumberThatLosesItsFirstConnection(t *testing.T) {
	jid := types.NewJID("919876543210", types.DefaultUserServer)
	connection := &WhatsappConnection{client: whatsmeow.NewClient(&store.Device{ID: &jid}, nil)}
	connection.eventHandler(&events.Disconnected{})
	if got := connection.Status(); got != statusReconnecting {
		t.Errorf("status = %d, want %d", got, statusReconnecting)
	}
}

func TestConnectedAgainAfterALostConnection(t *testing.T) {
	oldConfig := whatsapp_config.WhatsappNumberConfigMap
	config := (&whatsapp_interfaces.IServerConfig{Tokens: map[string]string{}, JID: map[string]string{}}).
		SetConfigPath(filepath.Join(t.TempDir(), "server.config.json"))
	whatsapp_config.WhatsappNumberConfigMap = config
	t.Cleanup(func() { whatsapp_config.WhatsappNumberConfigMap = oldConfig })

	const token = "status-token"
	jid := types.NewJID("919876543210", types.DefaultUserServer)
	connection := &WhatsappConnection{
		Token:            token,
		client:           whatsmeow.NewClient(&store.Device{ID: &jid, Container: &store.NoopStore{}}, nil),
		connectionStatus: statusReconnecting,
		qrCodeString:     "used code",
	}
	connection.eventHandler(&events.Connected{})
	if connection.Status() != statusConnected || connection.ReturnStatusError() != nil {
		t.Errorf("status = %d, error = %v; want connected", connection.Status(), connection.ReturnStatusError())
	}
	connection.eventHandler(&events.Disconnected{})
	if connection.StatusV1() != statusConnected {
		t.Error("a number that was online is not connected for version 1")
	}
	if connection.QRCode() != "" {
		t.Error("the used QR code is still shown")
	}

	// The handler saves the config in the background. Wait for the file, so
	// the save does not run into the next test.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(config.GetConfigPath()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the config was not saved")
		}
		time.Sleep(5 * time.Millisecond)
	}
	config.TokensSnapshot() // waits for the save, which holds the lock
}

// WhatsApp ended the connection and nothing connects it again, so a start call
// must be able to. A connection that reconnects by itself stays taken.
func TestReserveTakesOverAStoppedConnection(t *testing.T) {
	for status, want := range map[int]bool{
		statusWaiting: false, statusConnected: false, statusReconnecting: false, statusLoggedOut: false, statusStopped: true,
	} {
		cm := newTestMap()
		old := &WhatsappConnection{Token: "token", connectionStatus: status}
		cm.Set("token", old)
		if got := cm.Reserve("token"); got != want {
			t.Errorf("status %d: Reserve = %v, want %v", status, got, want)
		}
		if want && cm.release("token", old) {
			t.Error("the old connection still holds the token")
		}
	}
}
