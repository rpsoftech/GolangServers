package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// envStopPID is set for the stop command: the pid of the process being stopped.
const envStopPID = "PMGO_PID"

// maxStopOutput caps the command output kept for the failure message.
const maxStopOutput = 2048

// requestStop starts the graceful part of a stop and returns at once; the
// caller then waits for the process and kills it after kill_timeout.
//
// Without stop_command that is the signal (SIGTERM, CTRL_BREAK_EVENT). With
// it, the command runs first and no signal is sent while it succeeds. When the
// command fails, cannot start or runs longer than kill_timeout, the signal is
// sent as a fallback. The returned cancel must be called once the process is
// gone: it ends a command still running and cancels a pending fallback.
func (p *Proc) requestStop(pid int, timeout time.Duration) (cancel func()) {
	p.mu.Lock()
	cfg, cred := p.cfg, p.runAs
	env := p.stopEnv(pid)
	p.mu.Unlock()
	if cfg.StopCommand == "" {
		signalGroup(pid, false)
		return func() {}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	go func() {
		var err error
		if cred == nil { // an app adopted after a daemon restart was not built here: resolve its account again
			cred, err = resolveCred(cfg)
		}
		if err == nil {
			err = runStopCommand(ctx, cfg, cred, env)
		}
		if err == nil || ctx.Err() == context.Canceled {
			return // stopped through the command, or the process is already gone
		}
		fmt.Fprintf(os.Stderr, "pm2go: %q: stop_command failed (%v), sending the stop signal\n", cfg.Name, err)
		signalGroup(pid, false)
	}()
	return cancel
}

// stopEnv is the environment of the stop command: the daemon environment, the
// app's env and the PMGO_* values. Caller holds p.mu.
func (p *Proc) stopEnv(pid int) []string {
	env := append([]string{}, p.env...)
	for k, v := range p.cfg.Env {
		env = append(env, k+"="+v)
	}
	return append(env,
		fmt.Sprintf("%s=%s", common.EnvName, p.cfg.Name),
		fmt.Sprintf("%s=%d", common.EnvID, p.id),
		fmt.Sprintf("%s=%d", common.EnvInstance, p.instance),
		fmt.Sprintf("%s=%s", common.EnvNamespace, p.cfg.Namespace),
		envStopPID+"="+strconv.Itoa(pid),
	)
}

// runStopCommand runs the stop command in the app's directory, as the app's
// user, and waits for it. ctx ends it (the whole kill_timeout is its budget).
func runStopCommand(ctx context.Context, cfg common.AppConfig, cred *credential, env []string) error {
	cmd := scriptCommand(cfg.StopCommand)
	cmd.Dir, cmd.Env = cfg.Cwd, env
	var out limitedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	setProcAttr(cmd)
	if cred != nil {
		if err := applyCred(cmd, cred); err != nil {
			return err
		}
		defer releaseCred(cmd) // run_as: the logon token is only needed to create the process
	}
	if err := startPrepared(cmd); err != nil {
		return startHint(cmd, err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		if err != nil {
			if o := strings.TrimSpace(out.String()); o != "" {
				return fmt.Errorf("%w: %s", err, o)
			}
		}
		return err
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-waited
		return ctx.Err()
	}
}

// limitedBuffer keeps the first maxStopOutput bytes written to it.
type limitedBuffer struct{ b bytes.Buffer }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxStopOutput - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string { return l.b.String() }
