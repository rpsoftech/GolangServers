package whatsapp_server_apis

import (
	"net/http"
	"slices"
	"testing"
	"time"

	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	"github.com/rpsoftech/golang-servers/interfaces"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
)

const (
	lidRecipient   = "123456789012345@lid"
	groupRecipient = "120363012345678901@g.us"
)

func useGroupMessages(t *testing.T, on bool) {
	old := whatsapp_config.WhatsappNumberConfigMap
	t.Cleanup(func() { whatsapp_config.WhatsappNumberConfigMap = old })
	whatsapp_config.WhatsappNumberConfigMap = &whatsapp_interfaces.IServerConfig{
		Webhooks: map[string]whatsapp_interfaces.WebhookConfig{testToken: {GroupMessages: on}, "other": {GroupMessages: !on}},
	}
}

// Every send route takes a LID, and a group only where groups are on. A refused
// group stops the whole request, so nothing is sent by half.
func TestSendRoutesTakeALIDAndAGroup(t *testing.T) {
	requests := map[string]func(to string) *http.Request{
		"text": func(to string) *http.Request {
			return jsonRequest("/send_message", `{"to":["`+to+`"],"msg":"hi"}`, false)
		},
		"text v2": func(to string) *http.Request {
			return jsonRequest("/v2/send_message", `{"to":["`+to+`"],"msg":"hi"}`, false)
		},
		"text in back": func(to string) *http.Request {
			return jsonRequest("/v2/send_message", `{"to":["`+to+`"],"msg":"hi"}`, true)
		},
		"base64": func(to string) *http.Request {
			return jsonRequest("/v2/send_media_64", `{"to":["`+to+`"],"fileName":"a.pdf","base64":"aGVsbG8="}`, false)
		},
		"url": func(to string) *http.Request {
			return jsonRequest("/v2/send_media_url", `{"to":["`+to+`"],"url":"https://example.com/a.pdf"}`, false)
		},
		"urls": func(to string) *http.Request {
			return jsonRequest("/send_media_url_multiple", `{"to":["`+to+`"],"urls":["https://example.com/a.pdf"]}`, false)
		},
		"multipart": func(to string) *http.Request {
			return multipartRequest(t, map[string]string{"to": to}, "a.pdf", []byte("x"), false)
		},
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			stub := &stubSender{calls: make(chan sendCall, 1)}
			app := newTestApp(t, stub)
			for _, tc := range []struct {
				to       string
				groupsOn bool
				taken    bool
			}{{lidRecipient, false, true}, {groupRecipient, true, true}, {groupRecipient, false, false}} {
				useGroupMessages(t, tc.groupsOn)
				resp := do(t, app, request(tc.to))
				if !tc.taken {
					if resp.status != http.StatusBadRequest || resp.errorCode(t) != interfaces.ERROR_INVALID_INPUT {
						t.Errorf("%s, groups %v: answer %d %s, want 400", tc.to, tc.groupsOn, resp.status, resp.body)
					}
					assertNoCall(t, stub)
					continue
				}
				if resp.status != http.StatusOK {
					t.Fatalf("%s, groups %v: answer %d %s", tc.to, tc.groupsOn, resp.status, resp.body)
				}
				call := waitCall(t, stub)
				if !slices.Equal(call.to, []string{tc.to}) {
					t.Errorf("sent to %v, want %s", call.to, tc.to)
				}
				units := 1
				if tc.to == groupRecipient {
					units = groupUnits
				}
				assertTimeout(t, call, time.Duration(units)*perRecipientTimeout)
			}
		})
	}
}

func TestAnswerNamesTheAddress(t *testing.T) {
	useGroupMessages(t, true)
	stub := &stubSender{calls: make(chan sendCall, 1)}
	body := `{"to":[" ` + lidRecipient + ` ","` + groupRecipient + `","` + lidRecipient + `","+919876543210"],"msg":"hi"}`
	resp := do(t, newTestApp(t, stub), jsonRequest("/v2/send_message", body, false))
	want := `{"` + groupRecipient + `":"ID-` + groupRecipient + `","` + lidRecipient + `":"ID-` + lidRecipient + `","919876543210":"ID-919876543210"}`
	if string(resp.body) != want {
		t.Errorf("answer = %s, want %s", resp.body, want)
	}
	if call := waitCall(t, stub); len(call.to) != 3 {
		t.Errorf("sent to %v, want each recipient once", call.to)
	}
}

func TestGroupIsRefusedWithoutAConfig(t *testing.T) {
	old := whatsapp_config.WhatsappNumberConfigMap
	t.Cleanup(func() { whatsapp_config.WhatsappNumberConfigMap = old })
	whatsapp_config.WhatsappNumberConfigMap = nil
	stub := &stubSender{calls: make(chan sendCall, 1)}
	resp := do(t, newTestApp(t, stub), jsonRequest("/send_message", `{"to":["919876543210","`+groupRecipient+`"],"msg":"hi"}`, false))
	if resp.status != http.StatusBadRequest {
		t.Errorf("answer %d %s, want 400", resp.status, resp.body)
	}
	assertNoCall(t, stub)
}
