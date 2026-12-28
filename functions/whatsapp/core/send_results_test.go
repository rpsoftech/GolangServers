package whatsapp_core

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestSendResultsJSON(t *testing.T) {
	got, err := json.Marshal(SendResults{"111": "3EB0AA", "222": ""})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"111":"3EB0AA","222":false}`; string(got) != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
	if got, _ := json.Marshal(SendResults(nil)); string(got) != "null" {
		t.Errorf("nil results JSON = %s, want null", got)
	}
}

func TestSendResultsSent(t *testing.T) {
	got := SendResults{"111": "3EB0AA", "222": ""}.Sent()
	if len(got) != 2 || !got["111"] || got["222"] {
		t.Errorf("Sent() = %v, want 111 true and 222 false", got)
	}
	if SendResults(nil).Sent() != nil {
		t.Error("Sent() of nil results is not nil")
	}
}

func TestSendTextReturnsMessageIDs(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	client := &fakeClient{notOnWhatsApp: map[string]bool{"222": true}}

	got := sendTextWith(context.Background(), client, []string{"111", "222", "333"}, "hi")

	want := SendResults{"111": "ID-1", "222": "", "333": "ID-2"}
	if len(got) != len(want) {
		t.Fatalf("results = %v, want %v", got, want)
	}
	for number, id := range want {
		if got[number] != id {
			t.Errorf("results[%s] = %q, want %q", number, got[number], id)
		}
	}
	if text := client.sent[0].msg.GetConversation(); text != "hi" {
		t.Errorf("text = %q, want hi", text)
	}
}

func TestSendTextErrorHasNoMessageID(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	client := &fakeClient{sendErr: errors.New("send boom")}

	got := sendTextWith(context.Background(), client, []string{"111"}, "hi")

	if id, ok := got["111"]; !ok || id != "" {
		t.Errorf("results[111] = %q (present %v), want an empty id", id, ok)
	}
}
