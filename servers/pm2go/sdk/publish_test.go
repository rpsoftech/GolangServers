package sdk

import (
	"strings"
	"testing"
)

func TestPublishSendsLinesOnlyWhileConnected(t *testing.T) {
	reset(t)
	if Publish([]byte(`{"type":"x"}` + "\n")) {
		t.Fatal("Publish must refuse when the app does not run under pm2go")
	}
	f := newFakeDaemon(t)
	Init(WithSocket(f.path), fast)
	eventually(t, "the connection", Connected)
	if !Publish([]byte(`{"type":"custom_addon","n":1}` + "\n")) {
		t.Fatal("Publish refused a good line")
	}
	if m := f.next("custom_addon"); m["n"] != float64(1) {
		t.Fatalf("got %v", m)
	}
	if Publish(nil) || Publish([]byte(strings.Repeat("x", maxLine+1))) {
		t.Fatal("empty and oversized lines must be refused")
	}
	// a full queue refuses instead of blocking. Use a client with no session
	// loop, so nothing drains the queue while the test fills it.
	reset(t)
	c := &client{pub: make(chan []byte, 2)}
	c.connected.Store(true)
	global.mu.Lock()
	global.c = c
	global.mu.Unlock()
	t.Cleanup(func() { global.mu.Lock(); global.c = nil; global.mu.Unlock() })
	if !Publish([]byte("{}\n")) || !Publish([]byte("{}\n")) {
		t.Fatal("room in the queue, Publish refused")
	}
	if Publish([]byte("{}\n")) {
		t.Fatal("a full queue must refuse")
	}
}
