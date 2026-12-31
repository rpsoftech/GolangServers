package whatsapp_core

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"go.mau.fi/whatsmeow"
)

// countingNoNetwork is a machine that is offline and counts the attempts.
type countingNoNetwork struct{ attempts atomic.Int32 }

func (n *countingNoNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	n.attempts.Add(1)
	return nil, errors.New("no network")
}

// A paired number that starts without network used to be given up after one
// attempt and stayed offline until somebody called start.
func TestPairedNumberKeepsTryingWithoutNetwork(t *testing.T) {
	const token = "paired-without-network"
	container := useTestStore(t)
	jid := pairedDevice(t, container)
	network := &countingNoNetwork{}
	useConnectClient(t, func(client *whatsmeow.Client) error {
		client.SetWebsocketHTTPClient(&http.Client{Transport: network})
		return client.Connect()
	})
	t.Cleanup(func() { ConnectionMap.Delete(token) })

	if !ConnectionMap.Reserve(token) {
		t.Fatal("Reserve failed")
	}
	ConnectReserved(jid, token, container)

	connection, ok := ConnectionMap.Get(token)
	if !ok || connection == nil {
		t.Fatal("the token was released although the number is still trying")
	}
	t.Cleanup(connection.getClient().Disconnect)
	waitFor(t, "a second attempt", func() bool { return network.attempts.Load() >= 2 })
	if ConnectionMap.Reserve(token) {
		t.Error("a start call can open a second client next to the one that is trying")
	}

	// A shutdown ends the attempts.
	connection.getClient().Disconnect()
}

// An error that a retry cannot fix still releases the token.
func TestPairedNumberIsReleasedOnAFinalError(t *testing.T) {
	const token = "paired-final-error"
	container := useTestStore(t)
	jid := pairedDevice(t, container)
	useConnectClient(t, func(*whatsmeow.Client) error { return errors.New("refused") })
	t.Cleanup(func() { ConnectionMap.Delete(token) })

	ConnectionMap.Reserve(token)
	ConnectReserved(jid, token, container)
	if !ConnectionMap.Reserve(token) {
		t.Error("the token is still taken")
	}
}
