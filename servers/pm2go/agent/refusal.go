package agent

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gorilla/websocket"
)

// hubRefusal is an error the hub gave on purpose (bad, revoked or expired agent
// key, key bound to another machine, too many failed attempts).
type hubRefusal struct{ msg string }

func (e *hubRefusal) Error() string { return "hub refused this agent: " + e.msg }

func refusedByHub(err error) bool {
	var r *hubRefusal
	if errors.As(err, &r) {
		return true
	}
	var ce *websocket.CloseError
	return errors.As(err, &ce) && ce.Code == websocket.ClosePolicyViolation
}

// dialRefusal turns a 401, 403 or 429 answer of the hub into a clear message.
func dialRefusal(err error, resp *http.Response) error {
	if resp == nil || (resp.StatusCode != 401 && resp.StatusCode != 403 && resp.StatusCode != 429) {
		return err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	return &hubRefusal{msg: strings.TrimSpace(string(b))}
}
