//go:build windows

package daemon

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Windows side of run_as (issue #231). The password is sealed with DPAPI in
// machine scope; the directory that holds the files is limited to SYSTEM and
// Administrators. The child starts with a primary token from LogonUser, which
// makes os/exec call CreateProcessAsUser. Everything after the start (the
// suspended start, the job object, CTRL_BREAK_EVENT) is the same as for an
// app without run_as. See docs/knowledge-base/pm2go-run-as.md.

// credPlatform is false: uid and gid never work on Windows. run_as does not
// depend on it.
const credPlatform = false

var (
	modAdvapi32  = windows.NewLazySystemDLL("advapi32.dll")
	procLogonUsr = modAdvapi32.NewProc("LogonUserW")
)

const (
	logon32Batch            = 4
	logon32Service          = 5
	logon32ProviderDefault  = 0
	errLogonTypeNotGranted  = windows.Errno(1385)
	errLogonFailure         = windows.Errno(1326)
	errAccountRestriction   = windows.Errno(1327)
	errAccountDisabled      = windows.Errno(1331)
	errAccountLockedOut     = windows.Errno(1909)
	errPasswordMustChange   = windows.Errno(1907)
	errPrivilegeNotHeld     = windows.Errno(1314)
	errPasswordExpiredLogon = windows.Errno(1330)
)

func platformSealer() credSealer { return dpapiSealer{} }

type dpapiSealer struct{}

func blobOf(b []byte) windows.DataBlob {
	if len(b) == 0 {
		return windows.DataBlob{}
	}
	return windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func takeBlob(out windows.DataBlob) []byte {
	if out.Data == nil {
		return nil
	}
	view := unsafe.Slice(out.Data, out.Size)
	b := append([]byte(nil), view...)
	zero(view) // the system's copy holds the plain text after a decrypt
	_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return b
}

func (dpapiSealer) seal(plain, entropy []byte) ([]byte, error) {
	in, ent := blobOf(plain), blobOf(entropy)
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, &ent, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN|windows.CRYPTPROTECT_LOCAL_MACHINE, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func (dpapiSealer) open(sealed, entropy []byte) ([]byte, error) {
	in, ent := blobOf(sealed), blobOf(entropy)
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, &ent, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

// platformSecureDir gives the directory a protected DACL (no inherited
// entries) that allows only SYSTEM and the Administrators group. Files made in
// it inherit that.
func platformSecureDir(dir string) error {
	sd, err := windows.SecurityDescriptorFromString("D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// logonUser logs the account on and returns a primary token. A batch logon
// comes first (what the task scheduler uses); when the account lacks that
// right, a service logon is tried. The error never contains the password.
func logonUser(a common.Account, password []byte) (windows.Token, error) {
	user, err := windows.UTF16PtrFromString(a.User)
	if err != nil {
		return 0, err
	}
	var domain *uint16 // a user principal name carries its domain
	if a.Domain != "" {
		if domain, err = windows.UTF16PtrFromString(a.Domain); err != nil {
			return 0, err
		}
	}
	pw, err := windows.UTF16FromString(string(password))
	if err != nil {
		return 0, err
	}
	defer func() {
		for i := range pw {
			pw[i] = 0
		}
	}()
	var lastErr error
	for _, typ := range []uintptr{logon32Batch, logon32Service} {
		var tok windows.Token
		r, _, e := procLogonUsr.Call(uintptr(unsafe.Pointer(user)), uintptr(unsafe.Pointer(domain)),
			uintptr(unsafe.Pointer(&pw[0])), typ, logon32ProviderDefault, uintptr(unsafe.Pointer(&tok)))
		if r != 0 {
			return tok, nil
		}
		lastErr = e
		if !errors.Is(e, errLogonTypeNotGranted) {
			break
		}
	}
	return 0, logonError(a, lastErr)
}

func logonError(a common.Account, err error) error {
	why := err.Error()
	switch {
	case errors.Is(err, errLogonFailure):
		why = "the user name or the stored password is wrong (run `pm2go credential set` again)"
	case errors.Is(err, errLogonTypeNotGranted):
		why = `the account may not log on as a batch job or as a service ("Log on as a batch job" in the local security policy)`
	case errors.Is(err, errAccountDisabled):
		why = "the account is disabled"
	case errors.Is(err, errAccountLockedOut):
		why = "the account is locked out"
	case errors.Is(err, errAccountRestriction), errors.Is(err, errPasswordMustChange), errors.Is(err, errPasswordExpiredLogon):
		why = "the account policy refuses the logon (password expired, must change, or a restriction): " + err.Error()
	}
	return fmt.Errorf("log %s on: %s", a, why)
}

func verifyLogon(a common.Account, password []byte) error {
	tok, err := logonUser(a, password)
	if err != nil {
		return err
	}
	_ = tok.Close()
	return nil
}

var (
	privOnce sync.Once
	privErr  error
)

// enableStartPrivileges turns on the two privileges CreateProcessAsUser needs
// in the daemon's own token. LocalSystem holds them; an administrator
// does not, which shows as ERROR_PRIVILEGE_NOT_HELD at the start.
func enableStartPrivileges() error {
	privOnce.Do(func() {
		var tok windows.Token
		if privErr = windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); privErr != nil {
			return
		}
		defer tok.Close()
		for _, name := range []string{"SeAssignPrimaryTokenPrivilege", "SeIncreaseQuotaPrivilege"} {
			var luid windows.LUID
			p, _ := windows.UTF16PtrFromString(name)
			if err := windows.LookupPrivilegeValue(nil, p, &luid); err != nil {
				continue
			}
			tp := windows.Tokenprivileges{PrivilegeCount: 1}
			tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
			_ = windows.AdjustTokenPrivileges(tok, false, &tp, uint32(unsafe.Sizeof(tp)), nil, nil)
		}
	})
	return privErr
}

// credTokens holds the logon token of each prepared command until it started.
var credTokens sync.Map // *exec.Cmd -> startToken

// applyCred prepares cmd to start as the account of run_as: the logon token
// goes into SysProcAttr.Token (os/exec then calls CreateProcessAsUser) and the
// per-user environment variables come from the account. The caller calls
// releaseCred once the command started or was given up.
var applyCred = func(cmd *exec.Cmd, c *credential) error {
	if c != nil && c.session != "" {
		return applySession(cmd, c)
	}
	if c == nil || c.winAccount == "" {
		return errors.New("uid and gid are not supported on Windows (use run_as)")
	}
	a, err := common.ParseAccount(c.winAccount)
	if err != nil {
		return err
	}
	pw, err := loadCredential(a)
	if err != nil {
		return err
	}
	defer zero(pw)
	tok, err := logonUser(a, pw)
	if err != nil {
		return err
	}
	_ = enableStartPrivileges()
	userEnv, err := tok.Environ(false)
	if err != nil {
		_ = tok.Close()
		return fmt.Errorf("environment of %s: %w", a, err)
	}
	cmd.Env = mergeUserEnv(cmd.Env, userEnv, c.explicit)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = syscall.Token(tok)
	setStartToken(cmd, startToken{tok: tok})
	return nil
}

func releaseCredPlatform(cmd *exec.Cmd) {
	if v, ok := credTokens.LoadAndDelete(cmd); ok {
		_ = v.(startToken).tok.Close()
	}
}

// startHint explains the error of a start that used a token.
func startHint(cmd *exec.Cmd, err error) error {
	if err == nil || cmd.SysProcAttr == nil || cmd.SysProcAttr.Token == 0 {
		return err
	}
	if errors.Is(err, errPrivilegeNotHeld) {
		return fmt.Errorf("%w: starting a process as another account needs the privileges "+
			"SeAssignPrimaryTokenPrivilege and SeIncreaseQuotaPrivilege; run the pm2go daemon as the service (LocalSystem)", err)
	}
	return err
}
