package cli

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// noDaemon makes every dial fail, so update commands run in this process.
func noDaemon(t *testing.T) {
	t.Helper()
	oldDial, oldSpawn := dial, spawn
	dial = func() (net.Conn, error) { return nil, errors.New("no daemon") }
	spawn = func() error { t.Error("unexpected daemon spawn"); return nil }
	t.Cleanup(func() { dial, spawn = oldDial, oldSpawn })
}

func TestVersionCommand(t *testing.T) {
	old := Version
	Version = "42"
	defer func() { Version = old }()
	out, _ := capture(t, func() {
		if err := cmdVersion(nil); err != nil {
			t.Error(err)
		}
	})
	contains(t, out, "pm2go 42", "channel:", "os/arch:")
	out, _ = capture(t, func() { _ = cmdVersion([]string{"--json"}) })
	var v versionInfo
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Version != "42" || v.OS == "" || v.Arch == "" {
		t.Fatalf("json = %q (%v)", out, err)
	}
	if Main([]string{"version"}) != 0 {
		t.Fatal("version failed")
	}
}

func TestUpdateApplySendsOnlyVersionChannelAndForce(t *testing.T) {
	shortHome(t)
	f := useFake(t, func(r common.Request) common.Response { return okData(common.UpdateStatus{}) })
	if err := cmdUpdate([]string{"apply", "--channel", "STAGING", "--version", "7", "--force"}); err != nil {
		t.Fatal(err)
	}
	if got := f.last(); got.Method != common.MethodUpdateApply {
		t.Fatalf("method = %s", got.Method)
	} else {
		var raw map[string]any
		_ = json.Unmarshal(got.Params, &raw)
		for k := range raw {
			if k != "channel" && k != "version" && k != "force" {
				t.Fatalf("unexpected parameter %q", k)
			}
		}
		if raw["channel"] != "STAGING" || raw["version"] != float64(7) || raw["force"] != true {
			t.Fatalf("params = %v", raw)
		}
	}
}

func TestUpdateRejectsUnknownChannelsAndUrls(t *testing.T) {
	shortHome(t)
	f := useFake(t, func(r common.Request) common.Response { return okData(common.UpdateStatus{}) })
	for _, args := range [][]string{
		{"apply", "--channel", "prod"}, {"check", "--channel", "https://evil.example"}, {"apply", "--url", "https://evil.example/x"},
		{"apply", "--path", "/tmp/x"}, {"bogus"},
	} {
		if err := cmdUpdate(args); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	if len(f.methods()) != 0 {
		t.Fatalf("daemon was called: %v", f.methods())
	}
}

func TestUpdateWithoutDaemonRunsLocally(t *testing.T) {
	home := shortHome(t)
	noDaemon(t)
	// policy is stored in update.json
	out, _ := capture(t, func() {
		if err := cmdUpdate([]string{"policy", "--mode", "auto", "--window", "02:00-05:00", "--min-interval", "30m"}); err != nil {
			t.Error(err)
		}
	})
	contains(t, out, "policy saved")
	b, err := os.ReadFile(home + "/update.json")
	if err != nil || !strings.Contains(string(b), `"mode": "auto"`) || !strings.Contains(string(b), "02:00-05:00") {
		t.Fatalf("update.json = %s (%v)", b, err)
	}
	out, _ = capture(t, func() { _ = cmdUpdate([]string{"policy"}) })
	contains(t, out, "mode: auto", "window: 02:00-05:00", "min_interval: 30m")
	for _, bad := range [][]string{{"policy", "--mode", "sometimes"}, {"policy", "--window", "25:00-26:00"}, {"policy", "--min-interval", "1s"}} {
		if err := cmdUpdate(bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	// the default is notify
	home2 := shortHome(t)
	_ = home2
	out, _ = capture(t, func() { _ = cmdUpdate([]string{"policy"}) })
	contains(t, out, "mode: notify")
	// status shows the dev build and cannot check or apply
	out, _ = capture(t, func() { _ = cmdUpdate([]string{"status"}) })
	contains(t, out, "development build", "mode:")
	if err := cmdUpdate([]string{"check"}); err == nil || !strings.Contains(err.Error(), "development build") {
		t.Fatalf("check on a dev build: %v", err)
	}
	if err := cmdUpdate([]string{"apply"}); err == nil {
		t.Fatal("apply on a dev build")
	}
	if err := cmdUpdate([]string{"rollback"}); err == nil {
		t.Fatal("rollback with nothing to roll back to")
	}
}

func TestDaemonCheckFlag(t *testing.T) {
	shortHome(t)
	if err := cmdDaemon([]string{"--check"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(common.LinkFile(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdDaemon([]string{"--check"}); err == nil {
		t.Fatal("broken link.json passed the self-test")
	}
}
