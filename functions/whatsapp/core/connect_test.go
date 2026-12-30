package whatsapp_core

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store/sqlstore"
)

// useTestStore installs an empty config and returns an empty device store.
func useTestStore(t *testing.T) *sqlstore.Container {
	t.Helper()
	oldEnv, oldConfig := whatsapp_config.Env, whatsapp_config.WhatsappNumberConfigMap
	whatsapp_config.Env = &whatsapp_interfaces.EnvInterface{}
	whatsapp_config.WhatsappNumberConfigMap = (&whatsapp_interfaces.IServerConfig{
		Tokens: map[string]string{},
		JID:    map[string]string{},
	}).SetConfigPath(filepath.Join(t.TempDir(), "server.config.json"))
	t.Cleanup(func() {
		whatsapp_config.Env, whatsapp_config.WhatsappNumberConfigMap = oldEnv, oldConfig
	})
	container, err := sqlstore.New(context.Background(), "sqlite", "file:"+filepath.Join(t.TempDir(), "devices.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { container.Close() })
	return container
}

func useConnectClient(t *testing.T, connect func(*whatsmeow.Client) error) {
	t.Helper()
	old := connectClient
	connectClient = connect
	t.Cleanup(func() { connectClient = old })
}

type noNetwork struct{}

func (noNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no network")
}

// connectWithoutNetwork is the real connect of whatsmeow on a machine that is
// offline.
func connectWithoutNetwork(client *whatsmeow.Client) error {
	offline := &http.Client{Transport: noNetwork{}}
	client.SetPreLoginHTTPClient(offline)
	client.SetWebsocketHTTPClient(offline)
	return client.Connect()
}

// The first connect of a new number used to wait forever when it failed, and
// its token stayed "already connected" until a restart.
func TestFailedFirstConnectReleasesTheToken(t *testing.T) {
	const token = "failed-first-connect"
	container := useTestStore(t)
	t.Cleanup(func() { ConnectionMap.Delete(token) })
	useConnectClient(t, connectWithoutNetwork)

	for attempt := 1; attempt <= 2; attempt++ {
		if !ConnectionMap.Reserve(token) {
			t.Fatalf("start %d: the token is still taken", attempt)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			ConnectReserved("", token, container)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("start %d: the connect did not return", attempt)
		}
	}
	if _, taken := ConnectionMap.Get(token); taken {
		t.Error("the token is still taken")
	}
}
