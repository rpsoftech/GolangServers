package whatsapp_core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
)

func TestSendResultsJSON(t *testing.T) {
	got, err := json.Marshal(SendResults{"111": {ID: "3EB0AA"}, "222": {}, "333": {ID: "3EB0BB", Unconfirmed: true}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"111":"3EB0AA","222":false,"333":{"id":"3EB0BB","status":"unconfirmed"}}`; string(got) != want {
		t.Errorf("JSON = %s, want %s", got, want)
	}
	if got, _ := json.Marshal(SendResults(nil)); string(got) != "null" {
		t.Errorf("nil results JSON = %s, want null", got)
	}
}

func TestSendResultsSent(t *testing.T) {
	got := SendResults{"111": {ID: "3EB0AA"}, "222": {}, "333": {ID: "3EB0BB", Unconfirmed: true}}.Sent()
	if len(got) != 3 || !got["111"] || got["222"] || got["333"] {
		t.Errorf("Sent() = %v, want only 111 true", got)
	}
	if SendResults(nil).Sent() != nil {
		t.Error("Sent() of nil results is not nil")
	}
}

func TestSendTextReturnsMessageIDs(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	client := &fakeClient{notOnWhatsApp: map[string]bool{"222": true}}

	got := sendTextWith(context.Background(), client, []string{"111", "222", "333"}, "hi")

	want := SendResults{"111": {ID: "ID-1"}, "222": {}, "333": {ID: "ID-2"}}
	if len(got) != len(want) {
		t.Fatalf("results = %v, want %v", got, want)
	}
	for number, result := range want {
		if got[number] != result {
			t.Errorf("results[%s] = %v, want %v", number, got[number], result)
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

	if result, ok := got["111"]; !ok || result != (SendResult{}) {
		t.Errorf("results[111] = %v (present %v), want an empty result", result, ok)
	}
}

// After a cut wait nobody knows whether the message went out. Saying "not
// sent" would make the caller send it again.
func TestSendWithoutConfirmationKeepsTheID(t *testing.T) {
	useTempLog(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local))
	unconfirmed := SendResult{ID: "ID-FAILED", Unconfirmed: true}
	written := whatsmeow.MessageDebugTimings{Send: time.Millisecond}
	answered := whatsmeow.MessageDebugTimings{Resp: time.Millisecond} // Send can be 0 on Windows
	disconnected := &whatsmeow.DisconnectedError{Action: "message send"}
	cases := []struct {
		err     error
		timings whatsmeow.MessageDebugTimings
		want    SendResult
	}{
		{context.DeadlineExceeded, written, unconfirmed},
		{context.DeadlineExceeded, whatsmeow.MessageDebugTimings{}, unconfirmed},
		{whatsmeow.ErrMessageTimedOut, written, unconfirmed},
		{disconnected, written, unconfirmed},
		{disconnected, answered, unconfirmed},
		{whatsmeow.ErrNotConnected, written, SendResult{}},
		{fmt.Errorf("%w 479", whatsmeow.ErrServerReturnedError), written, SendResult{}},
		// Before the message is written, the same kinds of error mean that it
		// did not go out.
		{fmt.Errorf("failed to get device list: %w", whatsmeow.ErrIQDisconnected), whatsmeow.MessageDebugTimings{}, SendResult{}},
		{fmt.Errorf("failed to get device list: %w", context.DeadlineExceeded), whatsmeow.MessageDebugTimings{}, SendResult{}},
	}
	for _, tc := range cases {
		client := &fakeClient{sendErr: tc.err, sendTimings: tc.timings}
		text := sendTextWith(context.Background(), client, []string{"111"}, "hi")
		media := sendMediaFileWith(context.Background(), client, []string{"111"}, []byte("x"), "a.txt", "")
		if text["111"] != tc.want || media["111"] != tc.want {
			t.Errorf("%v: text %v, media %v, want %v", tc.err, text["111"], media["111"], tc.want)
		}
	}
}
