package daemon

import (
	"os"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestRenderEnvMasksAndSorts(t *testing.T) {
	env := []string{"B=2", "API_TOKEN=abc", "A=1", "B=3", "db_password=pw", "NOVALUE", "MY_KEY=k", "SECRET_X=s"}
	got := renderEnv(env, false)
	want := "A=1,API_TOKEN=********,B=3,MY_KEY=********,SECRET_X=********,db_password=********"
	if strings.Join(got, ",") != want {
		t.Fatalf("masked: %v", got)
	}
	got = renderEnv(env, true)
	if !strings.Contains(strings.Join(got, ","), "API_TOKEN=abc") || !strings.Contains(strings.Join(got, ","), "db_password=pw") {
		t.Fatalf("shown: %v", got)
	}
}

func TestResetZeroesCounters(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "crash", "exit 3")
	cfg.MaxRestarts = 3
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "crash", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored && i.Unstable == 3 })
	infos, err := m.Reset("crash")
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].Restarts != 0 || infos[0].Unstable != 0 {
		t.Fatalf("after reset: %+v", infos)
	}
	if i, _ := m.Describe("crash"); i[0].Restarts != 0 || i[0].Unstable != 0 {
		t.Fatalf("describe after reset: %+v", i[0])
	}
	if _, err := m.Reset("ghost"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown target: %v", err)
	}
	if infos, err := m.Reset("all"); err != nil || len(infos) != 1 {
		t.Fatalf("all: %v %v", infos, err)
	}
}

func TestEnvMergesAndMasks(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "envapp", "sleep 300")
	cfg.Namespace = "ns"
	cfg.Env = map[string]string{"DB_PASSWORD": "hunter2", "PLAIN": "yes", "OVERRIDE": "cfg"}
	cli := []string{"PATH=" + os.Getenv("PATH"), "API_TOKEN=tok", "OVERRIDE=cli"}
	if _, err := m.Start(common.StartParams{Config: cfg, CLIEnv: cli}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Env("envapp", false)
	if err != nil || len(res) != 1 {
		t.Fatalf("%v %v", res, err)
	}
	all := strings.Join(res[0].Env, "\n")
	for _, w := range []string{"DB_PASSWORD=********", "API_TOKEN=********", "PLAIN=yes", "OVERRIDE=cfg", "PMGO_NAME=envapp", "PMGO_ID=0", "PMGO_INSTANCE_ID=0", "PMGO_NAMESPACE=ns"} {
		if !strings.Contains(all, w) {
			t.Errorf("missing %q in\n%s", w, all)
		}
	}
	if strings.Contains(all, "hunter2") || strings.Contains(all, "API_TOKEN=tok") {
		t.Errorf("secret leaked:\n%s", all)
	}
	res, _ = m.Env("ns", true)
	if all = strings.Join(res[0].Env, "\n"); !strings.Contains(all, "DB_PASSWORD=hunter2") || !strings.Contains(all, "API_TOKEN=tok") {
		t.Errorf("show secrets:\n%s", all)
	}
	if _, err := m.Env("ghost", false); err == nil {
		t.Error("unknown target")
	}
}
