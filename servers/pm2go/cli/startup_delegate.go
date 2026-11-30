package cli

import (
	"encoding/json"
	"os"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Units get Delegate=yes only when the daemon needs a cgroup subtree of its
// own: an app with memory_limit, cpu_limit or pids_limit is saved in the dump
// file, or the operator passes --delegate. Without limits the unit is the same
// as before. See docs/knowledge-base/pm2go-cgroups.md.

// stripDelegateFlag removes --delegate from args.
func stripDelegateFlag(args []string) ([]string, bool) {
	var rest []string
	found := false
	for _, a := range args {
		if a == "--delegate" {
			found = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, found
}

// dumpHasLimits reports whether the saved apps use cgroup limits.
func dumpHasLimits() bool {
	b, err := os.ReadFile(common.DumpFile())
	if err != nil {
		return false
	}
	var cfgs []common.AppConfig
	if json.Unmarshal(b, &cfgs) != nil {
		return false
	}
	for _, c := range cfgs {
		if c.HasLimits() {
			return true
		}
	}
	return false
}

// needDelegate decides the Delegate= line for a new unit. Only the daemon
// supervises apps, so only its unit can need it.
func needDelegate(kind string, forced bool) bool {
	return kind == "daemon" && (forced || dumpHasLimits())
}

// delegateLine is the unit line, or nothing.
func delegateLine(delegate bool) string {
	if !delegate {
		return ""
	}
	return "Delegate=yes\n"
}
