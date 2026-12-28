package whatsapp_webhook

import (
	"strings"
	"testing"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
)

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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTarget(whatsapp_interfaces.WebhookConfig{PortalURL: tc.url, Secret: tc.secret})
			if tc.want == "" {
				if err == nil {
					t.Fatalf("got %q, want an error", got.baseURL)
				}
				return
			}
			if err != nil || got.baseURL != tc.want || got.secret != strings.TrimSpace(tc.secret) {
				t.Fatalf("got %q, %v; want %q", got.baseURL, err, tc.want)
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
