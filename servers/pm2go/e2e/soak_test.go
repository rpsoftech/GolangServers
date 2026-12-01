//go:build soak

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// producedLines counts the numbered lines the children wrote to their log
// files: the ground truth the hub's numbers are compared with.
func producedLines(n *node) int64 {
	infos, err := n.m.Describe("all")
	if err != nil {
		return 0
	}
	var total int64
	for _, p := range infos {
		for _, f := range []string{p.OutLog, p.ErrLog} {
			b, err := os.ReadFile(f)
			if err == nil {
				total += int64(bytes.Count(b, []byte("soak-")))
			}
		}
	}
	return total
}

// TestSoak runs many fake processes with chatty logs on many agents against
// one hub for SOAK_SECONDS and records hub-side CPU, heap, database growth
// and dropped log lines. Sizes: SOAK_AGENTS, SOAK_PROCS (per agent),
// SOAK_SECONDS, SOAK_PERIOD_MS (one line per process per period),
// SOAK_MAX_HEAP_MB (fail above this heap). SOAK_REPORT names a JSON file for
// the numbers; the table in docs/knowledge-base/pm2go-load.md comes from it.
func TestSoak(t *testing.T) {
	agents := envInt("SOAK_AGENTS", 4)
	procs := envInt("SOAK_PROCS", 8)
	dur := time.Duration(envInt("SOAK_SECONDS", 20)) * time.Second
	period := envInt("SOAK_PERIOD_MS", 20)
	maxHeap := float64(envInt("SOAK_MAX_HEAP_MB", 1024))

	t.Setenv("PMGO_HOME", scratchDir(t))
	tg := newFakeTelegram(t)
	h := newTestHub(t, tg)
	h.start()

	nodes := make([]*node, agents)
	for i := range nodes {
		nodes[i] = newNode(t, h.url(), h.cfg.AgentKey, fmt.Sprintf("soak-%03d", i))
		for p := 0; p < procs; p++ {
			nodes[i].start(t, fmt.Sprintf("app-%03d", p), "chatty", map[string]string{"E2E_PERIOD_MS": fmt.Sprint(period)})
		}
	}
	c, _ := adminClient(t, h)

	eventuallyFor(t, soakDeadline, "every agent online with every process", func() string {
		for _, n := range nodes {
			var v serverView
			if err := c.getJSON("/api/servers/"+n.name, &v); err != nil || !v.Online || v.Snapshot == nil {
				return n.name + " not online with a snapshot"
			}
			online := 0
			for _, p := range v.Snapshot.Processes {
				if p.Status == common.StatusOnline {
					online++
				}
			}
			if online < procs {
				return fmt.Sprintf("%s: %d of %d processes online", n.name, online, procs)
			}
		}
		return ""
	})

	startRows, _ := c.logStats()
	startSize := dirSize(h.home)
	cpu0, wall0 := cpuSeconds(), time.Now()
	maxSeen := heapMB()
	for end := time.Now().Add(dur); time.Now().Before(end); {
		time.Sleep(time.Second) // the soak itself: this is the load duration, not a wait for a condition
		if m := heapMB(); m > maxSeen {
			maxSeen = m
		}
	}
	cpu, wall := cpuSeconds()-cpu0, time.Since(wall0).Seconds()

	for _, n := range nodes {
		n.m.StopAll()
	}
	var produced int64
	for _, n := range nodes {
		produced += producedLines(n)
	}
	// Let the hub's queue drain: the counters stop changing.
	var st logStats
	last := int64(-1)
	eventuallyFor(t, soakDeadline, "the hub log queue to drain", func() string {
		var err error
		if st, err = c.logStats(); err != nil {
			return err.Error()
		}
		if v := st.Written + st.Dropped; v != last {
			last = v
			time.Sleep(time.Second)
			return "counters still moving"
		}
		return ""
	})
	endSize := dirSize(h.home)

	rep := map[string]any{
		"agents": agents, "procs_per_agent": procs, "seconds": dur.Seconds(), "line_period_ms": period,
		"lines_produced": produced, "hub_written": st.Written - startRows.Written, "hub_dropped": st.Dropped - startRows.Dropped, "hub_dropped_rate_limited": st.DropRate, "hub_dropped_queue_full": st.DropFull,
		"hub_rows": st.Rows, "log_db_bytes": st.FileBytes, "data_dir_growth_bytes": endSize - startSize,
		"cpu_seconds_hub_agents_daemons": cpu, "cpu_percent_of_one_core": 100 * cpu / wall, "max_heap_mb": maxSeen,
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	t.Logf("soak report:\n%s", b)
	if f := os.Getenv("SOAK_REPORT"); f != "" {
		if err := os.WriteFile(f, b, 0o644); err != nil {
			t.Error(err)
		}
	}

	if st.Written == 0 {
		t.Fatal("the hub stored no log lines")
	}
	// Dropping under load is allowed (rate limit and full queue, counted); losing
	// count is not: the hub cannot have stored more than the children wrote.
	if w := st.Written - startRows.Written; w > produced {
		t.Fatalf("hub stored %d lines but the children wrote only %d", w, produced)
	}
	if maxSeen > maxHeap {
		t.Fatalf("heap reached %.0f MB, limit %.0f MB", maxSeen, maxHeap)
	}
	if st.Rows <= 0 {
		t.Fatal("no log rows in the database")
	}
}
