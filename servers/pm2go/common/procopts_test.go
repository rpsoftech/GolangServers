package common

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestProcessOptionsInEcosystemJSONAndYAML(t *testing.T) {
	dir := t.TempDir()
	js := filepath.Join(dir, "eco.json")
	os.WriteFile(js, []byte(`{"apps":[
	 {"script":"a","uid":1000,"gid":"staff","env_file":".env","merge_logs":true,"time":true,"env_prod":{"X":"1"}},
	 {"script":"b","uid":"deploy","env_file":[".env","more.env"],"log_date_format":"15:04"}]}`), 0o644)
	ym := filepath.Join(dir, "eco.yaml")
	os.WriteFile(ym, []byte("apps:\n  - script: a\n    uid: 1000\n    gid: staff\n    env_file: .env\n    merge_logs: true\n    time: true\n    env_prod:\n      X: 1\n  - script: b\n    uid: deploy\n    env_file: [.env, more.env]\n    log_date_format: \"15:04\"\n"), 0o644)
	var got [2][]AppConfig
	for n, p := range []string{js, ym} {
		apps, warns, err := LoadEcosystemWarn(p, "")
		if err != nil || len(warns) != 0 {
			t.Fatalf("%s: err=%v warnings=%v", p, err, warns)
		}
		got[n] = apps
	}
	a, b := got[0][0], got[0][1]
	if a.UID != "1000" || a.GID != "staff" || !reflect.DeepEqual([]string(a.EnvFile), []string{".env"}) || !a.MergeLogs || !a.Time {
		t.Fatalf("app a = %+v", a)
	}
	if b.UID != "deploy" || len(b.EnvFile) != 2 || b.LogDateFormat != "15:04" {
		t.Fatalf("app b = %+v", b)
	}
	if a.EnvProfiles["prod"]["X"] != "1" || len(a.EnvProfiles) != 1 {
		t.Fatalf("env_file must not be read as an env profile: %v", a.EnvProfiles)
	}
	got[0][0].Env, got[1][0].Env = nil, nil
	if !reflect.DeepEqual(got[0], got[1]) {
		t.Fatalf("JSON and YAML differ:\n%+v\n%+v", got[0], got[1])
	}
}

// Old dump files load unchanged and old configs marshal without the new keys.
func TestOldConfigsStillLoadAndDumpUnchanged(t *testing.T) {
	old := `[{"name":"web","script":"./srv","cwd":"/srv","instances":2,"env":{"A":"1"}}]`
	var cfgs []AppConfig
	if err := json.Unmarshal([]byte(old), &cfgs); err != nil {
		t.Fatal(err)
	}
	c := cfgs[0]
	if c.UID != "" || c.GID != "" || c.EnvFile != nil || c.MergeLogs || c.Time {
		t.Fatalf("new fields must default to off: %+v", c)
	}
	if _, on := c.LogStamp(); on {
		t.Fatal("stamps must default to off")
	}
	out, _ := json.Marshal(cfgs)
	if string(out) != `[{"name":"web","script":"./srv","cwd":"/srv","env":{"A":"1"},"instances":2}]` {
		t.Fatalf("dump changed: %s", out)
	}
}

func TestLogStamp(t *testing.T) {
	for _, c := range []struct {
		cfg    AppConfig
		layout string
		on     bool
	}{
		{AppConfig{}, "", false},
		{AppConfig{Time: true}, DefaultLogDateFormat, true},
		{AppConfig{LogDateFormat: "15:04"}, "15:04", true},
		{AppConfig{Time: true, LogDateFormat: "15:04"}, "15:04", true},
	} {
		if l, on := c.cfg.LogStamp(); l != c.layout || on != c.on {
			t.Errorf("%+v: %q %v", c.cfg, l, on)
		}
	}
}

func TestIDRefRejectsOtherTypes(t *testing.T) {
	var c AppConfig
	if err := json.Unmarshal([]byte(`{"uid":true}`), &c); err == nil {
		t.Fatal("uid: true must be rejected")
	}
}
