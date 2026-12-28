package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// spawnSettleTimeout is how long StartBatch waits for the first process of an
// app to show whether it spawned. An app that is still launching when the
// time is up is not treated as failed.
var spawnSettleTimeout = 30 * time.Second

// previous is what an app looked like before a batch touched it.
type previous struct {
	name    string
	existed bool
	cfg     common.AppConfig
	env     []string
}

// checkBatch validates every config of a batch without creating anything and
// returns every problem. Host checks (files, PATH) belong to the CLI; the
// daemon checks what only it can: the user to run as, and the dependency
// graph together with the apps it already runs.
func (m *Manager) checkBatch(cfgs []common.AppConfig) []common.Problem {
	if len(cfgs) == 0 {
		return []common.Problem{{Msg: "no apps to start"}}
	}
	ps := common.Blocking(common.ValidateApps("", cfgs, false), false)
	for _, c := range cfgs {
		if c.RunAs != "" { // right system and a stored credential, before anything starts
			if err := runAsPreflight(c); err != nil {
				ps = append(ps, common.Problem{App: c.Name, Key: "run_as", Msg: err.Error()})
			}
			continue
		}
		key := "uid"
		if c.UserSession != "" {
			key = "user_session"
		}
		if _, err := resolveCred(c); err != nil {
			ps = append(ps, common.Problem{App: c.Name, Key: key, Msg: err.Error()})
		}
	}
	if len(ps) > 0 {
		return ps
	}
	inBatch := map[string]bool{}
	all := append([]common.AppConfig{}, cfgs...)
	for _, c := range cfgs {
		inBatch[c.Name] = true
	}
	m.mu.Lock()
	seen := map[string]bool{}
	for _, p := range m.procs {
		c, _ := p.config()
		if !inBatch[c.Name] && !seen[c.Name] {
			seen[c.Name] = true
			all = append(all, c)
		}
	}
	m.mu.Unlock()
	if _, err := common.StartOrder(all); err != nil {
		ps = append(ps, common.Problem{Key: "depends_on", Msg: err.Error()})
	}
	return ps
}

// StartBatch starts several apps as one unit. It validates all of them
// before creating a process. When an app cannot be started, the apps this
// batch created are stopped and removed again, apps that already existed get
// their old config back, and the error says what was undone.
func (m *Manager) StartBatch(sp common.StartBatchParams) ([]common.ProcessInfo, error) {
	if ps := m.checkBatch(sp.Configs); len(ps) > 0 {
		return nil, &common.ValidationError{Problems: ps}
	}
	cfgs, err := common.StartOrder(sp.Configs)
	if err != nil {
		return nil, err
	}
	var done []previous
	var out []common.ProcessInfo
	for _, c := range cfgs {
		prev := m.snapshotApp(c.Name)
		infos, err := m.Start(common.StartParams{Config: c, CLIEnv: sp.CLIEnv})
		if err == nil {
			done = append(done, prev)
			err = m.spawnResult(c, infos)
		}
		if err != nil {
			done = appendOnce(done, prev)
			return nil, fmt.Errorf("app %q failed: %v%s", c.Name, err, m.rollback(done))
		}
		out = append(out, infos...)
	}
	return out, nil
}

func appendOnce(done []previous, p previous) []previous {
	for _, d := range done {
		if d.name == p.name {
			return done
		}
	}
	return append(done, p)
}

// snapshotApp records the app as it is now.
func (m *Manager) snapshotApp(name string) previous {
	m.mu.Lock()
	defer m.mu.Unlock()
	ps := m.byName(name)
	if len(ps) == 0 {
		return previous{name: name}
	}
	cfg, _ := ps[0].config()
	ps[0].mu.Lock()
	env := ps[0].env
	ps[0].mu.Unlock()
	return previous{name: name, existed: true, cfg: cfg, env: env}
}

// rollback undoes a failed batch, newest first, and describes what it did.
func (m *Manager) rollback(done []previous) string {
	var removed, restored, failed []string
	for i := len(done) - 1; i >= 0; i-- {
		d := done[i]
		if !d.existed {
			if _, err := m.Delete(d.name); err != nil {
				failed = append(failed, fmt.Sprintf("%s (%v)", d.name, err))
			} else {
				removed = append(removed, d.name)
			}
			continue
		}
		if _, err := m.Start(common.StartParams{Config: d.cfg, CLIEnv: d.env}); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%v)", d.name, err))
		} else {
			restored = append(restored, d.name)
		}
	}
	msg := "; nothing else was started"
	if len(removed)+len(restored)+len(failed) > 0 {
		msg = "; rolled back:"
		if len(removed) > 0 {
			msg += " stopped and removed " + strings.Join(removed, ", ") + ";"
		}
		if len(restored) > 0 {
			msg += " restored the previous config of " + strings.Join(restored, ", ") + ";"
		}
		if len(failed) > 0 {
			msg += " could not undo " + strings.Join(failed, ", ") + ";"
		}
		msg = strings.TrimSuffix(msg, ";")
	}
	return msg
}

// spawnResult waits until the first process of the app shows whether the
// child spawned, and returns the spawn error when it did not. Apps with
// depends_on wait for others before they spawn, so they are not awaited.
func (m *Manager) spawnResult(c common.AppConfig, infos []common.ProcessInfo) error {
	if len(infos) == 0 || len(c.DependsOn) > 0 {
		return nil
	}
	target := strconv.Itoa(infos[0].ID)
	deadline := time.Now().Add(spawnSettleTimeout)
	for {
		ps, err := m.Describe(target)
		if err != nil || len(ps) == 0 {
			return errors.New("process vanished while starting")
		}
		p := ps[0]
		switch {
		case p.Status == common.StatusErrored || p.Status == common.StatusWaitingRestart:
			if p.Error != "" {
				return fmt.Errorf("first process did not start: %s", p.Error)
			}
			return nil // it ran and exited, not a spawn failure
		case p.PID > 0 || p.Status == common.StatusOnline || p.Status == common.StatusStopped:
			return nil
		}
		if time.Now().After(deadline) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ResurrectReport starts every valid app of the dump file that is not known
// yet. A corrupt or invalid entry is reported by index and name in problems
// and skipped; the others still start.
func (m *Manager) ResurrectReport() (infos []common.ProcessInfo, problems []string, err error) {
	b, err := os.ReadFile(common.DumpFile())
	if err != nil {
		return nil, nil, fmt.Errorf("read dump: %w (run save first)", err)
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(b, &raws); err != nil {
		return nil, nil, fmt.Errorf("parse dump: %w", err)
	}
	var cfgs []common.AppConfig
	for i, raw := range raws {
		var c common.AppConfig
		if err := json.Unmarshal(raw, &c); err != nil {
			var probe struct{ Name string }
			_ = json.Unmarshal(raw, &probe)
			problems = append(problems, fmt.Sprintf("dump entry %d (%s): %v", i+1, nameOrDash(probe.Name), err))
			continue
		}
		if bl := common.Blocking(common.ValidateApps("", []common.AppConfig{c}, false), false); len(bl) > 0 {
			for _, p := range bl {
				problems = append(problems, fmt.Sprintf("dump entry %d (%s): %s", i+1, nameOrDash(c.Name), p.String()))
			}
			continue
		}
		cfgs = append(cfgs, c)
	}
	if ordered, err := common.StartOrder(cfgs); err == nil { // dependencies first; a bad dump keeps the file order
		cfgs = ordered
	} else {
		problems = append(problems, err.Error())
	}
	for _, c := range cfgs {
		m.mu.Lock()
		exists := len(m.byName(c.Name)) > 0
		m.mu.Unlock()
		if exists {
			continue
		}
		started, err := m.Start(common.StartParams{Config: c})
		if err != nil {
			problems = append(problems, fmt.Sprintf("app %q: %v", c.Name, err))
			continue
		}
		infos = append(infos, started...)
	}
	return infos, problems, nil
}

func nameOrDash(n string) string {
	if n == "" {
		return "no name"
	}
	return n
}
