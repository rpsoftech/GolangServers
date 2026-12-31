package soham_common_req_keys

import (
	"strings"
	"time"
)

// MaxWebsocketMessageSize caps one websocket message between the server and
// the client. The client sets it as its read limit, and the server rejects a
// request whose message would be larger before it writes it. Base64 media is
// the largest payload.
const MaxWebsocketMessageSize = 64 << 20 // 64 MiB

// Base send timeouts per recipient, and the overall cap.
const (
	TextSendTimeout     = 10 * time.Second
	MediaSendTimeout    = 30 * time.Second
	WebMediaSendTimeout = 45 * time.Second
	MaxSendTimeout      = 5 * time.Minute

	// GroupSendTimeout is for a group instead of the base timeout. The first
	// message to a big group asks WhatsApp for its members, their devices and
	// their keys, and is encrypted for each device.
	GroupSendTimeout = 2 * time.Minute
)

// ERROR_MESSAGE_TOO_LARGE is returned when a request does not fit in one
// websocket message.
const ERROR_MESSAGE_TOO_LARGE = 210

// BaseSendTimeout is the send timeout for one recipient of messageType. It is
// 0 for a type that sends nothing.
func BaseSendTimeout(messageType MessageType) time.Duration {
	switch messageType {
	case SEND_TEXT_MESSAGE:
		return TextSendTimeout
	case SEND_BASE64_IMAGE, SEND_FILE_PATH_MEDIA:
		return MediaSendTimeout
	case SEND_WEB_MEDIA:
		return WebMediaSendTimeout
	}
	return 0
}

// SendTimeout is how long the client may take to send messageType to all of to:
// the base timeout per person and GroupSendTimeout per group (...@g.us), capped
// at MaxSendTimeout. No recipient counts as one, and an unknown type gets the cap.
// The server waits a little longer than this for the client's reply.
func SendTimeout(messageType MessageType, to []string) time.Duration {
	base := BaseSendTimeout(messageType)
	if base <= 0 {
		return MaxSendTimeout
	}
	total := time.Duration(0)
	for _, recipient := range to {
		if strings.HasSuffix(recipient, "@g.us") {
			total += GroupSendTimeout
		} else {
			total += base
		}
		if total >= MaxSendTimeout {
			return MaxSendTimeout
		}
	}
	return max(total, base)
}
