package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

const updateUsage = `usage: pm2go update <command>

  check [--channel C]                 ask the release source for the newest version
  apply [--channel C] [--version N] [--force]
                                      install the newest signed release and restart the daemon
                                      (applications keep running)
  rollback                            go back to the previous version (pm2go.prev)
  status [--json]                     version, channel, policy, last result
  policy [--mode off|notify|auto] [--channel C] [--window HH:MM-HH:MM] [--min-interval 1h]
                                      show or change ~/.pm2go/update.json

Channels: PRODUCTION, STAGING, DEVELOP. There is no way to name a URL or a file:
the release source is configured on the host (update.json).
`

// updateCall runs one update operation: through the daemon when it runs, in
// this process otherwise. A local install cannot restart a daemon that is not
// there; it takes effect when the daemon starts.
func updateCall(method string, p common.UpdateParams) (common.UpdateStatus, bool, error) {
	var st common.UpdateStatus
	if conn, err := connect(false); err == nil {
		defer conn.Close()
		err := roundTrip(conn, method, p, &st)
		return st, true, err
	}
	u := daemon.NewUpdater(daemon.UpdaterDeps{Version: Version})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	var err error
	switch method {
	case common.MethodUpdateStatus:
		st = u.Status()
	case common.MethodUpdateCheck:
		st, err = u.Check(ctx, p.Channel)
	case common.MethodUpdateApply:
		err = u.Apply(ctx, p)
		st = u.Status()
	case common.MethodUpdateRollback:
		err = u.Rollback(ctx, false)
		st = u.Status()
	case common.MethodUpdatePolicy:
		if p.Policy == nil {
			return st, false, errors.New("policy is required")
		}
		st, err = u.SetPolicy(*p.Policy)
	}
	return st, false, err
}

func cmdUpdate(args []string) error {
	if len(args) == 0 {
		fmt.Print(updateUsage)
		return nil
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("update "+sub, flag.ContinueOnError)
	channel := fs.String("channel", "", "release channel")
	version := fs.Int("version", 0, "version to install (must be the newest on the channel)")
	force := fs.Bool("force", false, "allow an equal or lower version or another channel")
	asJSON := fs.Bool("json", false, "print JSON")
	mode := fs.String("mode", "", "off, notify or auto")
	window := fs.String("window", "", "auto-update window, local time, HH:MM-HH:MM")
	interval := fs.String("min-interval", "", "minimum time between checks, e.g. 1h")
	if _, _, err := parseInterspersed(fs, rest); err != nil {
		return err
	}
	if *channel != "" && !common.ValidChannel(*channel) {
		return fmt.Errorf("channel must be one of %s", strings.Join(common.UpdateChannels, ", "))
	}
	p := common.UpdateParams{Channel: *channel, Version: *version, Force: *force}
	switch sub {
	case "check":
		st, _, err := updateCall(common.MethodUpdateCheck, p)
		if err != nil {
			return err
		}
		printUpdateStatus(st, *asJSON)
		if st.Available {
			fmt.Printf("\nversion %d is available: run `pm2go update apply`\n", st.Latest)
		} else if !*asJSON {
			fmt.Println("\nup to date")
		}
	case "apply":
		before := Version
		st, viaDaemon, err := updateCall(common.MethodUpdateApply, p)
		if err != nil {
			return err
		}
		if viaDaemon {
			fmt.Printf("update installed (was %s), the daemon is restarting; applications keep running\n", before)
		} else {
			fmt.Printf("update installed (was %s); the daemon is not running, the new version starts with it\n", before)
		}
		_ = st
	case "rollback":
		_, viaDaemon, err := updateCall(common.MethodUpdateRollback, p)
		if err != nil {
			return err
		}
		if viaDaemon {
			fmt.Println("previous version restored, the daemon is restarting; applications keep running")
		} else {
			fmt.Println("previous version restored; it starts with the daemon")
		}
	case "status":
		st, _, err := updateCall(common.MethodUpdateStatus, p)
		if err != nil {
			return err
		}
		printUpdateStatus(st, *asJSON)
	case "policy":
		cfg, _ := daemon.LoadUpdateConfig()
		if *mode == "" && *window == "" && *interval == "" && *channel == "" && !flagSet(fs, "window") {
			fmt.Printf("mode: %s\nchannel: %s\nwindow: %s\nmin_interval: %s\nfile: %s\n",
				cfg.Mode, orNone(cfg.Channel), orNone(cfg.Window), cfg.Interval(), common.UpdateConfigFile())
			return nil
		}
		pol := cfg.UpdatePolicy
		if *mode != "" {
			pol.Mode = *mode
		}
		if *channel != "" {
			pol.Channel = *channel
		}
		if flagSet(fs, "window") {
			pol.Window = *window
		}
		if *interval != "" {
			pol.MinInterval = *interval
		}
		if _, _, err := updateCall(common.MethodUpdatePolicy, common.UpdateParams{Policy: &pol}); err != nil {
			return err
		}
		fmt.Println("policy saved")
	default:
		fmt.Fprint(os.Stderr, updateUsage)
		return fmt.Errorf("unknown update command %q", sub)
	}
	return nil
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func printUpdateStatus(st common.UpdateStatus, asJSON bool) {
	if asJSON {
		printJSON(st)
		return
	}
	ch := st.Channel
	if !st.Published {
		ch = "none (development build, never updates itself)"
	}
	fmt.Printf("version:  %s (%s/%s)\nchannel:  %s\nmode:     %s\n", st.Version, st.OS, st.Arch, orNone(ch), st.Mode)
	if st.Window != "" {
		fmt.Println("window:  ", st.Window)
	}
	fmt.Println("state:   ", st.State)
	if st.Error != "" {
		fmt.Println("error:   ", st.Error)
	}
	if st.CheckError != "" {
		fmt.Println("last check failed:", st.CheckError)
	}
	if st.Latest > 0 {
		checked := ""
		if st.CheckedAt > 0 {
			checked = " (checked " + time.UnixMilli(st.CheckedAt).Format(time.DateTime) + ")"
		}
		fmt.Printf("newest:   %d%s\n", st.Latest, checked)
	}
	if st.Pending {
		fmt.Printf("pending:  update from %s is not confirmed yet\n", st.From)
	}
	fmt.Printf("rollback: %v   binary writable: %v\n", yesNo(st.CanRollback), yesNo(st.Writable))
	for _, h := range st.History {
		res := "ok"
		if !h.OK {
			res = "failed: " + h.Error
		}
		fmt.Printf("  %s %-13s %s -> %s %s\n", time.UnixMilli(h.TS).Format(time.DateTime), h.Action, orNone(h.From), orNone(h.To), res)
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func printJSON(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}
