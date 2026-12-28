//go:build windows

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Windows side of user_session. The service asks for the token of the
// logged-in user (WTSQueryUserToken, LocalSystem only, no password needed) and
// starts the app with it on that user's desktop. os/exec cannot name a
// desktop, so startInSession calls CreateProcessAsUser itself; everything after
// the start (job object, exit code, adoption) is the same as for other apps.

const (
	userDesktop    = `winsta0\default`
	errNoToken     = windows.Errno(1008)
	errNoSuchEntry = windows.Errno(1332) // ERROR_NONE_MAPPED
)

// startToken is the token a prepared command starts with.
type startToken struct {
	tok     windows.Token
	desktop bool // start on the user's desktop through startInSession
}

func setStartToken(cmd *exec.Cmd, st startToken) {
	if old, loaded := credTokens.Swap(cmd, st); loaded {
		_ = old.(startToken).tok.Close()
	}
}

// startPrepared starts cmd: on the user's desktop when it was prepared for one,
// otherwise as usual.
func startPrepared(cmd *exec.Cmd) error {
	if v, ok := credTokens.Load(cmd); ok && v.(startToken).desktop {
		return startInSession(cmd, v.(startToken).tok)
	}
	return cmd.Start()
}

func sessionOf(pid int) (uint32, error) {
	var id uint32
	err := windows.ProcessIdToSessionId(uint32(pid), &id)
	return id, err
}

// accountSID resolves an account name. A local account is looked up on this
// machine first, so a domain account with the same name is not taken for it.
func accountSID(name string) (*windows.SID, error) {
	a, err := common.ParseAccount(name)
	if err != nil {
		return nil, err
	}
	names := []string{a.String()}
	if a.Domain == "." {
		names = []string{a.User}
		if host, err := windows.ComputerName(); err == nil {
			names = []string{host + `\` + a.User, a.User}
		}
	}
	for _, n := range names {
		var sid *windows.SID
		if sid, _, _, err = windows.LookupSID("", n); err == nil {
			return sid, nil
		}
	}
	if errors.Is(err, errNoSuchEntry) {
		return nil, fmt.Errorf("there is no account %s on this host", a)
	}
	return nil, fmt.Errorf("look up account %s: %w", a, err)
}

func tokenIs(tok windows.Token, sid *windows.SID) bool {
	if sid == nil {
		return true // any user
	}
	u, err := tok.GetTokenUser()
	return err == nil && u.User.Sid.Equals(sid)
}

func listSessions() ([]userSession, error) {
	var first *windows.WTS_SESSION_INFO
	var n uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &first, &n); err != nil {
		return nil, err
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(first)))
	var out []userSession
	for _, s := range unsafe.Slice(first, n) {
		switch s.State {
		case windows.WTSActive:
			out = append(out, userSession{id: s.SessionID})
		case windows.WTSDisconnected:
			out = append(out, userSession{id: s.SessionID, rank: 1})
		}
	}
	return out, nil
}

// sessionToken returns the token of the wanted user's session. own is true when
// the daemon itself runs in a session of that user: the app then starts the
// usual way and there is no token.
func sessionToken(want string) (tok windows.Token, own bool, err error) {
	var sid *windows.SID
	who := "a user"
	if want != common.AnyUserSession {
		who = want
		if sid, err = accountSID(want); err != nil {
			return 0, false, fmt.Errorf("user_session: %w", err)
		}
	}
	if id, err := sessionOf(os.Getpid()); err == nil && id != 0 && tokenIs(windows.GetCurrentProcessToken(), sid) {
		return 0, true, nil
	}
	all, err := listSessions()
	if err != nil {
		return 0, false, fmt.Errorf("user_session: list the sessions: %w", err)
	}
	tokens := map[uint32]windows.Token{}
	var refused error
	id, found := pickSession(all, func(id uint32) bool {
		var t windows.Token
		if err := windows.WTSQueryUserToken(id, &t); err != nil {
			if !errors.Is(err, errNoToken) { // no token: the logon screen
				refused = err
			}
			return false
		}
		tokens[id] = t
		return tokenIs(t, sid)
	})
	for i, t := range tokens {
		if !found || i != id {
			_ = t.Close()
		}
	}
	switch {
	case found:
		return tokens[id], false, nil
	case errors.Is(refused, errPrivilegeNotHeld):
		return 0, false, fmt.Errorf("user_session: %w: only the pm2go service (LocalSystem) can start an app in the session of another user", refused)
	}
	return 0, false, fmt.Errorf("user_session: %s is %w; the app starts after the login", who, errNoUserSession)
}

// applySession prepares cmd to start in the session of the wanted user.
func applySession(cmd *exec.Cmd, c *credential) error {
	tok, own, err := sessionToken(c.session)
	if err != nil || own {
		return err
	}
	_ = enableStartPrivileges()
	userEnv, err := tok.Environ(false)
	if err != nil {
		_ = tok.Close()
		return fmt.Errorf("environment of the logged-in user: %w", err)
	}
	cmd.Env = mergeUserEnv(cmd.Env, userEnv, c.explicit)
	setStartToken(cmd, startToken{tok: tok, desktop: true})
	return nil
}

// envBlock is the environment in the form CreateProcess wants: sorted
// NAME=value strings, each ended by a zero, and one more zero.
func envBlock(env []string) ([]uint16, error) {
	env = append([]string(nil), env...)
	sort.SliceStable(env, func(i, j int) bool { return strings.ToUpper(env[i]) < strings.ToUpper(env[j]) })
	var b []uint16
	for _, kv := range env {
		if strings.ContainsRune(kv, 0) {
			return nil, errors.New("an environment variable contains a NUL character")
		}
		b = append(append(b, utf16.Encode([]rune(kv))...), 0)
	}
	if len(b) == 0 {
		b = append(b, 0)
	}
	return append(b, 0), nil
}

// startInSession is cmd.Start with a token and a desktop. It takes what the
// supervisor uses: Path, Args or CmdLine, Dir, Env, creation flags, and output to
// files (another writer gets no output). cmd.Wait and cmd.Process work as usual.
func startInSession(cmd *exec.Cmd, tok windows.Token) error {
	if cmd.Err != nil {
		return cmd.Err
	}
	if cmd.Process != nil {
		return errors.New("already started")
	}
	exe := cmd.Path
	if !filepath.IsAbs(exe) {
		var err error
		if exe, err = filepath.Abs(filepath.Join(cmd.Dir, exe)); err != nil {
			return err
		}
	}
	if p, err := exec.LookPath(exe); err == nil { // adds a missing .exe
		exe = p
	}
	line := windows.ComposeCommandLine(cmd.Args)
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT)
	if a := cmd.SysProcAttr; a != nil {
		flags |= a.CreationFlags
		if a.CmdLine != "" {
			line = a.CmdLine
		}
	}
	var dir *uint16
	exeP, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	lineP, err := windows.UTF16PtrFromString(line)
	if err != nil {
		return err
	}
	if cmd.Dir != "" {
		if dir, err = windows.UTF16PtrFromString(cmd.Dir); err != nil {
			return err
		}
	}
	env, err := envBlock(cmd.Environ())
	if err != nil {
		return err
	}
	desktop, err := windows.UTF16PtrFromString(userDesktop)
	if err != nil {
		return err
	}

	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	std := [3]*os.File{null, null, null}
	if f, ok := cmd.Stdout.(*os.File); ok && f != nil {
		std[1] = f
	}
	if f, ok := cmd.Stderr.(*os.File); ok && f != nil {
		std[2] = f
	}
	self := windows.CurrentProcess()
	handles := make([]windows.Handle, 3)
	for i, f := range std {
		if err := windows.DuplicateHandle(self, windows.Handle(f.Fd()), self, &handles[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return err
		}
		defer windows.CloseHandle(handles[i])
	}
	// only these three handles are inherited
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		return err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES // no SW_HIDE: a desktop program must show its window
	si.Desktop = desktop
	si.StdInput, si.StdOutput, si.StdErr = handles[0], handles[1], handles[2]

	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(tok, exeP, lineP, nil, nil, true, flags, &env[0], dir, &si.StartupInfo, &pi)
	runtime.KeepAlive(std)
	if err != nil {
		return &os.PathError{Op: "start in the user's session", Path: exe, Err: err}
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process) // open until FindProcess has its own handle, so the pid cannot be reused
	proc, err := os.FindProcess(int(pi.ProcessId))
	if err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		return err
	}
	cmd.Process = proc
	return nil
}

// runInSessionOf runs a short helper in the session of pid, as its logged-in
// user. handled is false when pid is in the daemon's own session, or its
// session has no user: the caller then runs the helper itself.
func runInSessionOf(ctx context.Context, pid int, cmd *exec.Cmd) (handled bool, err error) {
	theirs, err := sessionOf(pid)
	if err != nil {
		return false, nil
	}
	if own, err := sessionOf(os.Getpid()); err != nil || own == theirs {
		return false, nil
	}
	var tok windows.Token
	if err := windows.WTSQueryUserToken(theirs, &tok); err != nil {
		return false, nil
	}
	defer tok.Close()
	_ = enableStartPrivileges()
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if err := startInSession(cmd, tok); err != nil {
		return true, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return true, err
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return true, ctx.Err()
	}
}
