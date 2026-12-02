package common

import "encoding/json"

// RPC methods. The wire format is one JSON object per line over a unix socket.
const (
	MethodPing      = "ping"
	MethodStart     = "start"
	MethodStop      = "stop"
	MethodRestart   = "restart"
	MethodDelete    = "delete"
	MethodList      = "list"
	MethodDescribe  = "describe"
	MethodSave      = "save"
	MethodResurrect = "resurrect"
	MethodFlush     = "flush"
	MethodKill      = "kill"
	MethodReload    = "reload"
	MethodScale     = "scale"
	MethodLink      = "link"
	MethodSystem    = "system"
	MethodReset     = "reset"   // zero the restart counters
	MethodSignal    = "signal"  // send a signal to the process
	MethodEnv       = "env"     // environment the child is started with
	MethodReport    = "report"  // daemon facts for the report command
	MethodTrigger   = "trigger" // call an SDK action

	MethodStartBatch = "start_batch" // start several apps all or nothing
)

type Request struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
	// Warnings are problems that did not fail the call, for example a corrupt
	// entry of the dump file that resurrect skipped.
	Warnings []string `json:"warnings,omitempty"`
}

// StartParams starts (or updates and restarts) one app. CLIEnv is the caller's
// environment; it is used for the child but never written to the dump file.
type StartParams struct {
	Config AppConfig `json:"config"`
	CLIEnv []string  `json:"cli_env,omitempty"`
}

// StartBatchParams starts several apps as one unit: all are validated first,
// and when one cannot be started the others started by this call are undone.
type StartBatchParams struct {
	Configs []AppConfig `json:"configs"`
	CLIEnv  []string    `json:"cli_env,omitempty"`
}

// TargetParams selects processes by numeric id, name, namespace or "all".
type TargetParams struct {
	Target string `json:"target"`
}

type ScaleParams struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// SignalParams sends one signal to the process (not the group) of every
// running process matching Target. Signal is a name (HUP, SIGHUP) or a number.
type SignalParams struct {
	Target string `json:"target"`
	Signal string `json:"signal"`
}

// SignalResult is the outcome for one process of a signal request.
type SignalResult struct {
	ID       int    `json:"id"`
	Instance int    `json:"instance"`
	Name     string `json:"name"`
	PID      int    `json:"pid,omitempty"`
	Sent     bool   `json:"sent"`
	Skipped  string `json:"skipped,omitempty"` // why nothing was sent, for example "not running"
	Signal   string `json:"signal,omitempty"`  // canonical name of the signal that was sent
}

// EnvParams asks for the child environment. Secrets are masked unless
// ShowSecrets is set.
type EnvParams struct {
	Target      string `json:"target"`
	ShowSecrets bool   `json:"show_secrets,omitempty"`
}

// EnvResult is the environment of one process, as sorted KEY=VALUE lines.
type EnvResult struct {
	ID       int      `json:"id"`
	Instance int      `json:"instance"`
	Name     string   `json:"name"`
	Env      []string `json:"env"`
}

// ReportInfo is what only the daemon knows, for the report command.
type ReportInfo struct {
	PID      int   `json:"pid"`
	UptimeMs int64 `json:"uptime_ms"`
}

// TriggerParams calls an SDK action of an app. Instance picks one instance.
type TriggerParams struct {
	Target   string          `json:"target"`
	Instance *int            `json:"instance,omitempty"`
	Action   string          `json:"action"`
	Args     json.RawMessage `json:"args,omitempty"`
}
