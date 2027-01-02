package whatsapp_webhook

import (
	"strings"
	"testing"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
)

// baseURL is the start that the three addresses of a portalUrl share, or "".
func baseURL(to target) string {
	base := strings.TrimSuffix(to.addresses[callIncoming], callIncoming)
	if len(to.addresses) != 3 || to.addresses[callOutgoing] != base+callOutgoing || to.addresses[callStatus] != base+callStatus {
		return ""
	}
	return base
}

func TestParseTarget(t *testing.T) {
	cases := []struct {
		name, url, secret string
		want              string // base URL; empty means an error
	}{
		{"address", "https://portal.example.com", "s", "https://portal.example.com/api/v1/public/whatsapp/"},
		{"trailing slash and spaces", " https://portal.example.com/ ", " s ", "https://portal.example.com/api/v1/public/whatsapp/"},
		{"local http", "http://127.0.0.1:8080", "s", "http://127.0.0.1:8080/api/v1/public/whatsapp/"},
		{"remote http", "http://portal.example.com", "s", ""},
		{"no scheme", "portal.example.com", "s", ""},
		{"with a path", "https://portal.example.com/api/v1", "s", ""},
		{"with a login", "https://u:p@portal.example.com", "s", ""},
		{"empty address", "", "s", ""},
		{"empty secret", "https://portal.example.com", " ", ""},
		{"line break in secret", "https://portal.example.com", "a\nb", ""},
		{"control character in secret", "https://portal.example.com", "a\x01b", ""},
		{"delete character in secret", "https://portal.example.com", "a\x7fb", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTarget(whatsapp_interfaces.WebhookConfig{PortalURL: tc.url, Secret: tc.secret})
			if tc.want == "" {
				if err == nil {
					t.Fatalf("got %q, want an error", baseURL(got))
				}
				return
			}
			if err != nil || baseURL(got) != tc.want || got.secret != strings.TrimSpace(tc.secret) {
				t.Fatalf("got %q, %v; want %q", baseURL(got), err, tc.want)
			}
		})
	}
}

func TestBadSettingTurnsOffOnlyThatToken(t *testing.T) {
	d := NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
		"good": {PortalURL: "https://portal.example.com", Secret: "s"},
		"bad":  {PortalURL: "portal", Secret: "s"},
	})
	if !d.Enabled("good") || d.Enabled("bad") || d.Enabled("missing") {
		t.Errorf("enabled: good %v, bad %v, missing %v; want only good", d.Enabled("good"), d.Enabled("bad"), d.Enabled("missing"))
	}
}

func TestGroupMessagesAreOffByDefault(t *testing.T) {
	for _, on := range []bool{false, true} {
		got, err := parseTarget(whatsapp_interfaces.WebhookConfig{PortalURL: "https://portal.example.com", Secret: "s", GroupMessages: on})
		if err != nil || got.groupMessages != on {
			t.Errorf("groupMessages %v gave %v, %v", on, got.groupMessages, err)
		}
	}
}

func TestSettingOfAnUnknownTokenIsLoggedAndLeftOut(t *testing.T) {
	out := captureLog(t)
	config := whatsapp_interfaces.WebhookConfig{PortalURL: "https://portal.example.com", Secret: testSecret}
	got := ForKnownTokens(
		map[string]whatsapp_interfaces.WebhookConfig{testToken: config, "tokne-1234567": config},
		map[string]string{testToken: "919876543210"},
	)
	if len(got) != 1 || got[testToken] != config {
		t.Errorf("got %d settings, want only the one of the known token", len(got))
	}
	if !strings.Contains(out.String(), "tokn***: webhook is off") || strings.Contains(out.String(), "tokne-1234567") {
		t.Errorf("log = %q, want a line with the masked token", out)
	}
}
