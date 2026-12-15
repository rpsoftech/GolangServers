//go:build !windows

package daemon

import (
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestReadyConditionWaitsForReadiness(t *testing.T) {
	m := testManager(t)
	// wait_ready: the app stays "launching" until it writes to the readiness pipe
	db := shell(t, "db", `sleep 1; eval "echo ready >&$PMGO_READY_FD"; exec sleep 600`)
	db.WaitReady, db.ListenTimeoutMs = true, 600_000
	start(t, m, db)
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", common.DepReady, 0, "")))
	untilInfo(t, m, "web", "web online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if d := info(t, m, "db"); d.Status != common.StatusOnline {
		t.Fatalf("db status %s when web came up", d.Status)
	}
}
