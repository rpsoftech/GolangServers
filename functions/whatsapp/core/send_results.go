package whatsapp_core

import "encoding/json"

// SendResults maps each recipient number to the id WhatsApp gave the message
// sent to it. An empty id means that nothing was sent to that number.
type SendResults map[string]string

// MarshalJSON writes the message id as a string for a number that was sent
// to, and false for one that was not.
func (r SendResults) MarshalJSON() ([]byte, error) {
	if r == nil {
		return []byte("null"), nil
	}
	out := make(map[string]any, len(r))
	for number, id := range r {
		if id == "" {
			out[number] = false
		} else {
			out[number] = id
		}
	}
	return json.Marshal(out)
}

// Sent reduces the results to whether each number was sent to. It returns nil
// for nil results.
func (r SendResults) Sent() map[string]bool {
	if r == nil {
		return nil
	}
	out := make(map[string]bool, len(r))
	for number, id := range r {
		out[number] = id != ""
	}
	return out
}
