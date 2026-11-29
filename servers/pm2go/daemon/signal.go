package daemon

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// maxSignalNumber is the highest signal number accepted by number.
const maxSignalNumber = 31

// ParseSignal turns a user supplied signal into a signal number and a display
// name. Accepted are the names in the allow-list (HUP, SIGHUP, any case) and
// the numbers 1 to 31. Zero is refused: it is a liveness probe, not a signal.
func ParseSignal(s string) (syscall.Signal, string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, "", errors.New("signal is required")
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n < 1 || n > maxSignalNumber {
			return 0, "", fmt.Errorf("signal number %d is not allowed (use 1 to %d)", n, maxSignalNumber)
		}
		sig := syscall.Signal(n)
		return sig, signalName(sig), nil
	}
	name := strings.TrimPrefix(strings.ToUpper(s), "SIG")
	sig, ok := namedSignals[name]
	if !ok {
		return 0, "", fmt.Errorf("signal %q is not allowed (allowed: %s, or a number 1 to %d)", s, strings.Join(allowedSignalNames(), " "), maxSignalNumber)
	}
	return sig, "SIG" + name, nil
}

func signalName(sig syscall.Signal) string {
	for n, s := range namedSignals {
		if s == sig {
			return "SIG" + n
		}
	}
	return fmt.Sprintf("signal %d", int(sig))
}

func allowedSignalNames() []string {
	names := make([]string, 0, len(namedSignals))
	for n := range namedSignals {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Signal sends one signal to the process, not the process group, of every
// running process matching target. A stopped process is skipped; when no
// target process is running at all the call fails.
func (m *Manager) Signal(target, signal string) ([]common.SignalResult, error) {
	sig, name, err := ParseSignal(signal)
	if err != nil {
		return nil, err
	}
	procs, err := m.resolve(target)
	if err != nil {
		return nil, err
	}
	var out []common.SignalResult
	sent := 0
	var firstErr error
	for _, p := range procs {
		p.mu.Lock()
		r := common.SignalResult{ID: p.id, Instance: p.instance, Name: p.cfg.Name, PID: p.pid}
		running := p.done != nil && p.pid > 0 && p.status != common.StatusStopping
		p.mu.Unlock()
		if !running {
			r.PID, r.Skipped = 0, "not running"
			out = append(out, r)
			continue
		}
		if err := sendSignal(r.PID, sig); err != nil {
			r.Skipped = err.Error()
			if firstErr == nil {
				firstErr = fmt.Errorf("%s (pid %d): %w", r.Name, r.PID, err)
			}
		} else {
			r.Sent, r.Signal = true, name
			sent++
		}
		out = append(out, r)
	}
	if sent == 0 {
		if firstErr != nil {
			return out, firstErr
		}
		if len(procs) == 1 {
			return out, fmt.Errorf("%s is not running", procs[0].name())
		}
		return out, fmt.Errorf("no process matching %q is running", target)
	}
	return out, nil
}
