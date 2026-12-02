package agent

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestDialRefusalAndBackoffClass(t *testing.T) {
	resp := &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("agent key revoked\n"))}
	err := dialRefusal(errors.New("websocket: bad handshake"), resp)
	if !refusedByHub(err) || !strings.Contains(err.Error(), "agent key revoked") {
		t.Fatalf("err = %v", err)
	}
	plain := errors.New("connection refused")
	if dialRefusal(plain, nil) != plain || refusedByHub(plain) {
		t.Fatal("network errors must stay plain")
	}
	if !refusedByHub(&websocket.CloseError{Code: websocket.ClosePolicyViolation, Text: "bound"}) {
		t.Fatal("close 1008 is a refusal")
	}
}
