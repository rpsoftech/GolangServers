package common

import (
	"encoding/json"
	"errors"
	"strings"
)

// Process statuses reported by the daemon.
const (
	StatusLaunching      = "launching"
	StatusOnline         = "online"
	StatusStopping       = "stopping"
	StatusStopped        = "stopped"
	StatusErrored        = "errored"
	StatusWaitingRestart = "waiting restart"
)

// Defaults applied when a field is left empty.
const (
	DefaultMaxRestarts     = 16
	DefaultMinUptimeMs     = 1000
	DefaultKillTimeoutMs   = 1600
	MaxExpBackoffDelayMs   = 15000
	DefaultRestartDelayMs  = 0
	DefaultListenTimeoutMs = 8000
)

// AppConfig is one managed application. It is the unit stored in ecosystem
// files and in the dump file.
type AppConfig struct {
	Name                     string                       `json:"name"`
	Script                   string                       `json:"script"`
	Args                     []string                     `json:"args,omitempty"`
	Cwd                      string                       `json:"cwd,omitempty"`
	Interpreter              string                       `json:"interpreter,omitempty"`
	InterpreterArgs          []string                     `json:"interpreter_args,omitempty"`
	Namespace                string                       `json:"namespace,omitempty"`
	Env                      map[string]string            `json:"env,omitempty"`
	EnvProfiles              map[string]map[string]string `json:"-"`
	Autorestart              *bool                        `json:"autorestart,omitempty"`
	MaxRestarts              int                          `json:"max_restarts,omitempty"`
	MinUptimeMs              int                          `json:"min_uptime,omitempty"`
	RestartDelayMs           int                          `json:"restart_delay,omitempty"`
	ExpBackoffRestartDelayMs int                          `json:"exp_backoff_restart_delay,omitempty"`
	KillTimeoutMs            int                          `json:"kill_timeout,omitempty"`
	StopExitCodes            []int                        `json:"stop_exit_codes,omitempty"`
	OutFile                  string                       `json:"out_file,omitempty"`
	ErrorFile                string                       `json:"error_file,omitempty"`
	Instances                int                          `json:"instances,omitempty"`
	Watch                    bool                         `json:"watch,omitempty"`
	IgnoreWatch              []string                     `json:"ignore_watch,omitempty"`
	WatchDelayMs             int                          `json:"watch_delay,omitempty"`
	CronRestart              string                       `json:"cron_restart,omitempty"`
	MaxMemoryRestartMB       int                          `json:"max_memory_restart,omitempty"`
	LogMaxSizeMB             int                          `json:"log_max_size,omitempty"`
	LogRetain                int                          `json:"log_retain,omitempty"`
	Listen                   string                       `json:"listen,omitempty"`         // shared socket, ":8080" or "unix:/run/app.sock"
	ListenNetwork            string                       `json:"listen_network,omitempty"` // tcp (default), tcp4, tcp6, unix
	WaitReady                bool                         `json:"wait_ready,omitempty"`
	ListenTimeoutMs          int                          `json:"listen_timeout,omitempty"`  // max wait for readiness
	UID                      IDRef                        `json:"uid,omitempty"`             // run as this user (name or number), needs a root daemon, Linux
	GID                      IDRef                        `json:"gid,omitempty"`             // run with this group (name or number)
	EnvFile                  StringList                   `json:"env_file,omitempty"`        // .env files read at every start
	MergeLogs                bool                         `json:"merge_logs,omitempty"`      // all instances share one out and one error log file
	Time                     bool                         `json:"time,omitempty"`            // stamp displayed log lines (docs/knowledge-base/pm2go-process-options.md)
	LogDateFormat            string                       `json:"log_date_format,omitempty"` // Go time layout of the stamp, implies time
	HealthCheck              *HealthCheck                 `json:"health_check,omitempty"`    // see common/health.go and pm2go-health.md
	DependsOn                []Dependency                 `json:"depends_on,omitempty"`      // start after these apps, see common/health.go
	MemoryLimit              ByteSize                     `json:"memory_limit,omitempty"`    // cgroup v2 memory.max, "512M", "2G" or bytes (Linux, see pm2go-cgroups.md)
	CPULimit                 float64                      `json:"cpu_limit,omitempty"`       // cgroup v2 cpu.max in cores, for example 1.5
	PidsLimit                int                          `json:"pids_limit,omitempty"`      // cgroup v2 pids.max
	StopCommand              string                       `json:"stop_command,omitempty"`    // run first to stop the app, signal and kill follow after kill_timeout (stopcmd.go)
	RunAs                    string                       `json:"run_as,omitempty"`          // Windows account the app runs as (DOMAIN\user, .\user, user@domain); the password is stored apart, see runas.go
	UserSession              string                       `json:"user_session,omitempty"`    // Windows: run on the desktop of this logged-in user (account name, or "*" for any), see daemon/session.go
	// Monitor-only entries (monitor.go): pm2go only watches a process that something else started.
	MonitorOnly    bool          `json:"monitor_only,omitempty"`
	Match          *MonitorMatch `json:"match,omitempty"`           // how to find the process of a monitor-only entry
	MonitorService string        `json:"monitor_service,omitempty"` // Windows service name to watch (read-only, implies monitor_only)
}

// DefaultLogDateFormat is the stamp layout used when time is on without log_date_format.
const DefaultLogDateFormat = "2006-01-02 15:04:05"

// IDRef is a user or group given by name or by number. In JSON and YAML both
// "deploy" and 1000 (or "1000") are accepted; it is kept as a string.
type IDRef string

func (r *IDRef) UnmarshalJSON(b []byte) error {
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		*r = IDRef(n.String())
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("uid and gid must be a name or a number")
	}
	*r = IDRef(strings.TrimSpace(s))
	return nil
}

// LogStamp returns the layout used to stamp displayed log lines, and false
// when stamps are off. log_date_format implies time.
func (c AppConfig) LogStamp() (string, bool) {
	if c.LogDateFormat != "" {
		return c.LogDateFormat, true
	}
	if c.Time {
		return DefaultLogDateFormat, true
	}
	return "", false
}

// UnmarshalJSON also collects `env_<profile>` keys into EnvProfiles.
func (c *AppConfig) UnmarshalJSON(data []byte) error {
	type plain AppConfig
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for k, v := range raw {
		if !strings.HasPrefix(k, "env_") || len(k) == 4 || k == "env_file" { // env_file is the .env file option, so a profile cannot be named "file"
			continue
		}
		var m map[string]string
		if err := json.Unmarshal(v, &m); err != nil {
			return err
		}
		if p.EnvProfiles == nil {
			p.EnvProfiles = map[string]map[string]string{}
		}
		p.EnvProfiles[strings.TrimPrefix(k, "env_")] = m
	}
	*c = AppConfig(p)
	return nil
}

func (c AppConfig) InstancesOrDefault() int {
	if c.Instances < 1 {
		return 1
	}
	return c.Instances
}

func (c AppConfig) LogMaxBytes() int64 {
	if c.LogMaxSizeMB < 0 {
		return 0 // rotation off
	}
	if c.LogMaxSizeMB == 0 {
		return 10 << 20
	}
	return int64(c.LogMaxSizeMB) << 20
}

func (c AppConfig) LogRetainOrDefault() int {
	if c.LogRetain <= 0 {
		return 5
	}
	return c.LogRetain
}

func (c AppConfig) AutorestartEnabled() bool { return c.Autorestart == nil || *c.Autorestart }

func (c AppConfig) MaxRestartsOrDefault() int {
	if c.MaxRestarts <= 0 {
		return DefaultMaxRestarts
	}
	return c.MaxRestarts
}

func (c AppConfig) MinUptimeOrDefault() int {
	if c.MinUptimeMs <= 0 {
		return DefaultMinUptimeMs
	}
	return c.MinUptimeMs
}

func (c AppConfig) KillTimeoutOrDefault() int {
	if c.KillTimeoutMs <= 0 {
		return DefaultKillTimeoutMs
	}
	return c.KillTimeoutMs
}

func (c AppConfig) ListenTimeoutOrDefault() int {
	if c.ListenTimeoutMs <= 0 {
		return DefaultListenTimeoutMs
	}
	return c.ListenTimeoutMs
}

// ListenSpec resolves the shared socket to a (network, address) pair. An
// empty address means no shared socket. "unix:/path" selects a unix socket.
func (c AppConfig) ListenSpec() (network, addr string) {
	if c.Listen == "" {
		return "", ""
	}
	if p, ok := strings.CutPrefix(c.Listen, "unix:"); ok {
		return "unix", p
	}
	if c.ListenNetwork == "" {
		return "tcp", c.Listen
	}
	return c.ListenNetwork, c.Listen
}

// ProcessInfo is the daemon's view of one process, returned by list/describe.
type ProcessInfo struct {
	ID         int       `json:"id"`
	Instance   int       `json:"instance"`
	Name       string    `json:"name"`
	Namespace  string    `json:"namespace"`
	Status     string    `json:"status"`
	PID        int       `json:"pid"`
	Restarts   int       `json:"restarts"`
	Unstable   int       `json:"unstable_restarts"`
	UptimeMs   int64     `json:"uptime_ms"`
	CPU        float64   `json:"cpu"`
	MemoryB    int64     `json:"memory"`
	ExitCode   *int      `json:"exit_code,omitempty"`
	ExitSignal string    `json:"exit_signal,omitempty"` // signal that ended the last run, for example "killed"
	ExitNote   string    `json:"exit_note,omitempty"`   // why the last run was ended by pm2go itself, for example "did not signal ready" (empty otherwise)
	CreatedAt  int64     `json:"created_at"`
	OutLog     string    `json:"out_log"`
	ErrLog     string    `json:"err_log"`
	Config     AppConfig `json:"config"`
	User       string    `json:"user,omitempty"`  // user the child runs as, empty for the daemon's own user
	Error      string    `json:"error,omitempty"` // why the last start failed (env file, credentials), cleared by a successful start
	Git        *GitInfo  `json:"git,omitempty"`   // checkout of the working directory, nil outside a repository
	// Monitor is "process" or "service" for a monitor-only entry (pm2go never starts or stops it), empty otherwise.
	// An offline entry has status errored; MonitorDetail says why (not found, service stopped).
	Monitor       string `json:"monitor,omitempty"`
	MonitorDetail string `json:"monitor_detail,omitempty"`
	// Health is healthy, unhealthy or unknown; empty when the app has no
	// health_check. HealthDetail is the last failure (status code or short error).
	Health       string `json:"health,omitempty"`
	HealthDetail string `json:"health_detail,omitempty"`
	// Limits is set when the app has cgroup limits: current use and hits.
	Limits *LimitInfo `json:"limits,omitempty"`
	// Custom metrics and actions reported by the app through the SDK (empty
	// when the app does not use it). See docs/knowledge-base/pm2go-sdk-protocol.md.
	Custom      map[string]float64 `json:"custom,omitempty"`
	CustomTypes map[string]string  `json:"custom_types,omitempty"` // gauge, counter, meter, histogram
	Actions     []ActionInfo       `json:"actions,omitempty"`
	// Host-level numbers of the process group (hostmetrics.go): open file descriptors, threads and disk IO. Zero = not available.
	Fds        int     `json:"fds,omitempty"`
	Threads    int     `json:"threads,omitempty"`
	IOReadBps  float64 `json:"io_read_bps,omitempty"`
	IOWriteBps float64 `json:"io_write_bps,omitempty"`
	IOReadB    int64   `json:"io_read_bytes,omitempty"`
	IOWriteB   int64   `json:"io_write_bytes,omitempty"`
}

// ActionInfo describes an action an app registered through the SDK.
type ActionInfo struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	Args        []ActionArg `json:"args,omitempty"`
}

// ActionArg is one named argument of an action (type: string, number, bool or json).
type ActionArg struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

// AppError is an error an app reported through the SDK.
type AppError struct {
	TS          int64  `json:"ts"` // unix ms
	ID          int    `json:"id"`
	Instance    int    `json:"instance"`
	Name        string `json:"name"`
	Message     string `json:"message"`
	Stack       string `json:"stack,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Level       string `json:"level,omitempty"` // error (default), warning, fatal
}

// ExportedEnvKeys are variables injected into each child process.
const (
	EnvName      = "PMGO_NAME"
	EnvInstance  = "PMGO_INSTANCE_ID"
	EnvID        = "PMGO_ID"
	EnvHome      = "PMGO_HOME"
	EnvNamespace = "PMGO_NAMESPACE"
	EnvReadyFD   = "PMGO_READY_FD"   // write end of the readiness pipe, set with wait_ready
	EnvListen    = "PMGO_LISTEN"     // address of the shared socket, set with listen
	EnvSDKSocket = "PMGO_SDK_SOCKET" // unix socket of the daemon's SDK server
)

// Event is a process state change reported to the agent and hub.
type Event struct {
	TS         int64  `json:"ts"` // unix ms
	ID         int    `json:"id"`
	Instance   int    `json:"instance"`
	Name       string `json:"name"`
	Type       string `json:"type"` // online, exit, restart, errored, stopped, waiting, health
	Status     string `json:"status"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	ExitSignal string `json:"exit_signal,omitempty"` // set when a signal ended the process
	Reason     string `json:"reason,omitempty"`      // crash, manual, watch, cron, max_memory, ...
	Manual     bool   `json:"manual,omitempty"`
}

// LogLine is one line of child output.
type LogLine struct {
	TS       int64  `json:"ts"`
	ID       int    `json:"id"`
	Instance int    `json:"instance"`
	Name     string `json:"name"`
	Stream   string `json:"stream"` // out or err
	Line     string `json:"line"`
}
