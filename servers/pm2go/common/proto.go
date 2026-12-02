package common

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// SystemSample is the host-level view sent with every snapshot.
type SystemSample struct {
	CPU        float64 `json:"cpu"` // percent busy
	MemTotal   int64   `json:"mem_total"`
	MemUsed    int64   `json:"mem_used"`
	MemPercent float64 `json:"mem_percent"`
	Load1      float64 `json:"load1"`
	Load5      float64 `json:"load5"`
	Load15     float64 `json:"load15"`
	DiskTotal  int64   `json:"disk_total"`
	DiskUsed   int64   `json:"disk_used"`
	DiskPct    float64 `json:"disk_percent"`
	NetRxBps   float64 `json:"net_rx_bps"`
	NetTxBps   float64 `json:"net_tx_bps"`
	UptimeS    int64   `json:"uptime_s"`
	CPUCount   int     `json:"cpu_count"`
	// Mounts and Nets are the per-mount and per-interface detail (hostmetrics.go), at most MaxMounts and MaxIfaces entries.
	Mounts []MountUsage `json:"mounts,omitempty"`
	Nets   []NetIface   `json:"nets,omitempty"`
}

// Agent <-> hub wire protocol: JSON messages over one WebSocket.
const (
	MsgHello    = "hello"     // agent -> hub
	MsgSnapshot = "snapshot"  // agent -> hub
	MsgEvent    = "event"     // agent -> hub
	MsgLogs     = "logs"      // agent -> hub
	MsgResult   = "result"    // agent -> hub, reply to MsgCommand
	MsgCommand  = "command"   // hub -> agent
	MsgAppError = "app_error" // agent -> hub, an error reported through the SDK (AppError)
)

type Envelope struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

type Hello struct {
	Machine  string `json:"machine"`
	Hostname string `json:"hostname"`
	OS       string `json:"os"`
	Version  string `json:"version"`
	CPUCount int    `json:"cpu_count"`
	Arch     string `json:"arch,omitempty"`
	// Protocol is the agent<->hub protocol version the agent speaks (ProtocolVersion).
	// Agents older than this field omit it; the hub reads 0 as "legacy protocol 1".
	// Version above is the build version (the OTA release number or "dev").
	Protocol int `json:"protocol,omitempty"`
}

// ProtocolVersion is the wire protocol version of this build. Raise it only
// for a change an older peer cannot ignore (see docs/knowledge-base/pm2go-protocol.md).
// Additive fields do not raise it.
const ProtocolVersion = 2

type Snapshot struct {
	TS        int64         `json:"ts"`
	System    SystemSample  `json:"system"`
	Processes []ProcessInfo `json:"processes"`
}

type Command struct {
	ID     string     `json:"id"`
	Action string     `json:"action"` // restart, stop, reload, delete, flush, scale, start, save, call_action, profile, update_check, update_apply, update_rollback, update_policy
	Target string     `json:"target,omitempty"`
	Count  int        `json:"count,omitempty"`
	Config *AppConfig `json:"config,omitempty"`
	// call_action: Target is the process name or id, Name the app's action,
	// Args its JSON object, Instance picks one instance (default: first that has it).
	Name     string          `json:"name,omitempty"`
	Args     json.RawMessage `json:"args,omitempty"`
	Instance *int            `json:"instance,omitempty"`
	// profile: Target is the process, Name the kind (cpu, heap, goroutine,
	// mutex, block), Count the seconds (cpu), Job the id the agent uploads under.
	Job string `json:"job,omitempty"`
	// update_check, update_apply, update_rollback, update_policy (see
	// pm2go-ota.md): only a version number, a channel from the fixed list,
	// a force flag and policy fields. Never a URL, path or command.
	Version int           `json:"version,omitempty"`
	Channel string        `json:"channel,omitempty"`
	Force   bool          `json:"force,omitempty"`
	Policy  *UpdatePolicy `json:"policy,omitempty"`
}

type CommandResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Result is the JSON an action returned (call_action).
	Result json.RawMessage `json:"result,omitempty"`
}

// LinkConfig tells the daemon's agent where the hub is.
type LinkConfig struct {
	HubURL  string `json:"hub_url"` // e.g. http://hub:8080
	Key     string `json:"key"`
	Machine string `json:"machine"`
	CAFile  string `json:"ca_file,omitempty"` // extra PEM CA to trust for https:// hubs
}

func LinkFile() string { return filepath.Join(Home(), "link.json") }

func LoadLink() (*LinkConfig, error) {
	b, err := os.ReadFile(LinkFile())
	if err != nil {
		return nil, err
	}
	var l LinkConfig
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

func SaveLink(l LinkConfig) error {
	if err := os.MkdirAll(Home(), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(l, "", "  ")
	return os.WriteFile(LinkFile(), b, 0o600)
}

// CAPool returns the system roots plus the PEM certificates in file.
func CAPool(file string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s: no PEM certificate found", file)
	}
	return pool, nil
}
