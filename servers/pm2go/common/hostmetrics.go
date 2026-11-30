package common

// Host metrics added by issue #165: disk usage per mount, network counters per
// interface and per-process file descriptors, threads and IO. The numbers are
// part of every snapshot, so the lists are capped (see pm2go-host-metrics.md).

const (
	// MaxMounts and MaxIfaces bound the lists in one SystemSample.
	MaxMounts = 16
	MaxIfaces = 16
	// DefaultSampleInterval is how often the daemon samples the host.
	DefaultSampleInterval = 2 // seconds
	// MinSampleInterval and MaxSampleInterval limit the agent flag, in seconds.
	MinSampleInterval = 1
	MaxSampleInterval = 60
)

// MountUsage is the usage of one mounted file system.
type MountUsage struct {
	Path   string  `json:"path"`
	Device string  `json:"device,omitempty"`
	FS     string  `json:"fs,omitempty"`
	Total  int64   `json:"total"`
	Used   int64   `json:"used"`
	Pct    float64 `json:"pct"`
}

// NetIface holds the rates and the error counters of one network interface.
type NetIface struct {
	Name   string  `json:"name"`
	RxBps  float64 `json:"rx_bps"`
	TxBps  float64 `json:"tx_bps"`
	RxErrs int64   `json:"rx_errs"` // cumulative since boot
	TxErrs int64   `json:"tx_errs"`
}
