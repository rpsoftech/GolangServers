package daemon

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func sleeper(t *testing.T, name string) common.AppConfig {
	return shell(t, name, "exec sleep 600")
}

// unspawnable cannot start: the interpreter does not exist.
func unspawnable(t *testing.T, name string) common.AppConfig {
	c := shell(t, name, "")
	c.Interpreter = "/nonexistent/interpreter"
	c.Args = nil
	return c
}

func names(m *Manager) map[string]bool {
	out := map[string]bool{}
	for _, i := range m.List() {
		out[i.Name] = true
	}
	return out
}

func TestStartBatchRollsBackWhenAnAppDoesNotSpawn(t *testing.T) {
	m := testManager(t)
	start(t, m, sleeper(t, "bystander"))
	oldInfo := untilInfo(t, m, "bystander", "online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	old := sleeper(t, "existing")
	old.Namespace = "before"
	start(t, m, old)
	existingPID := untilInfo(t, m, "existing", "online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline }).PID

	updated := old
	updated.Namespace = "after"
	_, err := m.StartBatch(common.StartBatchParams{Configs: []common.AppConfig{
		sleeper(t, "first"), updated, sleeper(t, "second"), unspawnable(t, "broken"), sleeper(t, "never"),
	}})
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{`"broken"`, "rolled back", "first", "second", "existing"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	got := names(m)
	for _, gone := range []string{"first", "second", "broken", "never"} {
		if got[gone] {
			t.Errorf("%s is still known after rollback", gone)
		}
	}
	if !got["bystander"] || !got["existing"] {
		t.Fatalf("lost an app that existed before: %v", got)
	}
	if i := info(t, m, "bystander"); i.PID != oldInfo.PID {
		t.Errorf("bystander restarted: pid %d -> %d", oldInfo.PID, i.PID)
	}
	e := untilInfo(t, m, "existing", "online again", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if e.Config.Namespace != "before" {
		t.Errorf("existing app config = %q, want the old config back", e.Config.Namespace)
	}
	_ = existingPID
}

func TestStartBatchValidatesAllBeforeStartingAny(t *testing.T) {
	m := testManager(t)
	bad1 := sleeper(t, "bad1")
	bad1.CronRestart = "nonsense"
	bad2 := sleeper(t, "bad2")
	bad2.Instances = -3
	_, err := m.StartBatch(common.StartBatchParams{Configs: []common.AppConfig{sleeper(t, "good"), bad1, bad2}})
	ve, ok := err.(*common.ValidationError)
	if !ok {
		t.Fatalf("err = %v, want a ValidationError", err)
	}
	if len(ve.Problems) != 2 {
		t.Fatalf("problems = %v", ve.Problems)
	}
	if len(m.List()) != 0 {
		t.Fatalf("a process exists after a failed validation: %v", names(m))
	}
}

func TestStartBatchStartsEverythingWhenValid(t *testing.T) {
	m := testManager(t)
	db := sleeper(t, "db")
	web := withDeps(sleeper(t, "web"), dep("db", "", 0, ""))
	infos, err := m.StartBatch(common.StartBatchParams{Configs: []common.AppConfig{web, db}})
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || infos[0].Name != "db" {
		t.Fatalf("infos = %+v, want db first", infos)
	}
	untilInfo(t, m, "web", "online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
}

func TestResurrectReportsCorruptEntryAndStartsTheRest(t *testing.T) {
	m := testManager(t)
	enc := func(c common.AppConfig) string {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	dump := "[" + enc(sleeper(t, "one")) + `,
	  {"name":"broken","script":"sh","instances":"many"},
	  {"name":"neg","script":"sh","instances":-2},
	  ` + enc(sleeper(t, "two")) + "]"
	if err := os.MkdirAll(common.Home(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(common.DumpFile(), []byte(dump), 0o600); err != nil {
		t.Fatal(err)
	}
	infos, problems, err := m.ResurrectReport()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 {
		t.Fatalf("started %d, want 2", len(infos))
	}
	if len(problems) != 2 || !strings.Contains(problems[0], "entry 2 (broken)") || !strings.Contains(problems[1], "entry 3 (neg)") {
		t.Fatalf("problems = %v", problems)
	}
}
