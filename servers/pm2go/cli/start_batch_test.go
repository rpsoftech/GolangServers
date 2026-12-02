package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// fiveApps writes a file with five apps and three different problems.
func fiveApps(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "eco.json")
	body := `{"apps":[
	  {"name":"one","script":"ok.sh"},
	  {"name":"two","script":"ok.sh","cron_restart":"nonsense"},
	  {"name":"three","script":"ok.sh","instances":-1},
	  {"name":"four","script":"ok.sh"},
	  {"name":"five","script":"missing.sh"}
	]}`
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestDryRunPrintsEveryProblemAndStartsNothing(t *testing.T) {
	f := useFake(t, func(common.Request) common.Response { return okData(nil) })
	file := fiveApps(t)
	var err error
	capture(t, func() { err = cmdStart([]string{file, "--dry-run"}) })
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{`app "two"`, "cron_restart", `app "three"`, "instances", `app "five"`, "script", "eco.json"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
	if m := f.methods(); len(m) != 0 {
		t.Fatalf("daemon was called: %v", m)
	}
}

func TestStartRefusesWholeFileWhenOneAppIsInvalid(t *testing.T) {
	f := useFake(t, func(common.Request) common.Response { return okData(nil) })
	var err error
	capture(t, func() { err = cmdStart([]string{fiveApps(t)}) })
	if err == nil || !strings.Contains(err.Error(), `app "five"`) {
		t.Fatalf("err = %v", err)
	}
	if m := f.methods(); len(m) != 0 {
		t.Fatalf("daemon was called: %v", m)
	}
}

func TestDryRunValidFilePrintsPlan(t *testing.T) {
	f := useFake(t, func(common.Request) common.Response { return okData(nil) })
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ok.sh"), nil, 0o755)
	file := filepath.Join(dir, "eco.json")
	os.WriteFile(file, []byte(`{"apps":[{"name":"web","script":"ok.sh","instances":3,"listen":":18080"},{"name":"job","script":"ok.sh"}]}`), 0o644)
	var err error
	out, _ := capture(t, func() { err = cmdStart([]string{file, "--dry-run"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"would start 2 app(s)", "web", "instances=3", "listen=:18080", "job", "instances=1", "listen=-"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if m := f.methods(); len(m) != 0 {
		t.Fatalf("daemon was called: %v", m)
	}
}

func TestStartSendsOneBatch(t *testing.T) {
	f := useFake(t, func(r common.Request) common.Response {
		if r.Method == common.MethodList {
			return okData([]common.ProcessInfo{})
		}
		return okData([]common.ProcessInfo{})
	})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ok.sh"), nil, 0o755)
	file := filepath.Join(dir, "eco.json")
	os.WriteFile(file, []byte(`{"apps":[{"name":"a","script":"ok.sh"},{"name":"b","script":"ok.sh"}]}`), 0o644)
	var err error
	capture(t, func() { err = cmdStart([]string{file}) })
	if err != nil {
		t.Fatal(err)
	}
	m := f.methods()
	if len(m) == 0 || m[0] != common.MethodStartBatch {
		t.Fatalf("methods = %v, want start_batch first", m)
	}
}

func TestStrictTurnsUnknownKeyIntoError(t *testing.T) {
	useFake(t, func(common.Request) common.Response { return okData(nil) })
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ok.sh"), nil, 0o755)
	file := filepath.Join(dir, "eco.json")
	os.WriteFile(file, []byte(`{"apps":[{"name":"a","script":"ok.sh","instanses":2}]}`), 0o644)
	var err error
	_, stderr := capture(t, func() { err = cmdStart([]string{file, "--dry-run"}) })
	if err != nil || !strings.Contains(stderr, "instanses") {
		t.Fatalf("without --strict: err=%v stderr=%q", err, stderr)
	}
	capture(t, func() { err = cmdStart([]string{file, "--dry-run", "--strict"}) })
	if err == nil || !strings.Contains(err.Error(), "instanses") {
		t.Fatalf("with --strict: err=%v", err)
	}
}
