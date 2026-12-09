//go:build windows

package daemon

import (
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// winAPI implements winProvider with Win32 calls from golang.org/x/sys/windows.
// Nothing here starts a process or shells out (no wmic, no tasklist).

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procGetSystemTimes          = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx    = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetProcessHandleCount   = kernel32.NewProc("GetProcessHandleCount")
	procGetProcessIoCounters    = kernel32.NewProc("GetProcessIoCounters")
	procK32GetProcessMemoryInfo = kernel32.NewProc("K32GetProcessMemoryInfo")
	procGetTickCount64          = kernel32.NewProc("GetTickCount64")
)

type winAPI struct{}

func ftUint64(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }

func (winAPI) cpuTimes() (idle, kernel, user uint64, ok bool) {
	var i, k, u windows.Filetime
	r, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	if r == 0 {
		return 0, 0, 0, false
	}
	return ftUint64(i), ftUint64(k), ftUint64(u), true
}

type memoryStatusEx struct {
	length, memoryLoad                                                       uint32
	totalPhys, availPhys, totalPageFile, availPageFile, totalVirt, availVirt uint64
	availExtVirt                                                             uint64
}

func (winAPI) memory() (total, avail uint64, ok bool) {
	m := memoryStatusEx{length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 0, 0, false
	}
	return m.totalPhys, m.availPhys, true
}

func (winAPI) uptime() time.Duration {
	ms, _, _ := procGetTickCount64.Call()
	return time.Duration(ms) * time.Millisecond
}

// volumes lists the fixed drives.
func (winAPI) volumes() []winVolume {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var out []winVolume
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		rp, err := windows.UTF16PtrFromString(root)
		if err != nil || windows.GetDriveType(rp) != windows.DRIVE_FIXED {
			continue
		}
		var avail, total, free uint64
		if windows.GetDiskFreeSpaceEx(rp, &avail, &total, &free) != nil {
			continue
		}
		fs := ""
		var name [windows.MAX_PATH + 1]uint16
		var fsName [windows.MAX_PATH + 1]uint16
		if windows.GetVolumeInformation(rp, &name[0], uint32(len(name)), nil, nil, nil, &fsName[0], uint32(len(fsName))) == nil {
			fs = windows.UTF16ToString(fsName[:])
		}
		out = append(out, winVolume{root: root[:2], fs: fs, total: total, free: avail})
	}
	return out
}

// ifaces reads the interface counters from the IP helper table (GetIfTable2Ex).
func (winAPI) ifaces() []winIface {
	var t *windows.MibIfTable2
	if windows.GetIfTable2Ex(windows.MibIfEntryNormal, &t) != nil || t == nil {
		return nil
	}
	defer windows.FreeMibTable(unsafe.Pointer(t))
	rows := unsafe.Slice(&t.Table[0], t.NumEntries)
	var out []winIface
	for i := range rows {
		r := &rows[i]
		if r.OperStatus != windows.IfOperStatusUp {
			continue
		}
		name := windows.UTF16ToString(r.Alias[:])
		if name == "" {
			name = windows.UTF16ToString(r.Description[:])
		}
		out = append(out, winIface{name: name, rx: r.InOctets, tx: r.OutOctets,
			rxErr: r.InErrors, txErr: r.OutErrors, loopback: r.Type == windows.IF_TYPE_SOFTWARE_LOOPBACK})
	}
	return out
}

type processMemoryCounters struct {
	cb, pageFaults                                            uint32
	peakWS, ws, qpPeakPaged, qpPaged, qpPeakNP, qpNP, pf, ppf uintptr
}

type ioCounters struct{ readOps, writeOps, otherOps, readB, writeB, otherB uint64 }

// procs reads each wanted pid with PROCESS_QUERY_LIMITED_INFORMATION, which
// works for processes of other accounts. The thread count comes from one
// toolhelp snapshot for all pids.
func (winAPI) procs(pids []int) map[int]winProcInfo {
	out := map[int]winProcInfo{}
	threads := threadCounts()
	for _, pid := range pids {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			continue
		}
		info, ok := readProc(h)
		_ = windows.CloseHandle(h)
		if !ok {
			continue
		}
		info.threads = threads[pid]
		out[pid] = info
	}
	return out
}

func readProc(h windows.Handle) (winProcInfo, bool) {
	var creation, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &creation, &exit, &kernel, &user) != nil {
		return winProcInfo{}, false
	}
	if ftUint64(exit) != 0 { // the process has ended, the handle still opens
		return winProcInfo{}, false
	}
	info := winProcInfo{cpu100ns: ftUint64(kernel) + ftUint64(user), created: time.Unix(0, creation.Nanoseconds())}
	var mc processMemoryCounters
	mc.cb = uint32(unsafe.Sizeof(mc))
	if r, _, _ := procK32GetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&mc)), uintptr(mc.cb)); r != 0 {
		info.workingSet = int64(mc.ws)
	}
	var hc uint32
	if r, _, _ := procGetProcessHandleCount.Call(uintptr(h), uintptr(unsafe.Pointer(&hc))); r != 0 {
		info.handles = int(hc)
	}
	var io ioCounters
	if r, _, _ := procGetProcessIoCounters.Call(uintptr(h), uintptr(unsafe.Pointer(&io))); r != 0 {
		info.ioRead, info.ioWrite = int64(io.readB), int64(io.writeB)
	}
	return info, true
}

// threadCounts returns the thread count of every process from one snapshot.
func threadCounts() map[int]int {
	out := map[int]int{}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		out[int(pe.ProcessID)] = int(pe.Threads)
	}
	return out
}

// ---- process listing for monitor-only entries (monitoronly.go) ----

// maxListed bounds the work of one listing.
const maxListed = 4096

// processCommandLine is the NtQueryInformationProcess class that returns the
// command line (Windows 8.1 and later), readable with PROCESS_QUERY_LIMITED_INFORMATION.
const processCommandLine = 60

type listCacheEntry struct {
	created time.Time
	path    string
	cmdline string
}

var (
	listMu    sync.Mutex
	listCache = map[int]listCacheEntry{} // path and command line never change for a process, so each is read once
)

// listProcesses lists the running processes with name, path, command line and start time.
func listProcesses() ([]procEntry, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	listMu.Lock()
	defer listMu.Unlock()
	seen := map[int]bool{}
	var out []procEntry
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil && len(out) < maxListed; err = windows.Process32Next(snap, &pe) {
		pid := int(pe.ProcessID)
		if pid == 0 {
			continue
		}
		e := procEntry{pid: pid, name: windows.UTF16ToString(pe.ExeFile[:])}
		seen[pid] = true
		if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)); err == nil {
			var creation, exit, kernel, user windows.Filetime
			if windows.GetProcessTimes(h, &creation, &exit, &kernel, &user) == nil {
				e.started = time.Unix(0, creation.Nanoseconds())
			}
			c, ok := listCache[pid]
			if !ok || !c.created.Equal(e.started) {
				c = listCacheEntry{created: e.started, path: imagePath(h), cmdline: commandLine(h)}
				listCache[pid] = c
			}
			e.path, e.cmdline = c.path, c.cmdline
			_ = windows.CloseHandle(h)
		}
		out = append(out, e)
	}
	for pid := range listCache {
		if !seen[pid] {
			delete(listCache, pid)
		}
	}
	return out, nil
}

func imagePath(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// commandLine reads the command line with NtQueryInformationProcess, retrying
// once with the size the call asks for.
func commandLine(h windows.Handle) string {
	size := uint32(1024)
	for try := 0; try < 2; try++ {
		buf := make([]byte, size)
		var need uint32
		err := windows.NtQueryInformationProcess(h, processCommandLine, unsafe.Pointer(&buf[0]), size, &need)
		if err == nil {
			us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
			if us.Buffer == nil || us.Length == 0 {
				return ""
			}
			return strings.TrimSpace(us.String())
		}
		if need <= size || need > 1<<20 {
			return ""
		}
		size = need
	}
	return ""
}

// ---- Windows services (read only) ----

// queryService reads state, start type and pid of a service from the Service
// Control Manager. It asks only for SC_MANAGER_CONNECT and
// SERVICE_QUERY_STATUS|SERVICE_QUERY_CONFIG, so a normal user can do it.
func queryService(name string) (serviceInfo, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return serviceInfo{}, err
	}
	defer windows.CloseServiceHandle(scm)
	np, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return serviceInfo{}, err
	}
	h, err := windows.OpenService(scm, np, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return serviceInfo{}, err
	}
	defer windows.CloseServiceHandle(h)
	return readService(h)
}

const servicesSupported = true

// readService converts the status and the configuration of an open service handle.
func readService(h windows.Handle) (serviceInfo, error) {
	svcHandle := &mgr.Service{Name: "", Handle: h}
	st, err := svcHandle.Query()
	if err != nil {
		return serviceInfo{}, err
	}
	info := serviceInfo{state: serviceStateName(st.State), pid: int(st.ProcessId)}
	if cfg, err := svcHandle.Config(); err == nil {
		info.startType = serviceStartType(cfg)
	}
	return info, nil
}

func serviceStateName(s svc.State) string {
	switch s {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start pending"
	case svc.StopPending:
		return "stop pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue pending"
	case svc.PausePending:
		return "pause pending"
	case svc.Paused:
		return "paused"
	}
	return "unknown"
}

func serviceStartType(c mgr.Config) string {
	switch c.StartType {
	case mgr.StartAutomatic:
		if c.DelayedAutoStart {
			return "automatic (delayed)"
		}
		return "automatic"
	case mgr.StartManual:
		return "manual"
	case mgr.StartDisabled:
		return "disabled"
	}
	return "other"
}
