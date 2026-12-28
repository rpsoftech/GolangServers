package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// daemonStarted is when this daemon process began, for the report command.
var daemonStarted = time.Now()

// handleExtra serves the PM2 parity methods: reset, signal, env, report and
// trigger. handled is false for any other method.
func (s *server) handleExtra(req common.Request) (resp common.Response, handled bool) {
	switch req.Method {
	case common.MethodReset:
		var t common.TargetParams
		if err := json.Unmarshal(req.Params, &t); err != nil || t.Target == "" {
			return fail(errors.New("target is required")), true
		}
		infos, err := s.m.Reset(t.Target)
		if err != nil {
			return fail(err), true
		}
		return ok(infos), true
	case common.MethodSignal:
		var sp common.SignalParams
		if err := json.Unmarshal(req.Params, &sp); err != nil || sp.Target == "" {
			return fail(errors.New("target is required")), true
		}
		res, err := s.m.Signal(sp.Target, sp.Signal)
		if err != nil {
			return fail(err), true
		}
		return ok(res), true
	case common.MethodEnv:
		var ep common.EnvParams
		if err := json.Unmarshal(req.Params, &ep); err != nil || ep.Target == "" {
			return fail(errors.New("target is required")), true
		}
		res, err := s.m.Env(ep.Target, ep.ShowSecrets)
		if err != nil {
			return fail(err), true
		}
		return ok(res), true
	case common.MethodReport:
		return ok(common.ReportInfo{PID: os.Getpid(), UptimeMs: time.Since(daemonStarted).Milliseconds()}), true
	case common.MethodTrigger:
		var tp common.TriggerParams
		if err := json.Unmarshal(req.Params, &tp); err != nil || tp.Target == "" {
			return fail(errors.New("target is required")), true
		}
		res, err := s.m.CallAction(tp.Target, tp.Instance, tp.Action, tp.Args)
		if err != nil {
			return fail(err), true
		}
		if len(res) == 0 {
			res = json.RawMessage("null")
		}
		return ok(res), true
	}
	return common.Response{}, false
}

// Reset sets the restart and unstable restart counters of the matching
// processes to zero and returns their new state.
func (m *Manager) Reset(target string) ([]common.ProcessInfo, error) {
	procs, err := m.resolve(target)
	if err != nil {
		return nil, err
	}
	for _, p := range procs {
		p.mu.Lock()
		p.restarts, p.unstable = 0, 0
		p.mu.Unlock()
	}
	m.markDirty()
	return m.infos(procs), nil
}

// Env returns the environment each matching process is started with: the
// daemon's caller environment, the PMGO_* variables and the env of its
// config, sorted by key. Values of keys that look secret are masked unless
// showSecrets is set. Values are never logged.
func (m *Manager) Env(target string, showSecrets bool) ([]common.EnvResult, error) {
	procs, err := m.resolve(target)
	if err != nil {
		return nil, err
	}
	sort.Slice(procs, func(i, j int) bool { return procs[i].id < procs[j].id })
	out := make([]common.EnvResult, 0, len(procs))
	for _, p := range procs {
		p.mu.Lock()
		env := childEnv(p)
		r := common.EnvResult{ID: p.id, Instance: p.instance, Name: p.cfg.Name}
		p.mu.Unlock()
		r.Env = renderEnv(env, showSecrets)
		out = append(out, r)
	}
	return out, nil
}

// childEnv mirrors the environment Proc.buildCmd gives the child
// (interpreter defaults, base environment, PMGO_* identity variables, SDK socket, config env, later
// entries win). Caller holds p.mu. Keep it in step with buildCmd.
func childEnv(p *Proc) []string {
	env := append(interpreterEnv(runtime.GOOS, p.cfg), p.env...)
	env = append(env,
		fmt.Sprintf("%s=%s", common.EnvName, p.cfg.Name),
		fmt.Sprintf("%s=%d", common.EnvID, p.id),
		fmt.Sprintf("%s=%d", common.EnvInstance, p.instance),
		fmt.Sprintf("%s=%s", common.EnvNamespace, p.cfg.Namespace),
	)
	if sock := p.m.sdkSocket(); sock != "" {
		env = append(env, common.EnvSDKSocket+"="+sock)
	}
	if p.cfg.Listen != "" {
		env = append(env, common.EnvListen+"="+p.cfg.Listen)
	}
	for k, v := range p.cfg.Env {
		env = append(env, k+"="+v)
	}
	return env
}

// renderEnv deduplicates KEY=VALUE entries (the last one wins, as in exec),
// masks secrets unless show is set and sorts by key.
func renderEnv(env []string, show bool) []string {
	last := map[string]string{}
	for _, kv := range env {
		k, v, found := strings.Cut(kv, "=")
		if !found || k == "" {
			continue
		}
		last[k] = v
	}
	keys := make([]string, 0, len(last))
	for k := range last {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		v := last[k]
		if !show && common.IsSecretKey(k) {
			v = common.MaskedValue
		}
		out = append(out, k+"="+v)
	}
	return out
}
