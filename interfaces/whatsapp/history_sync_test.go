package whatsapp_interfaces

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistorySyncSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		entry   string
		off     bool
		warning bool
	}{
		"missing":      {``, false, false},
		"null":         {`,"historySync":null`, false, false},
		"off":          {`,"historySync":{"token-one":false}`, true, false},
		"on":           {`,"historySync":{"token-one":true}`, false, false},
		"other token":  {`,"historySync":{"token-two":false}`, false, false},
		"wrong value":  {`,"historySync":{"token-one":"no","token-two":false}`, false, true},
		"wrong type":   {`,"historySync":false`, false, true},
		"typing error": {`,"historySync":{"token-onee":false}`, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			out := captureLog(t)
			path := filepath.Join(t.TempDir(), "server.config.json")
			if err := os.WriteFile(path, []byte(`{"tokens":{"token-one":"","token-two":""}`+tc.entry+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
			sc := ReadConfigFileAndReturniserverConfig(path)
			if sc.HistorySyncOn("token-one") == tc.off {
				t.Errorf("on = %v, want %v", !tc.off, tc.off)
			}
			if got := out.Len() > 0; got != tc.warning {
				t.Errorf("log = %q, want a line: %v", out.String(), tc.warning)
			}
			if strings.Contains(out.String(), "token-one") {
				t.Errorf("log has a full token: %q", out.String())
			}

			// A save, as after each login, keeps what was typed.
			read := func() any {
				dat, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var file map[string]any
				if err := json.Unmarshal(dat, &file); err != nil {
					t.Fatal(err)
				}
				value, _ := json.Marshal(file["historySync"])
				return string(value)
			}
			before := read()
			sc.SetJID("token-one", "jid")
			sc.Save()
			if after := read(); after != before {
				t.Errorf("historySync after a save = %s, want %s", after, before)
			}
		})
	}
	var none *IServerConfig
	if !none.HistorySyncOn("token-one") {
		t.Error("history sync is off without a config")
	}
}
