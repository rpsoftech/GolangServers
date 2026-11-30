//go:build linux

package daemon

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// TestRealCgroupOOMKill runs a memory hog inside a real cgroup v2 limit and
// expects the kernel to kill it and the daemon to report the hit. It moves the
// test process into a leaf of its own cgroup, so it only runs when asked for
// with PM2GO_TEST_CGROUP=1 on a host where the user may write its cgroup
// (a root shell, or a systemd scope started with Delegate=yes). It skips when
// cgroup v2 is not usable.
func TestRealCgroupOOMKill(t *testing.T) {
	if os.Getenv("PM2GO_TEST_CGROUP") != "1" {
		t.Skip("set PM2GO_TEST_CGROUP=1 on a host with a writable cgroup v2 to run this test")
	}
	old := cgEnv
	cgEnv = defaultCgroupEnv()
	t.Cleanup(func() { cgEnv = old })
	probe := common.AppConfig{Name: "probe", Script: "x", MemoryLimit: "32M"}
	if err := cgroupPrecheck(probe); err != nil {
		t.Skip("cgroup v2 not usable here: ", err)
	}
	m := testManager(t)
	var mu sync.Mutex
	var reasons []string
	m.SetHooks(func(e common.Event) {
		if e.Type == "limit" {
			mu.Lock()
			reasons = append(reasons, e.Reason)
			mu.Unlock()
		}
	}, func(common.LogLine) {})
	no := false
	cfg := shell(t, "hog", "tail /dev/zero") // one endless line: tail keeps all of it in memory
	cfg.MemoryLimit = "32M"
	cfg.Autorestart = &no
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		if strings.Contains(err.Error(), "cgroup") {
			t.Skip("cannot use cgroups here: ", err)
		}
		t.Fatal(err)
	}
	eventually(t, 2*time.Minute, "app killed by the limit", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, r := range reasons {
			if r == "oom_kill" {
				return true
			}
		}
		return false
	})
	waitFor(t, m, "hog", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if l := m.List()[0].Limits; l == nil || l.OOMKills < 1 {
		t.Fatalf("limits = %+v", l)
	}
}
