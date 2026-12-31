package whatsapp_server_apis

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxReferenceBytes caps the caller's reference, which is kept in memory for
// each message of the send.
const maxReferenceBytes = 128

// parseReference checks the optional reference of a send. The portal gets it
// back in the statuses of the messages. It returns a copy, see cloneAll.
func parseReference(raw string) (string, error) {
	if len(raw) > maxReferenceBytes {
		return "", invalidInput(fmt.Sprintf("Invalid Reference, At Most %d Bytes Are Allowed", maxReferenceBytes), nil)
	}
	if !utf8.ValidString(raw) || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", invalidInput("Invalid Reference, Control Characters Are Not Allowed", nil)
	}
	return strings.Clone(raw), nil
}
