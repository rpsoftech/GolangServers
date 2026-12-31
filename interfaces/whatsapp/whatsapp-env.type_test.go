package whatsapp_interfaces

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func newTestConfig(t *testing.T) *IServerConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.config.json")
	if err := os.WriteFile(path, []byte(`{"tokens":{"existing":"jid-1"},"JID":{}}`), 0644); err != nil {
		t.Fatal(err)
	}
	return ReadConfigFileAndReturniserverConfig(path)
}

func readSaved(t *testing.T, path string) map[string]map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]map[string]string
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("saved file is not valid JSON: %v\n%s", err, data)
	}
	return saved
}

func TestReadConfigInitialisesJID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.config.json")
	if err := os.WriteFile(path, []byte(`{"tokens":{"a":""}}`), 0644); err != nil {
		t.Fatal(err)
	}
	sc := ReadConfigFileAndReturniserverConfig(path)
	sc.SetJID("a", "jid") // must not panic on a nil map
	if got := sc.GetJID("a"); got != "jid" {
		t.Fatalf("GetJID = %q, want jid", got)
	}
	if sc.GetConfigPath() != path {
		t.Fatalf("GetConfigPath = %q, want %q", sc.GetConfigPath(), path)
	}
}

func TestAddTokenRefusesDuplicates(t *testing.T) {
	sc := newTestConfig(t)
	if sc.AddToken("existing", "other") {
		t.Fatal("AddToken accepted an existing token")
	}
	if v, _ := sc.GetToken("existing"); v != "jid-1" {
		t.Fatalf("existing token value = %q, want jid-1 (must not be overwritten)", v)
	}
	if !sc.AddToken("new", "v") {
		t.Fatal("AddToken refused a new token")
	}
	if sc.AddToken("new", "v2") {
		t.Fatal("AddToken accepted the same new token twice")
	}
	if v, ok := sc.GetToken("new"); !ok || v != "v" {
		t.Fatalf("GetToken(new) = %q, %v; want v, true", v, ok)
	}
	if _, ok := sc.GetToken("missing"); ok {
		t.Fatal("GetToken found a missing token")
	}
}

func TestAddTokenConcurrentDuplicatesOnlyOneWins(t *testing.T) {
	sc := newTestConfig(t)
	const workers = 32
	var wg sync.WaitGroup
	results := make(chan bool, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- sc.AddToken("race", "v")
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for ok := range results {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("%d AddToken calls won, want exactly 1", wins)
	}
}

func TestSaveWritesValidJSON(t *testing.T) {
	sc := newTestConfig(t)
	sc.AddToken("t2", "")
	sc.SetJID("existing", "123@s.whatsapp.net")
	sc.Save()

	saved := readSaved(t, sc.GetConfigPath())
	if saved["tokens"]["existing"] != "jid-1" || saved["tokens"]["t2"] != "" {
		t.Fatalf("saved tokens = %v", saved["tokens"])
	}
	if _, ok := saved["tokens"]["t2"]; !ok {
		t.Fatal("saved tokens miss t2")
	}
	if saved["JID"]["existing"] != "123@s.whatsapp.net" {
		t.Fatalf("saved JID = %v", saved["JID"])
	}
	if len(saved) != 2 {
		t.Fatalf("saved keys = %v, want only tokens and JID", saved)
	}

	// The file must load back.
	again := ReadConfigFileAndReturniserverConfig(sc.GetConfigPath())
	if v, ok := again.GetToken("existing"); !ok || v != "jid-1" {
		t.Fatalf("reloaded token = %q, %v", v, ok)
	}
}

func TestSaveToNewPath(t *testing.T) {
	sc := newTestConfig(t)
	path := filepath.Join(t.TempDir(), "copy.json")
	sc.SetConfigPath(path).Save()
	readSaved(t, path)
}

// Run with -race: readers, writers and saves on one config at the same time.
func TestConcurrentAccess(t *testing.T) {
	sc := newTestConfig(t)
	const workers = 16
	const rounds = 50
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				token := fmt.Sprintf("tok-%d-%d", w, i)
				sc.AddToken(token, "")
				sc.GetToken(token)
				sc.GetToken("existing")
				sc.SetJID(token, "jid")
				sc.GetJID(token)
				if i%10 == 0 {
					sc.DeleteJID(token)
					for range sc.TokensSnapshot() {
					}
					sc.Save()
				}
			}
		}(w)
	}
	wg.Wait()
	sc.Save()

	saved := readSaved(t, sc.GetConfigPath())
	if got, want := len(saved["tokens"]), workers*rounds+1; got != want {
		t.Fatalf("saved %d tokens, want %d", got, want)
	}
	if got, want := len(saved["JID"]), workers*(rounds-rounds/10); got != want {
		t.Fatalf("saved %d JIDs, want %d", got, want)
	}
}

// The server rewrites its config file when a number logs in. The webhook
// settings an admin typed must survive that.
func TestSaveKeepsWebhooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.config.json")
	content := `{"tokens":{"a":""},"webhooks":{"a":{"portalUrl":"https://portal.example.com","secret":"s1","groupMessages":true}}}`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	sc := ReadConfigFileAndReturniserverConfig(path)
	sc.SetJID("a", "jid")
	sc.Save()

	got := ReadConfigFileAndReturniserverConfig(path).WebhooksSnapshot()
	want := WebhookConfig{PortalURL: "https://portal.example.com", Secret: "s1", GroupMessages: true}
	if len(got) != 1 || got["a"] != want {
		t.Fatalf("webhooks after save = %v, want %v for token a", got, want)
	}
}

// A mistake in one webhook entry turns off that entry only, is logged without
// the secret, and is still in the file after a save, so an admin can fix it.
func TestWebhookOfTheWrongTypeIsLoggedAndKept(t *testing.T) {
	const good = `"good":{"portalUrl":"https://portal.example.com","secret":"s1"}`
	cases := map[string]struct {
		webhooks string
		working  int
	}{
		"number as secret":   {`{"badtoken":{"portalUrl":"https://portal.example.com","secret":99887766},` + good + `}`, 1},
		"text as groups":     {`{"badtoken":{"portalUrl":"https://portal.example.com","secret":"99887766","groupMessages":"yes"},` + good + `}`, 1},
		"text as entry":      {`{"badtoken":"https://portal.example.com",` + good + `}`, 1},
		"list for the whole": {`["https://portal.example.com"]`, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			log.SetOutput(&out)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			path := filepath.Join(t.TempDir(), "server.config.json")
			if err := os.WriteFile(path, []byte(`{"tokens":{"good":"1","badtoken":"2"},"webhooks":`+tc.webhooks+`}`), 0o644); err != nil {
				t.Fatal(err)
			}
			sc := ReadConfigFileAndReturniserverConfig(path)
			if got := sc.WebhooksSnapshot(); len(got) != tc.working || (tc.working == 1 && got["good"].Secret != "s1") {
				t.Errorf("%d webhooks work, want %d", len(got), tc.working)
			}
			if out.Len() == 0 || strings.Contains(out.String(), "99887766") || strings.Contains(out.String(), "badtoken") {
				t.Errorf("log = %q, want a line without the secret and the full token", out.String())
			}

			sc.SetJID("good", "jid")
			sc.Save()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var saved struct {
				JID      map[string]string
				Webhooks any `json:"webhooks"`
			}
			var want any
			if json.Unmarshal(data, &saved) != nil || json.Unmarshal([]byte(tc.webhooks), &want) != nil {
				t.Fatalf("not valid JSON: %s", data)
			}
			if saved.JID["good"] != "jid" || !reflect.DeepEqual(saved.Webhooks, want) {
				t.Errorf("saved file = %s, want the webhooks as typed", data)
			}
		})
	}
}

func TestGroupMessagesOn(t *testing.T) {
	config := &IServerConfig{Webhooks: map[string]WebhookConfig{"on": {GroupMessages: true}, "off": {}}}
	if !config.GroupMessagesOn("on") || config.GroupMessagesOn("off") || config.GroupMessagesOn("missing") {
		t.Error("groupMessages must be on only for the token that sets it")
	}
	var none *IServerConfig
	if none.GroupMessagesOn("on") {
		t.Error("groupMessages is on without a config")
	}
}

func TestMaskToken(t *testing.T) {
	for token, want := range map[string]string{
		"": "***", "abc": "***", "abcd": "***", "abcde": "abcd***", "token-1234567": "toke***",
	} {
		if got := MaskToken(token); got != want {
			t.Errorf("MaskToken(%q) = %q, want %q", token, got, want)
		}
	}
}

func TestLogOfABadWebhookHidesAShortToken(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	path := filepath.Join(t.TempDir(), "server.config.json")
	if err := os.WriteFile(path, []byte(`{"tokens":{"q7z":"1"},"webhooks":{"q7z":"no object"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ReadConfigFileAndReturniserverConfig(path)
	if out.Len() == 0 || strings.Contains(out.String(), "q7z") {
		t.Errorf("log = %q, want a line without the token", out.String())
	}
}
