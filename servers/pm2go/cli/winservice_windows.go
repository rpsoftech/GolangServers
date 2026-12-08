//go:build windows

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// serviceWait bounds the waits for a state change of the service.
const serviceWait = 60 * time.Second

// runsAsWindowsService reports whether the Service Control Manager started this process.
func runsAsWindowsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// connectSCM opens the Service Control Manager with the rights startup needs.
func connectSCM() (*mgr.Mgr, error) {
	if !elevated() {
		return nil, errNotElevated
	}
	m, err := mgr.Connect()
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, errNotElevated
		}
		return nil, fmt.Errorf("connect to the Service Control Manager: %w", err)
	}
	return m, nil
}

// winServiceInstall registers (or updates) the service, starts it and waits
// until it runs. Running it twice is fine.
func winServiceInstall(spec winServiceSpec) error {
	m, err := connectSCM()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if err := prepareHome(); err != nil {
		return err
	}
	cfg := mgr.Config{
		ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, StartType: mgr.StartAutomatic, ErrorControl: mgr.ErrorNormal,
		DisplayName: spec.Display, Description: spec.Description, ServiceStartName: spec.Account,
	}
	s, err := m.OpenService(spec.Name)
	switch {
	case err == nil:
		defer s.Close()
		old, qerr := s.Config()
		if qerr != nil {
			return qerr
		}
		old.BinaryPathName = spec.BinaryPath() // keep the rest of the old config (account, dependencies), refresh what we own
		old.StartType, old.DisplayName, old.Description = cfg.StartType, cfg.DisplayName, cfg.Description
		if err := s.UpdateConfig(old); err != nil {
			return fmt.Errorf("update service %s: %w", spec.Name, err)
		}
		fmt.Printf("service %s already registered, configuration refreshed\n", spec.Name)
	case errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST):
		s, err = m.CreateService(spec.Name, spec.Exe, cfg, spec.Args...)
		if err != nil {
			return fmt.Errorf("create service %s: %w", spec.Name, err)
		}
		defer s.Close()
		fmt.Printf("registered service %s (starts automatically, runs as LocalSystem)\n", spec.Name)
	default:
		return fmt.Errorf("open service %s: %w", spec.Name, err)
	}
	actions := []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: spec.Restart[0]},
		{Type: mgr.ServiceRestart, Delay: spec.Restart[1]},
		{Type: mgr.ServiceRestart, Delay: spec.Restart[2]},
	}
	if err := s.SetRecoveryActions(actions, uint32(spec.ResetAfter.Seconds())); err != nil {
		return fmt.Errorf("set restart on failure: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil { // an exit with an error code counts as a failure too
		return fmt.Errorf("set restart on failure: %w", err)
	}
	if err := setServiceEnv(spec.Name, spec.Env); err != nil {
		return err
	}
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State != svc.Running {
		if err := s.Start(); err != nil {
			return fmt.Errorf("start service %s: %w", spec.Name, err)
		}
	}
	if err := waitState(s, svc.Running); err != nil {
		return fmt.Errorf("service %s did not reach Running (see %s): %w", spec.Name, common.DaemonLogFile(), err)
	}
	fmt.Printf("service %s is running\n", spec.Name)
	return nil
}

// winServiceRemove stops and deletes the service. Data in the pm2go directory stays.
func winServiceRemove(name string) error {
	m, err := connectSCM()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			fmt.Printf("service %s is not registered\n", name)
			return nil
		}
		return err
	}
	defer s.Close()
	if st, err := s.Query(); err == nil && st.State != svc.Stopped {
		if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return fmt.Errorf("stop service %s: %w", name, err)
		}
		if err := waitState(s, svc.Stopped); err != nil {
			return fmt.Errorf("service %s did not stop: %w", name, err)
		}
	}
	if err := s.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return fmt.Errorf("delete service %s: %w", name, err)
	}
	fmt.Printf("removed service %s (the data in %s is kept)\n", name, common.Home())
	return nil
}

// winServiceStatusCmd prints the state of the service (no elevation needed).
func winServiceStatusCmd(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to the Service Control Manager: %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			fmt.Printf("service %s is not registered (run `pm2go startup` in an elevated shell)\n", name)
			return nil
		}
		return err
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		return err
	}
	cfg, _ := s.Config()
	fmt.Printf("service %s: %s, pid %d, binary %s\n", name, stateName(st.State), st.ProcessId, cfg.BinaryPathName)
	return nil
}

func stateName(s svc.State) string {
	switch s {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "starting"
	case svc.StopPending:
		return "stopping"
	case svc.Running:
		return "running"
	}
	return fmt.Sprintf("state %d", s)
}

func waitState(s *mgr.Service, want svc.State) error {
	deadline := time.Now().Add(serviceWait)
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if want == svc.Running && st.State == svc.Stopped {
			return fmt.Errorf("the service stopped right after it started (exit code %d)", st.Win32ExitCode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("still %s after %s", stateName(st.State), serviceWait)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// setServiceEnv stores the environment of the service (REG_MULTI_SZ under the
// service key), or removes it when there is none.
func setServiceEnv(name string, env []string) error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+name, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open service registry key: %w", err)
	}
	defer k.Close()
	if len(env) == 0 {
		if err := k.DeleteValue("Environment"); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	return k.SetStringsValue("Environment", env)
}

// defaultHomeACL gives the data directory to SYSTEM and Administrators only: it
// holds the RPC socket, the agent key and the saved process definitions.
const defaultHomeACL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// prepareHome creates the pm2go directory. The default one (%ProgramData%\pm2go)
// is locked down; a directory chosen with PMGO_HOME is left to the administrator.
func prepareHome() error {
	home := common.Home()
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	if os.Getenv("PMGO_HOME") != "" {
		fmt.Printf("note: %s was chosen with PMGO_HOME; restrict its permissions to SYSTEM and Administrators yourself\n", home)
		return nil
	}
	sd, err := windows.SecurityDescriptorFromString(defaultHomeACL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(filepath.Clean(home), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("restrict %s to SYSTEM and Administrators: %w", home, err)
	}
	return common.EnsureDirs()
}

// runWindowsService runs fn as the service body. fn gets a channel that closes
// when the Service Control Manager asks the service to stop or the machine shuts down.
func runWindowsService(name string, fn func(stop <-chan struct{}) error) error {
	redirectOutputToLog()
	return svc.Run(name, &serviceBody{fn: fn})
}

// redirectOutputToLog sends stdout and stderr of the service to pm2go.log: a
// service has no console, and the daemon reports problems on stderr.
func redirectOutputToLog() {
	_ = common.EnsureDirs()
	f, err := os.OpenFile(common.DaemonLogFile(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	os.Stdout, os.Stderr = f, f
}

type serviceBody struct {
	fn func(stop <-chan struct{}) error
}

// stopWait is how long a stop control waits for the daemon to finish.
const stopWait = 30 * time.Second

func (b *serviceBody) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending, WaitHint: 15000}
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- b.fn(stop) }()
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				st <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				st <- svc.Status{State: svc.StopPending, WaitHint: uint32(stopWait / time.Millisecond)}
				close(stop)
				select {
				case err := <-done:
					if err != nil {
						fmt.Fprintln(os.Stderr, "pm2go: daemon ended with an error:", err)
					}
				case <-time.After(stopWait):
					fmt.Fprintln(os.Stderr, "pm2go: the daemon did not stop within", stopWait)
				}
				return false, 0
			}
		case err := <-done:
			// The daemon ended on its own: `pm2go kill` (no error, the service stays
			// stopped) or a failure (non-zero code, the recovery action restarts it).
			if err != nil {
				fmt.Fprintln(os.Stderr, "pm2go: daemon ended with an error:", err)
				return true, 1
			}
			return false, 0
		}
	}
}
