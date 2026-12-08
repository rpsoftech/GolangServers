package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/robfig/cron/v3"
)

// MaxInstances is the largest instances value accepted by the validator.
const MaxInstances = 1024

// Problem is one finding of the start-time validation. A Warning does not
// block a start unless strict mode is on.
type Problem struct {
	File    string `json:"file,omitempty"`
	App     string `json:"app,omitempty"`
	Key     string `json:"key,omitempty"`
	Msg     string `json:"msg"`
	Warning bool   `json:"warning,omitempty"`
}

func (p Problem) String() string {
	var b strings.Builder
	if p.File != "" {
		b.WriteString(p.File)
		b.WriteString(": ")
	}
	if p.App != "" {
		fmt.Fprintf(&b, "app %q: ", p.App)
	}
	if p.Key != "" {
		b.WriteString(p.Key)
		b.WriteString(": ")
	}
	b.WriteString(p.Msg)
	return b.String()
}

// ValidationError carries every problem found, so a caller can print all of
// them and exit non-zero.
type ValidationError struct{ Problems []Problem }

func (e *ValidationError) Error() string {
	lines := make([]string, 0, len(e.Problems)+1)
	lines = append(lines, fmt.Sprintf("%d problem(s) found:", len(e.Problems)))
	for _, p := range e.Problems {
		lines = append(lines, "  - "+p.String())
	}
	return strings.Join(lines, "\n")
}

// Validator inspects the whole batch of apps and reports problems. File is
// the ecosystem file path for messages, empty for a single command.
type Validator func(file string, apps []AppConfig) []Problem

// Validators run everywhere: in the CLI before anything starts and in the
// daemon before it creates processes. They must only look at the configs.
// Other files add checks in init() with RegisterValidator, so this file does
// not change when a feature adds a rule.
var Validators = []Validator{
	checkRequired, checkDuplicateNames, checkNumbers, checkCron, checkListen,
	checkListenConflicts, checkHealth, checkDependencies,
}

// HostValidators look at the machine of the caller (files, PATH). They run
// in the CLI only, because the CLI knows the user's directory and PATH.
var HostValidators = []Validator{checkCwd, checkScript, checkEnvFiles}

// RegisterValidator appends a pure validator.
func RegisterValidator(v Validator) { Validators = append(Validators, v) }

// RegisterHostValidator appends a validator that touches the file system.
func RegisterHostValidator(v Validator) { HostValidators = append(HostValidators, v) }

// ValidateApps runs the validators over the apps. host adds the file system
// checks. The result is sorted by app order, not by validator.
func ValidateApps(file string, apps []AppConfig, host bool) []Problem {
	var out []Problem
	run := func(list []Validator) {
		for _, v := range list {
			for _, p := range v(file, apps) {
				if p.File == "" {
					p.File = file
				}
				out = append(out, p)
			}
		}
	}
	run(Validators)
	if host {
		run(HostValidators)
	}
	order := map[string]int{}
	for i, a := range apps {
		if _, seen := order[a.Name]; !seen {
			order[a.Name] = i + 1
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return order[out[i].App] < order[out[j].App] })
	return out
}

// Blocking returns the problems that stop a start: errors always, warnings
// only in strict mode.
func Blocking(ps []Problem, strict bool) []Problem {
	var out []Problem
	for _, p := range ps {
		if !p.Warning || strict {
			out = append(out, p)
		}
	}
	return out
}

func appLabel(a AppConfig, i int) string {
	if a.Name != "" {
		return a.Name
	}
	return fmt.Sprintf("#%d", i+1)
}

// eachApp adapts a per-app check to a Validator.
func eachApp(f func(a AppConfig) []Problem) Validator {
	return func(_ string, apps []AppConfig) []Problem {
		var out []Problem
		for i, a := range apps {
			for _, p := range f(a) {
				p.App = appLabel(a, i)
				out = append(out, p)
			}
		}
		return out
	}
}

func bad(key, format string, args ...any) []Problem {
	return []Problem{{Key: key, Msg: fmt.Sprintf(format, args...)}}
}

var checkRequired = eachApp(func(a AppConfig) []Problem {
	var out []Problem
	if strings.TrimSpace(a.Script) == "" && !a.IsMonitor() {
		out = append(out, bad("script", "script is required")...)
	}
	if a.Name == "" {
		out = append(out, bad("name", "name is required (and none can be derived from the script)")...)
	}
	return out
})

func checkDuplicateNames(_ string, apps []AppConfig) []Problem {
	seen := map[string]int{}
	var out []Problem
	for i, a := range apps {
		if a.Name == "" {
			continue
		}
		if first, ok := seen[a.Name]; ok {
			out = append(out, Problem{App: a.Name, Key: "name", Msg: fmt.Sprintf("duplicate name, app #%d uses it too", first+1)})
			continue
		}
		seen[a.Name] = i
	}
	return out
}

var checkNumbers = eachApp(func(a AppConfig) []Problem {
	var out []Problem
	if a.Instances < 0 || a.Instances > MaxInstances {
		out = append(out, bad("instances", "%d is out of range, use 1 to %d (omit for 1)", a.Instances, MaxInstances)...)
	}
	for _, n := range []struct {
		key string
		v   int
	}{
		{"max_restarts", a.MaxRestarts}, {"min_uptime", a.MinUptimeMs}, {"restart_delay", a.RestartDelayMs},
		{"exp_backoff_restart_delay", a.ExpBackoffRestartDelayMs}, {"kill_timeout", a.KillTimeoutMs},
		{"max_memory_restart", a.MaxMemoryRestartMB}, {"log_retain", a.LogRetain},
		{"watch_delay", a.WatchDelayMs}, {"listen_timeout", a.ListenTimeoutMs},
	} {
		if n.v < 0 {
			out = append(out, bad(n.key, "%d must not be negative", n.v)...)
		}
	}
	return out
})

var checkCron = eachApp(func(a AppConfig) []Problem {
	if a.CronRestart == "" {
		return nil
	}
	if _, err := cron.ParseStandard(a.CronRestart); err != nil {
		return bad("cron_restart", "%v", err)
	}
	return nil
})

var checkListen = eachApp(func(a AppConfig) []Problem {
	if a.Listen == "" {
		if a.ListenNetwork != "" {
			return bad("listen_network", "set without listen")
		}
		return nil
	}
	network, addr := a.ListenSpec()
	switch network {
	case "unix":
		if addr == "" {
			return bad("listen", "unix socket path is empty")
		}
	case "tcp", "tcp4", "tcp6":
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return bad("listen", "%q is not host:port (for example \":8080\"): %v", addr, err)
		}
		if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
			return bad("listen", "port %q is not a number from 0 to 65535", port)
		}
	default:
		return bad("listen_network", "%q is not supported (tcp, tcp4, tcp6, unix)", network)
	}
	return nil
})

func wildcardHost(h string) bool { return h == "" || h == "0.0.0.0" || h == "::" || h == "[::]" }

func checkListenConflicts(_ string, apps []AppConfig) []Problem {
	type spec struct{ app, host string }
	tcp := map[string][]spec{}
	unix := map[string]string{}
	var out []Problem
	for _, a := range apps {
		network, addr := a.ListenSpec()
		switch network {
		case "unix":
			if first, ok := unix[addr]; ok && first != a.Name {
				out = append(out, Problem{App: a.Name, Key: "listen", Msg: fmt.Sprintf("unix socket %s is also used by app %q", addr, first)})
			} else if addr != "" {
				unix[addr] = a.Name
			}
		case "tcp", "tcp4", "tcp6":
			host, port, err := net.SplitHostPort(addr)
			if err != nil || port == "0" {
				continue
			}
			for _, o := range tcp[port] {
				if o.app != a.Name && (wildcardHost(o.host) || wildcardHost(host) || o.host == host) {
					out = append(out, Problem{App: a.Name, Key: "listen", Msg: fmt.Sprintf("port %s conflicts with app %q (%s)", port, o.app, hostLabel(o.host))})
					break
				}
			}
			tcp[port] = append(tcp[port], spec{a.Name, host})
		}
	}
	return out
}

func hostLabel(h string) string {
	if h == "" {
		return "all addresses"
	}
	return h
}

var checkHealth = eachApp(func(a AppConfig) []Problem {
	if a.HealthCheck == nil {
		return nil
	}
	if err := a.HealthCheck.Validate(); err != nil {
		return bad("health_check", "%v", err)
	}
	return nil
})

func checkDependencies(_ string, apps []AppConfig) []Problem {
	var out []Problem
	for i, a := range apps {
		if err := ValidateDependencies(a.Name, a.DependsOn); err != nil {
			out = append(out, Problem{App: appLabel(a, i), Key: "depends_on", Msg: err.Error()})
		}
	}
	for _, w := range UnknownDependencies(apps) { // may be running already, so a warning
		out = append(out, Problem{Key: "depends_on", Msg: w, Warning: true})
	}
	if len(out) == 0 || !hasError(out) {
		if _, err := StartOrder(apps); err != nil {
			out = append(out, Problem{Key: "depends_on", Msg: err.Error()})
		}
	}
	return out
}

func hasError(ps []Problem) bool {
	for _, p := range ps {
		if !p.Warning {
			return true
		}
	}
	return false
}

// rel resolves a relative path against cwd.
func rel(cwd, p string) string {
	if filepath.IsAbs(p) || cwd == "" {
		return p
	}
	return filepath.Join(cwd, p)
}

var checkCwd = eachApp(func(a AppConfig) []Problem {
	if a.Cwd == "" {
		return nil
	}
	st, err := os.Stat(a.Cwd)
	switch {
	case err != nil:
		return bad("cwd", "%s: %v", a.Cwd, unwrapPath(err))
	case !st.IsDir():
		return bad("cwd", "%s is not a directory", a.Cwd)
	}
	return nil
})

func unwrapPath(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// binFound says whether a command or file can be run: a path to a file, or a
// name found in PATH.
func binFound(cwd, name string) bool {
	if strings.ContainsAny(name, `/\`) {
		st, err := os.Stat(rel(cwd, name))
		return err == nil && !st.IsDir()
	}
	_, err := exec.LookPath(name)
	return err == nil
}

var checkScript = eachApp(func(a AppConfig) []Problem {
	script := strings.TrimSpace(a.Script)
	if script == "" {
		return nil // reported by checkRequired
	}
	var out []Problem
	if a.Interpreter != "" && !binFound(a.Cwd, a.Interpreter) {
		out = append(out, bad("interpreter", "%q is not a file and not found in PATH", a.Interpreter)...)
	}
	if a.Interpreter == "" && len(a.Args) == 0 && strings.ContainsAny(script, " \t") {
		return out // a shell command line, the shell resolves it
	}
	if st, err := os.Stat(rel(a.Cwd, script)); err == nil && !st.IsDir() {
		return out
	}
	if a.Interpreter == "" && binFound(a.Cwd, script) {
		return out
	}
	return append(out, bad("script", "%q is not a file (relative to cwd %s) and not found in PATH", script, a.Cwd)...)
})

var checkEnvFiles = eachApp(func(a AppConfig) []Problem {
	var out []Problem
	for _, f := range a.EnvFile {
		if st, err := os.Stat(rel(a.Cwd, f)); err != nil || st.IsDir() {
			out = append(out, bad("env_file", "%s does not exist or is not a file", f)...)
		}
	}
	return out
})

// EcosystemCheck is the result of loading and validating an ecosystem file.
// Apps holds every app that could be decoded, in file order.
type EcosystemCheck struct {
	File     string
	Apps     []AppConfig
	Problems []Problem // errors and warnings
}

// Blocking returns the problems that stop a start.
func (c EcosystemCheck) Blocking(strict bool) []Problem { return Blocking(c.Problems, strict) }

// Err is nil when nothing blocks the start, else a *ValidationError.
func (c EcosystemCheck) Err(strict bool) error {
	if b := c.Blocking(strict); len(b) > 0 {
		return &ValidationError{Problems: b}
	}
	return nil
}

// CheckEcosystem loads an ecosystem file without stopping at the first
// error and validates every app and deploy block. env selects the env_<env>
// block like LoadEcosystem. host adds the file system checks (cwd, script,
// env_file). Unknown keys are warnings, which strict turns into blocking
// problems when the caller uses Blocking(true).
func CheckEcosystem(path, env string, host bool) EcosystemCheck {
	res := EcosystemCheck{File: path}
	fail := func(format string, args ...any) EcosystemCheck {
		res.Problems = append(res.Problems, Problem{File: path, Msg: fmt.Sprintf(format, args...)})
		return res
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fail("%v", unwrapPath(err))
	}
	if b, err = ecosystemJSON(path, b); err != nil {
		return fail("%v", err)
	}
	var top struct {
		Apps   []json.RawMessage          `json:"apps"`
		Deploy map[string]json.RawMessage `json:"deploy"`
	}
	if err := json.Unmarshal(b, &top); err != nil {
		return fail("parse: %v", err)
	}
	for _, w := range unknownKeyWarnings(b) {
		res.Problems = append(res.Problems, Problem{File: path, Key: "unknown key", Msg: w, Warning: true})
	}
	if len(top.Apps) == 0 {
		return failKeep(&res, Problem{File: path, Key: "apps", Msg: "no apps defined"})
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fail("%v", err)
	}
	dir := filepath.Dir(abs)
	for i, raw := range top.Apps {
		var a AppConfig
		if err := json.Unmarshal(raw, &a); err != nil {
			label := fmt.Sprintf("#%d", i+1)
			var probe struct{ Name string }
			if json.Unmarshal(raw, &probe) == nil && probe.Name != "" {
				label = probe.Name
			}
			key := ""
			var ute *json.UnmarshalTypeError
			if errors.As(err, &ute) {
				key = ute.Field
				err = fmt.Errorf("%s has the wrong type, want %s", ute.Value, ute.Type)
			}
			res.Problems = append(res.Problems, Problem{File: path, App: label, Key: key, Msg: err.Error()})
			continue
		}
		if a.Name == "" {
			a.Name = DefaultName(a.Script)
			if a.Name == "" && a.Match != nil {
				a.Name = DefaultName(a.Match.Exe)
			}
		}
		switch {
		case a.Cwd == "":
			a.Cwd = dir
		case !filepath.IsAbs(a.Cwd):
			a.Cwd = filepath.Join(dir, a.Cwd)
		}
		if env != "" {
			prof, ok := a.EnvProfiles[env]
			if !ok {
				res.Problems = append(res.Problems, Problem{File: path, App: appLabel(a, i), Key: "env_" + env, Msg: "no such env block"})
			} else {
				merged := map[string]string{}
				for k, v := range a.Env {
					merged[k] = v
				}
				for k, v := range prof {
					merged[k] = v
				}
				a.Env = merged
			}
		}
		res.Apps = append(res.Apps, a)
	}
	res.Problems = append(res.Problems, ValidateApps(path, res.Apps, host)...)
	for _, name := range sortedKeys(top.Deploy) {
		var d DeployConfig
		if err := json.Unmarshal(top.Deploy[name], &d); err != nil {
			res.Problems = append(res.Problems, Problem{File: path, Key: "deploy." + name, Msg: err.Error()})
			continue
		}
		if err := d.Validate(false); err != nil {
			res.Problems = append(res.Problems, Problem{File: path, Key: "deploy." + name, Msg: strings.TrimPrefix(err.Error(), "deploy: ")})
		}
	}
	return res
}

func failKeep(res *EcosystemCheck, p Problem) EcosystemCheck {
	res.Problems = append(res.Problems, p)
	return *res
}
