//go:build windows

package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Job Objects: every supervised process runs in a job of its own with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so
//   - stop (after the graceful attempt and kill_timeout) ends the whole process
//     tree with one TerminateJobObject, grandchildren included;
//   - when the daemon dies without a clean exit, Windows closes its job handles
//     and kills the trees (no orphans);
//   - when the main process exits, the job is closed and leftover descendants
//     end with it.
// A clean daemon exit (service stop, upgrade) clears the flag first
// (releaseJobs), so the next daemon adopts the running processes.

type winJob struct{ h windows.Handle }

var (
	jobMu sync.Mutex
	jobs  = map[int]*winJob{}

	ntdll            = windows.NewLazySystemDLL("ntdll.dll")
	procNtResumeProc = ntdll.NewProc("NtResumeProcess")
)

// processSuspendResume is PROCESS_SUSPEND_RESUME, which x/sys does not name.
const processSuspendResume = 0x0800

func newJob() (*winJob, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	j := &winJob{h: h}
	if err := j.setKillOnClose(true); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return j, nil
}

func (j *winJob) setKillOnClose(on bool) error {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if on {
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	}
	_, err := windows.SetInformationJobObject(j.h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return err
}

// assign puts the process with this pid in the job.
func (j *winJob) assign(pid int) error {
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ph)
	return windows.AssignProcessToJobObject(j.h, ph)
}

func jobOf(pid int) *winJob {
	jobMu.Lock()
	defer jobMu.Unlock()
	return jobs[pid]
}

func setJob(pid int, j *winJob) {
	jobMu.Lock()
	old := jobs[pid]
	jobs[pid] = j
	jobMu.Unlock()
	if old != nil {
		windows.CloseHandle(old.h)
	}
}

// forgetJob closes the job of a process that has exited. Closing it ends any
// descendant the process left behind.
func forgetJob(pid int) {
	jobMu.Lock()
	j := jobs[pid]
	delete(jobs, pid)
	jobMu.Unlock()
	if j != nil {
		windows.CloseHandle(j.h)
	}
}

// releaseJobs lets the children outlive this daemon: the next daemon adopts them.
func releaseJobs() {
	jobMu.Lock()
	defer jobMu.Unlock()
	for _, j := range jobs {
		_ = j.setKillOnClose(false)
	}
}

// startCmd starts cmd suspended, puts the new process in its job and only then
// lets it run, so no descendant can be created outside the job. When the
// process cannot join a job (it already is in one that forbids nesting), it
// runs without one and stop falls back to walking the process tree.
func startCmd(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	defer releaseCred(cmd) // the token of run_as or user_session is only needed to create the process
	if err := startPrepared(cmd); err != nil {
		return startHint(cmd, err)
	}
	pid := cmd.Process.Pid
	if j, err := newJob(); err != nil {
		fmt.Fprintf(os.Stderr, "pm2go: job object for pid %d: %v (stop will walk the process tree)\n", pid, err)
	} else if err := j.assign(pid); err != nil {
		fmt.Fprintf(os.Stderr, "pm2go: pid %d cannot join a job object: %v (stop will walk the process tree)\n", pid, err)
		windows.CloseHandle(j.h)
	} else {
		setJob(pid, j)
	}
	if err := resumeProcess(pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		forgetJob(pid)
		return fmt.Errorf("resume pid %d: %w", pid, err)
	}
	return nil
}

func resumeProcess(pid int) error {
	h, err := windows.OpenProcess(processSuspendResume, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if r, _, _ := procNtResumeProc.Call(uintptr(h)); r != 0 {
		return fmt.Errorf("NtResumeProcess status 0x%X", r)
	}
	return nil
}

// attachAdopted puts a process found again after a daemon restart, and the
// descendants it already has, in a new job. They stay in the job of the previous daemon too (nested jobs, Windows 8
// and later); when that fails, stop walks the process tree instead.
func attachAdopted(pid int) {
	j, err := newJob()
	if err != nil {
		return
	}
	if err := j.assign(pid); err != nil {
		windows.CloseHandle(j.h)
		fmt.Fprintf(os.Stderr, "pm2go: adopted pid %d cannot join a job object: %v\n", pid, err)
		return
	}
	// Processes it started before the new job existed are not members of it:
	// add the ones that are still running, so stop ends them too.
	for _, d := range descendantsOf(pid, processParents())[1:] {
		_ = j.assign(d)
	}
	setJob(pid, j)
}

// jobMembers lists the processes in the job of an app, or nil without a job.
func jobMembers(pid int) []int {
	jobMu.Lock() // held during the query: forgetJob closes the handle
	defer jobMu.Unlock()
	j := jobs[pid]
	if j == nil {
		return nil
	}
	const room = 1024 // more members than this are not counted
	var list struct {
		assigned, listed uint32
		ids              [room]uintptr
	}
	err := windows.QueryInformationJobObject(j.h, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil)
	if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
		return nil
	}
	out := make([]int, 0, list.listed)
	for _, id := range list.ids[:min(list.listed, room)] {
		out = append(out, int(id))
	}
	return out
}

// killTree ends the process and everything it started.
func killTree(pid int) {
	if j := jobOf(pid); j != nil {
		if err := windows.TerminateJobObject(j.h, 1); err == nil {
			return
		}
	}
	for _, p := range descendantsOf(pid, processParents()) {
		terminatePID(p)
	}
}

func terminatePID(pid int) {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return
	}
	_ = windows.TerminateProcess(h, 1)
	_ = windows.CloseHandle(h)
}

// processParents lists every process with its parent id from one snapshot.
func processParents() []procParent {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var out []procParent
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		out = append(out, procParent{int(pe.ProcessID), int(pe.ParentProcessID)})
	}
	return out
}

// isTransientFSError reports a sharing or lock violation, which an antivirus
// scan or a search indexer causes for a few milliseconds.
func isTransientFSError(err error) bool {
	var en syscall.Errno
	if !errors.As(err, &en) {
		return false
	}
	switch en {
	case windows.ERROR_SHARING_VIOLATION, windows.ERROR_LOCK_VIOLATION, windows.ERROR_ACCESS_DENIED:
		return true
	}
	return false
}

// scriptCommand runs a command line that holds spaces and no separate
// arguments through cmd.exe, which parses the line itself.
func scriptCommand(line string) *exec.Cmd {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `/d /s /c "` + line + `"`}
	return cmd
}

// windowsCommand builds the command for a .bat, .cmd or .ps1 file, and nil for
// anything else (an .exe runs directly).
func windowsCommand(script string, args []string) *exec.Cmd {
	if isBatchScript(script) {
		cmd := exec.Command("cmd.exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: batchCmdLine(script, args)}
		return cmd
	}
	if exe, pre := windowsInterpreter(script); exe != "" {
		return exec.Command(exe, append(append(append([]string{}, pre...), script), args...)...)
	}
	return nil
}
