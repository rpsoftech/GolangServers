package daemon

import (
	"fmt"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// writeHostExtra adds the host metrics of issue #165 to the daemon document:
// per mount, per interface and per process file descriptors, threads and IO.
// Series counts are bounded by common.MaxMounts, common.MaxIfaces and
// maxMetricProcesses.
func writeHostExtra(w *common.PromWriter, procs []common.ProcessInfo, sys common.SystemSample) {
	L := common.L
	w.Family("pm2go_host_mount_used_percent", "gauge", "Used percent of a mounted file system.")
	w.Family("pm2go_host_mount_total_bytes", "gauge", "Size of a mounted file system.")
	for _, m := range sys.Mounts {
		w.Sample("pm2go_host_mount_used_percent", m.Pct, L("mount", m.Path))
		w.Sample("pm2go_host_mount_total_bytes", float64(m.Total), L("mount", m.Path))
	}
	w.Family("pm2go_host_net_receive_bytes_per_second", "gauge", "Received bytes per second of an interface.")
	w.Family("pm2go_host_net_transmit_bytes_per_second", "gauge", "Transmitted bytes per second of an interface.")
	w.Family("pm2go_host_net_receive_errors_total", "counter", "Receive errors of an interface since boot.")
	w.Family("pm2go_host_net_transmit_errors_total", "counter", "Transmit errors of an interface since boot.")
	for _, n := range sys.Nets {
		lb := L("interface", n.Name)
		w.Sample("pm2go_host_net_receive_bytes_per_second", n.RxBps, lb)
		w.Sample("pm2go_host_net_transmit_bytes_per_second", n.TxBps, lb)
		w.Sample("pm2go_host_net_receive_errors_total", float64(n.RxErrs), lb)
		w.Sample("pm2go_host_net_transmit_errors_total", float64(n.TxErrs), lb)
	}
	w.Family("pm2go_process_open_fds", "gauge", "Open file descriptors of the instance (0 = not readable).")
	w.Family("pm2go_process_threads", "gauge", "Threads of the instance.")
	w.Family("pm2go_process_io_read_bytes_total", "counter", "Bytes the instance read from storage.")
	w.Family("pm2go_process_io_write_bytes_total", "counter", "Bytes the instance wrote to storage.")
	for i, p := range procs {
		if i >= maxMetricProcesses {
			break
		}
		lb := []common.PromLabel{L("process", p.Name), L("instance", fmt.Sprint(p.Instance))}
		w.Sample("pm2go_process_open_fds", float64(p.Fds), lb...)
		w.Sample("pm2go_process_threads", float64(p.Threads), lb...)
		w.Sample("pm2go_process_io_read_bytes_total", float64(p.IOReadB), lb...)
		w.Sample("pm2go_process_io_write_bytes_total", float64(p.IOWriteB), lb...)
	}
}
