package whatsapp_interfaces

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// saveOnce loads a config with these webhooks, saves it as after a login, and
// returns the loaded config and the saved file.
func saveOnce(t *testing.T, webhooks string) (*IServerConfig, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.config.json")
	if err := os.WriteFile(path, []byte(`{"tokens":{"a":""},"webhooks":`+webhooks+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sc := ReadConfigFileAndReturniserverConfig(path)
	sc.SetJID("a", "jid")
	sc.Save()
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sc, string(saved)
}

func TestSaveDoesNotAddURLs(t *testing.T) {
	sc, saved := saveOnce(t, `{"a":{"portalUrl":"https://portal.example.com","secret":"s1"}}`)
	want := `{
    "tokens": {
        "a": ""
    },
    "JID": {
        "a": "jid"
    },
    "webhooks": {
        "a": {
            "portalUrl": "https://portal.example.com",
            "secret": "s1"
        }
    }
}`
	if saved != want {
		t.Errorf("saved file = %s, want %s", saved, want)
	}

	// Without the value from the file, Save writes the struct.
	sc.webhooksInFile = nil
	sc.Save()
	data, err := os.ReadFile(sc.GetConfigPath())
	if err != nil || string(data) != want {
		t.Errorf("saved file = %s, %v; want %s", data, err, want)
	}
}

func TestSaveKeepsURLsAsTyped(t *testing.T) {
	sc, saved := saveOnce(t, `{"a":{"urls":{"incoming":" https://app.example.com/in/?a=1&b=%2F ","statsu":"x"},"secret":"s1"}}`)
	want := WebhookConfig{Secret: "s1", URLs: WebhookURLs{Incoming: " https://app.example.com/in/?a=1&b=%2F "}}
	if got := sc.WebhooksSnapshot()["a"]; got != want {
		t.Errorf("loaded %+v, want %+v", got, want)
	}
	for _, typed := range []string{`"incoming": " https://app.example.com/in/?a=1&b=%2F "`, `"statsu": "x"`} {
		if !strings.Contains(saved, typed) {
			t.Errorf("saved file = %s, want %s in it", saved, typed)
		}
	}
	if strings.Contains(saved, "portalUrl") {
		t.Errorf("saved file = %s, want no portalUrl", saved)
	}
}

func TestURLsOfTheWrongTypeTurnOffOnlyThatEntry(t *testing.T) {
	out := captureLog(t)
	sc, saved := saveOnce(t, `{"badtoken":{"urls":"https://app.example.com/hidden-key","secret":"s1"},"a":{"portalUrl":"https://portal.example.com","secret":"s2"}}`)
	if got := sc.WebhooksSnapshot(); len(got) != 1 || got["a"].Secret != "s2" {
		t.Errorf("webhooks = %+v, want only token a", got)
	}
	if !strings.Contains(out.String(), "urls") || strings.Contains(out.String(), "hidden-key") {
		t.Errorf("log = %q, want a line that names urls and not the address", out.String())
	}
	if !strings.Contains(saved, "hidden-key") {
		t.Errorf("saved file = %s, want the entry as typed", saved)
	}
}
