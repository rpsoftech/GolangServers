package whatsapp_server_apis

import (
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	whatsapp_functions "github.com/rpsoftech/golang-servers/functions/whatsapp"
	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	"github.com/rpsoftech/golang-servers/interfaces"
	"go.mau.fi/whatsmeow/types"
)

const (
	// perRecipientTimeout is the send budget for one recipient (or one
	// recipient and one file, for multi-file sends).
	perRecipientTimeout = 30 * time.Second
	// groupUnits is how many recipients a group counts for, 2 minutes. The
	// first message to a big group asks WhatsApp for its members, their
	// devices and their keys, and is encrypted for each device.
	groupUnits = 4
	// maxSendTimeout caps the budget for large recipient lists.
	maxSendTimeout = 15 * time.Minute
	// minNumberDigits is the shortest phone number accepted in `to`.
	minNumberDigits = 7
)

// uploadDir is where multipart uploads are stored until they are sent.
// Tests point it at a temporary directory.
var uploadDir = "./tmp"

// sendUnits counts the recipients for sendTimeout.
func sendUnits(to []string) int {
	units := len(to)
	for _, recipient := range to {
		if address, ok := whatsapp_core.ParseAddress(recipient); ok && address.Server == types.GroupServer {
			units += groupUnits - 1
		}
	}
	return units
}

// sendTimeout scales the per-recipient budget by units and caps it.
func sendTimeout(units int) time.Duration {
	if units < 1 {
		units = 1
	}
	if units > int(maxSendTimeout/perRecipientTimeout) {
		return maxSendTimeout
	}
	return perRecipientTimeout * time.Duration(units)
}

func invalidInput(message string, extra any) *interfaces.RequestError {
	return &interfaces.RequestError{
		StatusCode: http.StatusBadRequest,
		Code:       interfaces.ERROR_INVALID_INPUT,
		Message:    message,
		Name:       "ERROR_INVALID_INPUT",
		Extra:      extra,
	}
}

func invalidBody(err error) *interfaces.RequestError {
	return invalidInput("Invalid Request Body", err.Error())
}

// normalizeRecipients checks every entry of to and returns a copy with
// whitespace and the optional leading "+" of a number removed. The core send
// functions add the "+" themselves. An entry can also be a LID (123...@lid) or
// a group (123...@g.us). The entries are copies, see cloneAll.
func normalizeRecipients(to []string) ([]string, error) {
	if len(to) == 0 {
		return nil, invalidInput("Number Not Found", nil)
	}
	out := make([]string, len(to))
	for i, raw := range to {
		recipient := strings.TrimSpace(raw)
		if _, ok := whatsapp_core.ParseAddress(recipient); ok {
			out[i] = strings.Clone(recipient)
			continue
		}
		number := strings.TrimPrefix(recipient, "+")
		if len(number) < minNumberDigits || !allDigits(number) {
			return nil, invalidInput(fmt.Sprintf("Invalid Number %q", raw), nil)
		}
		out[i] = strings.Clone(number)
	}
	return out, nil
}

// checkGroups refuses a request with a group in to when the number of the
// request does not have groupMessages on.
func checkGroups(c fiber.Ctx, to []string) error {
	for _, recipient := range to {
		if address, ok := whatsapp_core.ParseAddress(recipient); !ok || address.Server != types.GroupServer {
			continue
		}
		token, err := whatsapp_functions.ExtractNumberFromCtx(c)
		if err != nil {
			return err
		}
		if !whatsapp_config.WhatsappNumberConfigMap.GroupMessagesOn(token) {
			return invalidInput("Group Messages Are Off For This Number", recipient)
		}
		return nil
	}
	return nil
}

// recipientsFor returns the recipients to send to. The answer has one entry per
// number, so version 2 sends once to a number that is listed twice; its answer
// could otherwise name only the last message. Version 1 sends as before.
func recipientsFor(c fiber.Ctx, to []string) ([]string, error) {
	numbers, err := normalizeRecipients(to)
	if err == nil {
		err = checkGroups(c, numbers)
	}
	if err != nil || !answersMessageIDs(c) {
		return numbers, err
	}
	seen := make(map[string]bool, len(numbers))
	unique := numbers[:0]
	for _, number := range numbers {
		if !seen[number] {
			seen[number] = true
			unique = append(unique, number)
		}
	}
	return unique, nil
}

// cloneAll copies values that must outlive the request. Fiber reuses the memory
// of a form body for later requests. Every message outlives its request, not
// only one sent in the background: whatsmeow keeps the last messages and
// encrypts them again when a phone could not read one.
func cloneAll(values []string) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = strings.Clone(value)
	}
	return out
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// parseRecipientsField reads the multipart `to` field. It accepts a JSON
// array of strings or numbers, or a comma-separated list.
func parseRecipientsField(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "[") {
		var asStrings []string
		if err := json.Unmarshal([]byte(raw), &asStrings); err == nil {
			return asStrings, nil
		}
		var asNumbers []json.Number
		if err := json.Unmarshal([]byte(raw), &asNumbers); err == nil {
			out := make([]string, len(asNumbers))
			for i, n := range asNumbers {
				out[i] = n.String()
			}
			return out, nil
		}
		return nil, invalidInput("Invalid `to` Field, Expected JSON Array Or Comma Separated List", nil)
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out, nil
}

// parseMsgField reads the multipart `msg` field as plain text. A value that
// is a JSON string literal (the old client format) is decoded.
func parseMsgField(raw string) string {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		var decoded string
		if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
			return decoded
		}
	}
	return raw
}

// lookupConnection returns the logged-in connection for token, or the
// request error to send back. For a number that is offline, version 2 answers
// an error; version 1 goes on and answers false per number, as always.
func lookupConnection(c fiber.Ctx, token string) (whatsappSender, error) {
	connection, ok := getConnection(token)
	if !ok {
		return nil, &interfaces.RequestError{
			StatusCode: http.StatusNotFound,
			Code:       interfaces.ERROR_CONNECTION_NOT_FOUND,
			Message:    fmt.Sprintf("Number %s Not Found", token),
			Name:       "ERROR_CONNECTION_NOT_FOUND",
		}
	}
	statusError := connection.ReturnStatusErrorV1
	if answersMessageIDs(c) {
		statusError = connection.ReturnStatusError
	}
	if err := statusError(); err != nil {
		return nil, err
	}
	return connection, nil
}

func isHeadless(c fiber.Ctx) bool {
	headless, err := strconv.ParseBool(whatsapp_functions.ExtractKeyFromHeader(c, "Headless"))
	return err == nil && headless
}

// sendFailed is returned when a core send function gives back no result,
// which it does when it could not prepare the media.
func sendFailed(statusCode int, message string) *interfaces.RequestError {
	code := interfaces.ERROR_INTERNAL_SERVER
	name := "ERROR_INTERNAL_SERVER"
	if statusCode == http.StatusBadRequest {
		code = interfaces.ERROR_INVALID_INPUT
		name = "ERROR_INVALID_INPUT"
	}
	return &interfaces.RequestError{
		StatusCode: statusCode,
		Code:       code,
		Message:    message,
		Name:       name,
	}
}

// saveUpload writes an uploaded file to a new, unique file in uploadDir and
// returns its path. The caller must remove the file.
func saveUpload(file *multipart.FileHeader) (path string, err error) {
	if err := os.MkdirAll(uploadDir, 0o755); err != nil {
		return "", err
	}
	src, err := file.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()

	dst, err := os.CreateTemp(uploadDir, "upload-*"+filepath.Ext(filepath.Base(file.Filename)))
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := dst.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(dst.Name())
		}
	}()
	if _, err = io.Copy(dst, src); err != nil {
		return "", err
	}
	return dst.Name(), nil
}
