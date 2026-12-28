package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/agent"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
	"github.com/rpsoftech/golang-servers/servers/pm2go/hub"
)

const usage = `pm2go - process manager

Usage: pm2go <command> [args]

  start <script|command|ecosystem.json|.yaml|.yml> [flags] [-- args...]
  stop|restart|reload|delete <id|name|namespace|all>
  reset <id|name|namespace|all>   zero the restart counters
  scale <name> <count>    change instance count
  sendSignal <SIGNAL> <id|name>   send a signal (HUP, USR1, TERM, 10, ...) to the process
  env <id|name> [--show-secrets]  print the environment of a process (secrets masked)
  trigger <app> <action> [json args] [--instance N]   call an SDK action
  ecosystem|init [--yaml] [--force]   write a sample ecosystem.json or ecosystem.yaml
  serve <dir> [port] [--spa] [--name N] [--host ADDR]   serve a static directory as an app
  report [--lines N]      diagnostics for bug reports (no secrets)
  credential set|list|verify|rm <account>   passwords of the accounts apps run as (--run-as, Windows)
  link --hub URL (--key-file FILE | --key-stdin) [--name MACHINE] [--hub-ca FILE]   connect this host to a hub (--key KEY works but shows in ps)
  unlink                  disconnect from the hub
  hub [--listen :8080]    run the web dashboard server (--check-config, --log-level, --log-format; hub test-alert)
  startup [daemon|hub] [--user [--enable-linger]] [--delegate]   install a systemd unit (root, or --user without root); --delegate adds Delegate=yes for cgroup limits
  startup status [--user]  show unit state and recent journal lines
  unstartup [daemon|hub] [--user]   remove the systemd unit
  list | ls | status      list processes
  jlist                   list processes as JSON
  describe <id|name>      show process details
  monit                   live terminal dashboard (needs a TTY)
  logs [name] [--lines N] [--nostream] [--out|--err]
  flush [name|all]        truncate logs
  save                    write process list to dump file
  resurrect               start processes from dump file
  deploy [-f FILE] <env> setup|update|revert [n]|curr|prev|list|exec "cmd" [--dry-run] [--serial] [--fail-fast]
  version [--json]        version, channel, os/arch
  update check|apply|rollback|status|policy   over-the-air updates (pm2go update for help)
  ping                    check the daemon
  kill                    stop all processes and the daemon

start flags:
  --name, --cwd, --interpreter, --namespace, --env KEY=VAL (repeatable),
  --no-autorestart, --max-restarts N, --min-uptime MS, --restart-delay MS,
  --exp-backoff-restart-delay MS, --kill-timeout MS, --stop-command CMD, --run-as ACCOUNT (Windows), --user-session ACCOUNT|* (Windows), --only a,b (ecosystem),
  --env-profile NAME (ecosystem env_<NAME>), --instances N, --watch,
  --ignore-watch a,b, --cron-restart "0 4 * * *", --max-memory-restart MB,
  --log-max-size MB (-1 off), --log-retain N, --stop-exit-codes 0,2,
  --listen ":8080"|unix:/path (shared socket), --wait-ready, --listen-timeout MS
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// parseInterspersed lets flags appear before or after positional args.
// Everything after a literal "--" is returned untouched as rest.
func parseInterspersed(fs *flag.FlagSet, args []string) (pos, rest []string, err error) {
	for i, a := range args {
		if a == "--" {
			args, rest = args[:i], args[i+1:]
			break
		}
	}
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return pos, rest, nil
}

// Main runs the CLI and returns the exit code.
func Main(args []string) int {
	if len(args) == 0 {
		fmt.Print(usageText())
		return 0
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "daemon":
		err = cmdDaemon(rest)
	case "credential", "credentials":
		err = cmdCredential(rest)
	case "hub":
		hub.Version = Version
		err = hub.Run(rest)
	case "reload":
		err = cmdTarget("reload", rest)
	case "scale":
		err = cmdScale(rest)
	case "link":
		err = cmdLink(rest)
	case "unlink":
		err = cmdUnlink()
	case "startup":
		err = cmdStartup(rest, true)
	case "unstartup":
		err = cmdStartup(rest, false)
	case "start":
		err = cmdStart(rest)
	case "stop", "restart", "delete", "reset":
		err = cmdTarget(cmd, rest)
	case "ecosystem", "init":
		err = cmdEcosystem(rest)
	case "sendSignal", "sendsignal":
		err = cmdSendSignal(rest)
	case "env":
		err = cmdEnv(rest)
	case "report":
		err = cmdReport(rest)
	case "serve":
		err = cmdServe(rest)
	case hiddenCtrlBreakCmd:
		err = cmdCtrlBreak(rest)
	case hiddenServeCmd:
		err = cmdServeRun(rest)
	case "trigger":
		err = cmdTrigger(rest)
	case "list", "ls", "status":
		err = cmdList(false)
	case "jlist":
		err = cmdList(true)
	case "describe", "show":
		err = cmdDescribe(rest)
	case "monit":
		err = cmdMonit(rest)
	case "logs":
		err = cmdLogs(rest)
	case "flush":
		err = cmdFlush(rest)
	case "save":
		var r map[string]int
		if err = call(common.MethodSave, nil, &r); err == nil {
			fmt.Printf("saved %d process(es) to %s\n", r["saved"], common.DumpFile())
		}
	case "resurrect":
		var infos []common.ProcessInfo
		if _, err = callWarn(common.MethodResurrect, nil, &infos); err == nil {
			printTable(os.Stdout, infos)
		}
	case "deploy":
		err = cmdDeploy(rest)
	case "version", "--version", "-v":
		err = cmdVersion(rest)
	case "update":
		err = cmdUpdate(rest)
	case "ping":
		var r map[string]int
		if err = call(common.MethodPing, nil, &r); err == nil {
			fmt.Printf("daemon online, pid %d\n", r["pid"])
		}
	case "kill":
		err = cmdKill()
	case "help", "-h", "--help":
		fmt.Print(usageText())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usageText())
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

// startOpts holds the parsed values of the start flags.
type startOpts struct {
	name, cwd, interp, ns              string
	noAuto, watch                      bool
	maxR, minUp, delay, backoff, killT int
	only, profile                      string
	instances                          int
	ignoreWatch, cronR                 string
	maxMem, logMax, logRetain          int
	stopCodes                          string
	listen                             string
	waitReady                          bool
	listenTimeout                      int
	envs                               multi
	uid, gid, logDateFormat            string
	envFiles                           multi
	mergeLogs, timeStamps              bool
	dryRun, strict                     bool
	monitorOnly                        bool
	mExe, mPath, mCmd, mPid, mSvc      string
	stopCmd                            string
	runAs                              string
	userSession                        string
}

// newStartFlagSet declares the start flags and returns the values they fill.
func newStartFlagSet() (*flag.FlagSet, *startOpts) {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	o := &startOpts{}
	fs.StringVar(&o.name, "name", "", "process name")
	fs.StringVar(&o.cwd, "cwd", "", "working directory")
	fs.StringVar(&o.interp, "interpreter", "", "interpreter binary")
	fs.StringVar(&o.ns, "namespace", "", "namespace")
	fs.BoolVar(&o.noAuto, "no-autorestart", false, "disable auto restart")
	fs.IntVar(&o.maxR, "max-restarts", 0, "max consecutive unstable restarts")
	fs.IntVar(&o.minUp, "min-uptime", 0, "ms a run must last to count as stable")
	fs.IntVar(&o.delay, "restart-delay", 0, "ms between restarts")
	fs.IntVar(&o.backoff, "exp-backoff-restart-delay", 0, "base ms for exponential backoff")
	fs.IntVar(&o.killT, "kill-timeout", 0, "ms before SIGKILL")
	fs.StringVar(&o.stopCmd, "stop-command", "", "command that stops the app (run first, signal and kill follow after kill-timeout)")
	fs.StringVar(&o.userSession, "user-session", "", `Windows: run on the desktop of this logged-in user (account name, or "*" for any); no password needed`)
	fs.StringVar(&o.runAs, "run-as", "", `Windows account the app runs as (DOMAIN\user, .\user or user@domain); its password: pm2go credential set`)
	fs.StringVar(&o.only, "only", "", "comma separated app names (ecosystem)")
	fs.StringVar(&o.profile, "env-profile", "", "ecosystem env_<name> block")
	fs.IntVar(&o.instances, "instances", 0, "number of instances")
	fs.BoolVar(&o.watch, "watch", false, "restart on file change")
	fs.StringVar(&o.ignoreWatch, "ignore-watch", "", "comma separated ignore patterns")
	fs.StringVar(&o.cronR, "cron-restart", "", "cron spec for periodic restart")
	fs.IntVar(&o.maxMem, "max-memory-restart", 0, "restart above this many MB")
	fs.IntVar(&o.logMax, "log-max-size", 0, "rotate logs at this many MB (-1 off)")
	fs.IntVar(&o.logRetain, "log-retain", 0, "rotated log files to keep")
	fs.StringVar(&o.stopCodes, "stop-exit-codes", "", "exit codes that do not restart")
	fs.StringVar(&o.listen, "listen", "", "shared listening socket passed to every instance")
	fs.BoolVar(&o.waitReady, "wait-ready", false, "wait for the app to signal ready")
	fs.IntVar(&o.listenTimeout, "listen-timeout", 0, "ms to wait for ready (default 8000)")
	fs.Var(&o.envs, "env", "KEY=VAL (repeatable)")
	fs.StringVar(&o.uid, "uid", "", "run as this user (name or number, needs a root daemon, Linux)")
	fs.StringVar(&o.gid, "gid", "", "run with this group (name or number)")
	fs.Var(&o.envFiles, "env-file", ".env file read at every start (repeatable)")
	fs.BoolVar(&o.mergeLogs, "merge-logs", false, "all instances write to one out and one error log file")
	fs.BoolVar(&o.timeStamps, "time", false, "stamp log lines shown by logs and the dashboard")
	fs.StringVar(&o.logDateFormat, "log-date-format", "", "Go time layout of the stamp (implies --time)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "validate and print what would start, start nothing")
	fs.BoolVar(&o.monitorOnly, "monitor-only", false, "only watch a process that something else started (needs a --match-* flag, no script)")
	fs.StringVar(&o.mExe, "match-exe", "", "monitor-only: executable file name, for example app.exe")
	fs.StringVar(&o.mPath, "match-path", "", "monitor-only: full path of the executable")
	fs.StringVar(&o.mCmd, "match-cmdline", "", "monitor-only: regular expression searched in the command line")
	fs.StringVar(&o.mPid, "match-pid-file", "", "monitor-only: file that holds the pid")
	fs.StringVar(&o.mSvc, "monitor-service", "", "watch a Windows service (read only)")
	fs.BoolVar(&o.strict, "strict", false, "treat warnings (unknown keys, unknown depends_on apps) as errors")
	return fs, o
}

// resolveStartTargets turns the start target into the app configs to start:
// every app of an ecosystem file (filtered by --only) or one command.
func resolveStartTargets(o *startOpts, target string, scriptArgs []string) ([]common.AppConfig, error) {
	if !common.IsEcosystemFile(target) {
		c, err := buildStartConfig(o, target, scriptArgs)
		if err != nil {
			return nil, err
		}
		if err := checkSingle(o, c); err != nil {
			return nil, err
		}
		return []common.AppConfig{c}, nil
	}
	all, err := loadCheckedEcosystem(o, target)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, n := range strings.Split(o.only, ",") {
		if n = strings.TrimSpace(n); n != "" {
			want[n] = true
		}
	}
	var cfgs []common.AppConfig
	for _, c := range all {
		if len(want) == 0 || want[c.Name] {
			cfgs = append(cfgs, c)
		}
	}
	if len(cfgs) == 0 {
		return nil, errors.New("no app matches --only")
	}
	return common.StartOrder(cfgs) // dependencies first (depends_on); a cycle is an error
}

// buildStartConfig builds the config of one command from the start flags.
func buildStartConfig(o *startOpts, target string, scriptArgs []string) (common.AppConfig, error) {
	var err error
	c := common.AppConfig{
		Name: o.name, Script: target, Args: scriptArgs, Cwd: o.cwd, Interpreter: o.interp,
		Namespace: o.ns, MaxRestarts: o.maxR, MinUptimeMs: o.minUp, RestartDelayMs: o.delay,
		ExpBackoffRestartDelayMs: o.backoff, KillTimeoutMs: o.killT,
	}
	if c.Name == "" {
		c.Name = common.DefaultName(target)
	}
	if o.monitorOnly || o.mSvc != "" {
		c.MonitorOnly, c.MonitorService = o.monitorOnly, o.mSvc
		if m := (common.MonitorMatch{Exe: o.mExe, Path: o.mPath, Cmdline: o.mCmd, PidFile: o.mPid}); !m.Empty() {
			c.Match = &m
		}
		if c.Name == "" {
			c.Name = common.DefaultName(o.mExe)
		}
		if c.Name == "" {
			c.Name = o.mSvc
		}
	}
	if c.Cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return c, err
		}
		c.Cwd = wd
	} else if c.Cwd, err = filepath.Abs(c.Cwd); err != nil {
		return c, err
	}
	c.Instances, c.Watch, c.CronRestart = o.instances, o.watch, o.cronR
	c.MaxMemoryRestartMB, c.LogMaxSizeMB, c.LogRetain = o.maxMem, o.logMax, o.logRetain
	c.Listen, c.WaitReady, c.ListenTimeoutMs = o.listen, o.waitReady, o.listenTimeout
	for _, x := range strings.Split(o.ignoreWatch, ",") {
		if x = strings.TrimSpace(x); x != "" {
			c.IgnoreWatch = append(c.IgnoreWatch, x)
		}
	}
	for _, x := range strings.Split(o.stopCodes, ",") {
		if x = strings.TrimSpace(x); x != "" {
			n, err := strconv.Atoi(x)
			if err != nil {
				return c, fmt.Errorf("bad --stop-exit-codes value %q", x)
			}
			c.StopExitCodes = append(c.StopExitCodes, n)
		}
	}
	c.UID, c.GID = common.IDRef(strings.TrimSpace(o.uid)), common.IDRef(strings.TrimSpace(o.gid))
	c.StopCommand = strings.TrimSpace(o.stopCmd)
	c.RunAs = strings.TrimSpace(o.runAs)
	c.UserSession = strings.TrimSpace(o.userSession)
	c.MergeLogs, c.Time, c.LogDateFormat = o.mergeLogs, o.timeStamps, o.logDateFormat
	for _, f := range o.envFiles { // stored absolute: the daemon resolves relative paths against cwd, the user typed them against the shell's
		abs, err := filepath.Abs(f)
		if err != nil {
			return c, err
		}
		c.EnvFile = append(c.EnvFile, abs)
	}
	if o.noAuto {
		f := false
		c.Autorestart = &f
	}
	if len(o.envs) > 0 {
		c.Env = map[string]string{}
		for _, kv := range o.envs {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return c, fmt.Errorf("bad --env %q, want KEY=VAL", kv)
			}
			c.Env[k] = v
		}
	}
	return c, nil
}

func cmdStart(args []string) error {
	fs, o := newStartFlagSet()
	pos, scriptArgs, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 && (o.monitorOnly || o.mSvc != "") { // a monitor-only entry has no script
		pos = []string{""}
	}
	if len(pos) != 1 {
		return errors.New("start needs exactly one script, command or ecosystem file")
	}
	cfgs, err := resolveStartTargets(o, pos[0], scriptArgs)
	if err != nil {
		return err
	}

	return runStart(o, pos[0], cfgs)
}

// listAfter prints the current table so users see state after a change.
func listAfter(_ []common.ProcessInfo) error { return cmdList(false) }

func cmdTarget(method string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%s needs one target: id, name, namespace or all", method)
	}
	var infos []common.ProcessInfo
	if err := call(method, common.TargetParams{Target: args[0]}, &infos); err != nil {
		return err
	}
	return cmdList(false)
}

func cmdList(asJSON bool) error {
	var infos []common.ProcessInfo
	if err := call(common.MethodList, nil, &infos); err != nil {
		return err
	}
	if asJSON {
		b, _ := json.MarshalIndent(infos, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	printTable(os.Stdout, infos)
	return nil
}

func cmdDescribe(args []string) error {
	if len(args) != 1 {
		return errors.New("describe needs one target")
	}
	var infos []common.ProcessInfo
	if err := call(common.MethodDescribe, common.TargetParams{Target: args[0]}, &infos); err != nil {
		return err
	}
	for n, i := range infos {
		if n > 0 {
			fmt.Println()
		}
		printDescribe(os.Stdout, i)
	}
	return nil
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	lines := fs.Int("lines", 15, "lines to show per file")
	nostream := fs.Bool("nostream", false, "print and exit")
	outOnly := fs.Bool("out", false, "stdout only")
	errOnly := fs.Bool("err", false, "stderr only")
	stamps := fs.Bool("timestamps", false, "stamp lines with the time they were read (apps with time or log_date_format always do)")
	pos, _, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	target := "all"
	if len(pos) > 0 {
		target = pos[0]
	}
	var infos []common.ProcessInfo
	if err := call(common.MethodDescribe, common.TargetParams{Target: target}, &infos); err != nil {
		return err
	}
	showLogsStamped(infos, *lines, !*nostream, *outOnly, *errOnly, *stamps)
	return nil
}

func cmdFlush(args []string) error {
	target := "all"
	if len(args) > 0 {
		target = args[0]
	}
	return call(common.MethodFlush, common.TargetParams{Target: target}, nil)
}

func cmdKill() error {
	conn, err := connect(false)
	if err != nil {
		fmt.Println("daemon is not running")
		return nil
	}
	defer conn.Close()
	if err := roundTrip(conn, common.MethodKill, nil, nil); err != nil {
		return err
	}
	for i := 0; i < 200; i++ { // wait for children to be stopped
		c, err := dial()
		if err != nil {
			break
		}
		c.Close()
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Println("daemon stopped")
	return nil
}

func cmdScale(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: scale <name> <count>")
	}
	n, err := strconv.Atoi(args[1])
	if err != nil {
		return fmt.Errorf("bad count %q", args[1])
	}
	if err := call(common.MethodScale, common.ScaleParams{Name: args[0], Count: n}, nil); err != nil {
		return err
	}
	return cmdList(false)
}

func cmdDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	res := fs.Bool("resurrect", false, "start saved processes on boot")
	metrics := fs.String("metrics-listen", "", "serve Prometheus metrics on this loopback address (127.0.0.1:9110) or unix:/path (default off, no authentication)")
	check := fs.Bool("check", false, "load the configuration files, open nothing, exit 0 when they are fine (update self-test)")
	sampleEvery := fs.Duration("sample-interval", 0, "how often the host and the processes are sampled (default 2s, 1s to 60s)")
	mounts := fs.String("mounts", "", "report only these mount points, comma separated globs (default: every real file system)")
	ignoreMounts := fs.String("ignore-mounts", "", "mount point globs to leave out of the host metrics, added to the built-in list")
	if _, _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if *check {
		return daemon.SelfCheck()
	}
	if err := daemon.ValidateMetricsListen(*metrics); err != nil {
		return err
	}
	filter := daemon.MountFilter{Allow: daemon.SplitList(*mounts), Ignore: daemon.SplitList(*ignoreMounts)}
	if err := daemon.ValidateMountGlobs(append(append([]string{}, filter.Allow...), filter.Ignore...)); err != nil {
		return err
	}
	opts := daemon.Options{Resurrect: *res, Version: Version, MetricsListen: *metrics, SampleInterval: *sampleEvery, Mounts: filter, OnReady: func(m *daemon.Manager) (func(), func()) {
		a := agent.New(m, Version)
		a.Reload()
		return a.Reload, a.Stop
	}}
	if runsAsWindowsService() { // started by the Service Control Manager (pm2go startup)
		return runWindowsService(windowsServiceName(), func(stop <-chan struct{}) error {
			opts.Stop = stop
			return daemon.Run(opts)
		})
	}
	return daemon.Run(opts)
}

func cmdLink(args []string) error {
	fs := flag.NewFlagSet("link", flag.ContinueOnError)
	hub := fs.String("hub", "", "hub URL, e.g. http://10.0.0.5:8080")
	key := fs.String("key", "", "agent key printed by the hub (visible in ps; prefer --key-file or --key-stdin)")
	keyFile := fs.String("key-file", "", "read the agent key from this file (keep it mode 0600)")
	keyStdin := fs.Bool("key-stdin", false, "read the agent key from standard input")
	name := fs.String("name", "", "machine name (default: hostname)")
	hubCA := fs.String("hub-ca", "", "PEM file of a private CA that signed the hub certificate")
	if _, _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	secret, err := resolveSecret("key", *key, *keyFile, *keyStdin, os.Stdin, os.Stderr)
	if err != nil {
		return err
	}
	*key = secret
	if *hub == "" || *key == "" {
		return errors.New("link needs --hub and one of --key-file, --key-stdin or --key")
	}
	if *hubCA != "" {
		abs, err := filepath.Abs(*hubCA)
		if err != nil {
			return err
		}
		if _, err := common.CAPool(abs); err != nil {
			return err
		}
		*hubCA = abs
	}
	if err := common.SaveLink(common.LinkConfig{HubURL: *hub, Key: *key, Machine: *name, CAFile: *hubCA}); err != nil {
		return err
	}
	if err := call(common.MethodLink, nil, nil); err != nil {
		return err
	}
	fmt.Println("linked to", *hub)
	return nil
}

func cmdUnlink() error {
	if err := os.Remove(common.LinkFile()); err != nil && !os.IsNotExist(err) {
		return err
	}
	if conn, err := connect(false); err == nil {
		defer conn.Close()
		_ = roundTrip(conn, common.MethodLink, nil, nil)
	}
	fmt.Println("unlinked")
	return nil
}
