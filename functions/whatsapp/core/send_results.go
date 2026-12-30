package whatsapp_core

import (
	"context"
	"encoding/json"
	"errors"

	"go.mau.fi/whatsmeow"
)

type (
	// SendResult is what is known about the message to one number.
	SendResult struct {
		// ID is the id of the message. It is empty when nothing was sent.
		ID string
		// Unconfirmed means that WhatsApp did not answer in time, so the
		// message may or may not have gone out.
		Unconfirmed bool
	}
	// SendResults maps each recipient number to its result.
	SendResults map[string]SendResult
)

// statusUnconfirmed marks an unconfirmed message in the JSON form.
const statusUnconfirmed = "unconfirmed"

// MarshalJSON writes the message id as a string for a number that was sent
// to, false for one that was not, and an object with the id and a status when
// WhatsApp did not confirm the message.
func (r SendResults) MarshalJSON() ([]byte, error) {
	if r == nil {
		return []byte("null"), nil
	}
	out := make(map[string]any, len(r))
	for number, result := range r {
		switch {
		case result.ID == "":
			out[number] = false
		case result.Unconfirmed:
			out[number] = map[string]string{"id": result.ID, "status": statusUnconfirmed}
		default:
			out[number] = result.ID
		}
	}
	return json.Marshal(out)
}

// Sent reduces the results to whether WhatsApp confirmed the message to each
// number. It returns nil for nil results.
func (r SendResults) Sent() map[string]bool {
	if r == nil {
		return nil
	}
	out := make(map[string]bool, len(r))
	for number, result := range r {
		out[number] = result.ID != "" && !result.Unconfirmed
	}
	return out
}

// failedSend is the result of a send that ended with err. The message may have
// gone out when the wait for WhatsApp's answer was cut short.
func failedSend(sent whatsmeow.SendResponse, err error) SendResult {
	if errors.Is(err, whatsmeow.ErrServerReturnedError) || !written(sent, err) {
		return SendResult{}
	}
	var disconnected *whatsmeow.DisconnectedError
	if errors.Is(err, whatsmeow.ErrMessageTimedOut) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.As(err, &disconnected) || sent.DebugTimings.Retry > 0 {
		return SendResult{ID: sent.ID, Unconfirmed: sent.ID != ""}
	}
	return SendResult{}
}

// written reports whether whatsmeow got as far as writing the message to the
// socket. Before that it makes queries of its own (LID, device list), which
// fail with the same kinds of error, but wrapped in a text.
func written(sent whatsmeow.SendResponse, err error) bool {
	timings := sent.DebugTimings
	if timings.Send > 0 || timings.Resp > 0 || timings.Retry > 0 {
		return true
	}
	// Send can be 0 for a written message, because the clock on Windows is
	// coarse. The wait for the answer returns these errors as they are.
	return err == whatsmeow.ErrMessageTimedOut || err == context.DeadlineExceeded || err == context.Canceled
}
