package whatsapp_core

import (
	"bytes"
	"compress/zlib"
	"context"
	"os"
	"path/filepath"
	"testing"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func useHistoryConfig(t *testing.T, config string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.config.json")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	whatsapp_config.WhatsappNumberConfigMap = whatsapp_interfaces.ReadConfigFileAndReturniserverConfig(path)
}

// historyPart is a part that came inside the message and links number to a LID.
func historyPart(t *testing.T, kind waE2E.HistorySyncType, number string, fromMe bool) *events.Message {
	t.Helper()
	raw, err := proto.Marshal(&waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_HistorySyncType(kind).Enum(),
		PhoneNumberToLidMappings: []*waHistorySync.PhoneNumberToLIDMapping{{
			PnJID:  proto.String(number + "@s.whatsapp.net"),
			LidJID: proto.String("1" + number + "@lid"),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var packed bytes.Buffer
	writer := zlib.NewWriter(&packed)
	writer.Write(raw)
	writer.Close()
	evt := &events.Message{Message: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		HistorySyncNotification: &waE2E.HistorySyncNotification{
			SyncType:                          kind.Enum(),
			InitialHistBootstrapInlinePayload: packed.Bytes(),
		},
	}}}
	evt.Info.IsFromMe = fromMe
	return evt
}

func TestHistorySyncIsOnByDefault(t *testing.T) {
	container := useTestStore(t)
	useHistoryConfig(t, `{"tokens":{"plain":"","off":"","on":""},"historySync":{"off":false,"on":true}}`)
	for token, skips := range map[string]bool{"plain": false, "on": false, "off": true} {
		if got := newConnection("", token, container).getClient().ManualHistorySyncDownload; got != skips {
			t.Errorf("%s: skips history = %v, want %v", token, got, skips)
		}
	}
}

// Only the old messages are skipped. The phone number to LID list in the other
// parts is needed to send.
func TestHistorySyncOffSkipsOnlyOldMessages(t *testing.T) {
	container := useTestStore(t)
	useHistoryConfig(t, `{"tokens":{"off":""},"historySync":{"off":false}}`)
	client := newConnection(pairedDevice(t, container), "off", container).getClient()

	knows := func(number string) bool {
		lid, err := client.Store.LIDs.GetLIDForPN(context.Background(), types.NewJID(number, types.DefaultUserServer))
		if err != nil {
			t.Fatal(err)
		}
		return !lid.IsEmpty()
	}
	send := client.DangerousInternals().DispatchEvent
	send(historyPart(t, waE2E.HistorySyncType_RECENT, "911111111111", true))
	send(historyPart(t, waE2E.HistorySyncType_FULL, "912222222222", true))
	send(historyPart(t, waE2E.HistorySyncType_INITIAL_BOOTSTRAP, "913333333333", false))
	send(historyPart(t, waE2E.HistorySyncType_INITIAL_BOOTSTRAP, "914444444444", true))
	send(historyPart(t, waE2E.HistorySyncType_NON_BLOCKING_DATA, "915555555555", true))
	waitFor(t, "the parts that are needed", func() bool { return knows("914444444444") && knows("915555555555") })
	for number, why := range map[string]string{
		"911111111111": "a part with recent messages",
		"912222222222": "a part with all messages",
		"913333333333": "a part that did not come from the own phone",
	} {
		if knows(number) {
			t.Errorf("%s was read", why)
		}
	}
}

// The client made after a logout is the one that gets the next history.
func TestHistorySyncStaysOffAfterALogout(t *testing.T) {
	const token = "off"
	container := useTestStore(t)
	useHistoryConfig(t, `{"tokens":{"off":""},"historySync":{"off":false}}`)
	t.Cleanup(func() { ConnectionMap.Delete(token) })
	clients := make(chan *whatsmeow.Client, 1)
	useConnectClient(t, func(client *whatsmeow.Client) error {
		clients <- client
		return nil
	})
	connection := newConnection(pairedDevice(t, container), token, container)
	ConnectionMap.Set(token, connection)
	connection.eventHandler(&events.LoggedOut{})
	client := <-clients
	if !client.ManualHistorySyncDownload {
		t.Error("the new client gets the history")
	}
	client.DangerousInternals().DispatchEvent(&events.Disconnected{})
	waitFor(t, "the release of the token", func() bool { return ConnectionMap.Reserve(token) })
}
