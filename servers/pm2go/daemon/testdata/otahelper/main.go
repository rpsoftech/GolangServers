// otahelper stands in for a pm2go binary in the update tests. It is built
// several times with different -X settings:
//
//	version  what `version --json` prints
//	mode     ok, selftestfail (daemon --check fails), badversion (reports another
//	         version), crash (the daemon exits right after the start-up check)
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

var (
	version = "1"
	mode    = "ok"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "version" {
		v := version
		if mode == "badversion" {
			v = "999"
		}
		b, _ := json.Marshal(map[string]string{"version": v})
		fmt.Println(string(b))
		return
	}
	if len(args) > 1 && args[0] == "daemon" && args[1] == "--check" {
		if mode == "selftestfail" {
			fmt.Fprintln(os.Stderr, "self-test failed on purpose")
			os.Exit(1)
		}
		if err := daemon.SelfCheck(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 && args[0] == "daemon" {
		u := daemon.NewUpdater(daemon.UpdaterDeps{Version: version, CommitDelay: time.Millisecond})
		restart, err := u.Recover()
		if err != nil {
			fmt.Fprintln(os.Stderr, "recover:", err)
		}
		if restart {
			if err := u.ExecInstalled(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
		if mode == "crash" {
			os.Exit(2)
		}
		// A healthy start: mark a marker file and pass the health gate.
		_ = os.WriteFile(common.Home()+"/started-"+version, []byte(strconv.Itoa(os.Getpid())), 0o644)
		u.MarkLoaded()
		time.Sleep(5 * time.Millisecond)
		u.EvaluateGate()
		return
	}
	fmt.Fprintln(os.Stderr, "otahelper: unsupported arguments", args)
	os.Exit(64)
}
