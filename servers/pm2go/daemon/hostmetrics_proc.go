package daemon

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Parsing of the host metrics added by issue #165 (see pm2go-host-metrics.md):
// mounts, per-interface network counters and per-process file descriptors,
// threads and IO. Like sampler_proc.go this file has no build tag and reads
// below an injectable /proc root, so fixture tests run on every OS.

// MountFilter chooses which mounts are reported. Allow, when not empty, lists
// the only mount points to report (shell globs, for example "/" or "/data*").
// Ignore adds mount point globs to the built-in ignore list below.
type MountFilter struct {
	Allow  []string
	Ignore []string
}

// ignoredFS are file systems that carry no disk space worth an alert.
var ignoredFS = map[string]bool{
	"proc": true, "sysfs": true, "devtmpfs": true, "devpts": true, "tmpfs": true, "ramfs": true,
	"cgroup": true, "cgroup2": true, "pstore": true, "bpf": true, "debugfs": true, "tracefs": true,
	"securityfs": true, "configfs": true, "fusectl": true, "mqueue": true, "hugetlbfs": true,
	"autofs": true, "binfmt_misc": true, "overlay": true, "squashfs": true, "nsfs": true,
	"rpc_pipefs": true, "efivarfs": true, "selinuxfs": true, "fuse.lxcfs": true, "fuse.gvfsd-fuse": true,
	"fuse.portal": true, "devfs": true,
}

// ignoredMountPrefixes are mount points that are never reported unless allowed.
var ignoredMountPrefixes = []string{"/proc", "/sys", "/dev", "/run", "/var/lib/docker", "/var/lib/containers", "/snap", "/boot/efi"}

// ignoredIfaces are interface names left out of the per-interface list (the
// aggregate rate still counts everything except lo, as before).
var ignoredIfaces = []string{"lo", "veth*", "docker*", "br-*", "cni*", "flannel*", "cali*", "virbr*"}

// maxMountCandidates bounds the statfs calls of one sample on hosts with very many mounts.
const maxMountCandidates = 64

// mountEntry is one line of /proc/mounts.
type mountEntry struct{ device, path, fs string }

// unescapeMount decodes the octal escapes of /proc/mounts (a space is written
// as backslash 040).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func globAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, s); ok {
			return true
		}
	}
	return false
}

func hasPathPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// selected tells whether a mount is reported under the filter.
func (f MountFilter) selected(e mountEntry) bool {
	if len(f.Allow) > 0 { // an allow list overrides every ignore rule
		return globAny(f.Allow, e.path)
	}
	if ignoredFS[e.fs] || globAny(f.Ignore, e.path) {
		return false
	}
	for _, p := range ignoredMountPrefixes {
		if hasPathPrefix(e.path, p) {
			return false
		}
	}
	return true
}

// readMounts parses <root>/mounts and applies the filter. Bind mounts of one
// block device collapse to the shortest mount point. The result is sorted by
// path; sampleMounts keeps the first common.MaxMounts that have a size.
func (s *procSampler) readMounts() []mountEntry {
	f, err := os.Open(filepath.Join(s.root, "mounts"))
	if err != nil {
		return nil
	}
	defer f.Close()
	byDev := map[string]int{} // block device -> index in out
	var out []mountEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 3 {
			continue
		}
		e := mountEntry{device: unescapeMount(fs[0]), path: unescapeMount(fs[1]), fs: fs[2]}
		if !strings.HasPrefix(e.path, "/") || !s.mounts.selected(e) {
			continue
		}
		if strings.HasPrefix(e.device, "/") {
			if i, ok := byDev[e.device]; ok {
				if len(e.path) < len(out[i].path) {
					out[i] = e
				}
				continue
			}
			byDev[e.device] = len(out)
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	if len(out) > maxMountCandidates {
		out = out[:maxMountCandidates]
	}
	return out
}

// sampleMounts reports the usage of every selected mount. Without a statfs
// function (non-Linux builds) it returns nothing.
func (s *procSampler) sampleMounts() []common.MountUsage {
	if s.statfs == nil {
		return nil
	}
	var out []common.MountUsage
	for _, m := range s.readMounts() {
		if len(out) >= common.MaxMounts {
			break
		}
		total, used, ok := s.statfs(m.path)
		if !ok || total <= 0 {
			continue
		}
		out = append(out, common.MountUsage{Path: m.path, Device: m.device, FS: m.fs, Total: total, Used: used,
			Pct: float64(used) / float64(total) * 100})
	}
	return out
}

// ifaceCounters are the raw counters of one interface in /proc/net/dev.
type ifaceCounters struct{ rx, tx, rxErr, txErr uint64 }

// readIfaces parses <root>/net/dev into counters per interface name.
func (s *procSampler) readIfaces() map[string]ifaceCounters {
	out := map[string]ifaceCounters{}
	f, err := os.Open(filepath.Join(s.root, "net", "dev"))
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		i := strings.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(line[:i])
		fs := strings.Fields(line[i+1:])
		if name == "" || len(fs) < 11 {
			continue
		}
		var c ifaceCounters
		c.rx, _ = strconv.ParseUint(fs[0], 10, 64)
		c.rxErr, _ = strconv.ParseUint(fs[2], 10, 64)
		c.tx, _ = strconv.ParseUint(fs[8], 10, 64)
		c.txErr, _ = strconv.ParseUint(fs[10], 10, 64)
		out[name] = c
	}
	return out
}

// sampleIfaces turns the counters into rates against the previous sample and
// returns at most common.MaxIfaces interfaces sorted by name. dt is the time
// since the previous sample in seconds (0 = no previous sample).
func (s *procSampler) sampleIfaces(cur map[string]ifaceCounters, dt float64) []common.NetIface {
	var names []string
	for n := range cur {
		if !globAny(ignoredIfaces, n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) > common.MaxIfaces {
		names = names[:common.MaxIfaces]
	}
	out := make([]common.NetIface, 0, len(names))
	for _, n := range names {
		c := cur[n]
		it := common.NetIface{Name: n, RxErrs: int64(c.rxErr), TxErrs: int64(c.txErr)}
		if prev, ok := s.prevIfaces[n]; ok && dt > 0 && c.rx >= prev.rx && c.tx >= prev.tx {
			it.RxBps = float64(c.rx-prev.rx) / dt
			it.TxBps = float64(c.tx-prev.tx) / dt
		}
		out = append(out, it)
	}
	return out
}

// readFds counts the entries of <root>/<pid>/fd. A process of another user
// cannot be listed without root: the count is then 0.
func (s *procSampler) readFds(pid string) int {
	d, err := os.Open(filepath.Join(s.root, pid, "fd"))
	if err != nil {
		return 0
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	return len(names)
}

// readIO parses read_bytes and write_bytes of <root>/<pid>/io (bytes that
// reached or left the storage layer, cached reads not included).
func (s *procSampler) readIO(pid string) (r, w int64, ok bool) {
	b, err := os.ReadFile(filepath.Join(s.root, pid, "io"))
	if err != nil {
		return 0, 0, false
	}
	for _, l := range strings.Split(string(b), "\n") {
		fs := strings.Fields(l)
		if len(fs) != 2 {
			continue
		}
		switch fs[0] {
		case "read_bytes:":
			r, _ = strconv.ParseInt(fs[1], 10, 64)
			ok = true
		case "write_bytes:":
			w, _ = strconv.ParseInt(fs[1], 10, 64)
			ok = true
		}
	}
	return r, w, ok
}

// ClampSampleInterval returns d limited to the allowed range; 0 means the default.
func ClampSampleInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return common.DefaultSampleInterval * time.Second
	}
	return min(max(d, common.MinSampleInterval*time.Second), common.MaxSampleInterval*time.Second)
}

// SplitList splits a comma separated flag value into trimmed, non-empty items.
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ValidateMountGlobs reports the first malformed glob of a mount list.
func ValidateMountGlobs(list []string) error {
	for _, p := range list {
		if _, err := path.Match(p, "/"); err != nil {
			return fmt.Errorf("bad mount pattern %q: %w", p, err)
		}
	}
	return nil
}
