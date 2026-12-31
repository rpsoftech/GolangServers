package soham_common_req_keys

import (
	"testing"
	"time"
)

func TestSendTimeout(t *testing.T) {
	people := func(n int) []string { return make([]string, n) }
	const group = "120363012345678901@g.us"
	tests := []struct {
		messageType MessageType
		to          []string
		want        time.Duration
	}{
		{SEND_TEXT_MESSAGE, nil, 10 * time.Second},
		{SEND_TEXT_MESSAGE, people(1), 10 * time.Second},
		{SEND_TEXT_MESSAGE, people(3), 30 * time.Second},
		{SEND_BASE64_IMAGE, people(4), 2 * time.Minute},
		{SEND_FILE_PATH_MEDIA, people(2), time.Minute},
		{SEND_WEB_MEDIA, people(2), 90 * time.Second},
		{SEND_TEXT_MESSAGE, people(30), MaxSendTimeout},
		{SEND_TEXT_MESSAGE, people(31), MaxSendTimeout},
		{SEND_BASE64_IMAGE, people(11), MaxSendTimeout},
		{SEND_WEB_MEDIA, people(100000), MaxSendTimeout},
		{STATUS_MESSAGE, people(1), MaxSendTimeout},
		{MessageType("UNKNOWN"), people(3), MaxSendTimeout},
		{SEND_TEXT_MESSAGE, []string{"123456789012345@lid"}, 10 * time.Second},
		{SEND_TEXT_MESSAGE, []string{group}, 2 * time.Minute},
		{SEND_WEB_MEDIA, []string{group}, 2 * time.Minute},
		{SEND_TEXT_MESSAGE, []string{"919876543210", group}, 130 * time.Second},
		{SEND_TEXT_MESSAGE, []string{group, group, group}, MaxSendTimeout},
	}
	for _, tc := range tests {
		if got := SendTimeout(tc.messageType, tc.to); got != tc.want {
			t.Errorf("SendTimeout(%s, %d recipients) = %s, want %s", tc.messageType, len(tc.to), got, tc.want)
		}
	}
}

func TestMaxWebsocketMessageSize(t *testing.T) {
	if MaxWebsocketMessageSize != 64<<20 {
		t.Fatalf("MaxWebsocketMessageSize = %d, want %d", MaxWebsocketMessageSize, 64<<20)
	}
}
