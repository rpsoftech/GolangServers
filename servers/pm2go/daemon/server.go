package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// restartDelay is how long an update waits between swapping the binary and
// restarting, so the reply to the caller and the status to the hub are sent.
var restartDelay = 700 * time.Millisecond

// Options tune daemon startup.
type Options struct {
	Resurrect bool
	// Version is the running version string (cli.Version); the updater needs it.
	Version string
	// OnReady runs after the manager exists, before serving. The agent uses it
	// to install hooks. The returned func is called on link changes.
	OnReady func(*Manager) (onLink func(), onStop func())
	// MetricsListen is the optional Prometheus endpoint (metrics.go): a loopback
	// address or unix:/path. Empty = off.
	MetricsListen string
	// SampleInterval is how often host and process usage is sampled (0 = 2 s).
	SampleInterval time.Duration
	// Mounts chooses the mount points reported in the host metrics (hostmetrics_proc.go).
	Mounts MountFilter
	// Stop, when closed, ends the daemon like SIGTERM does: the applications keep
	// running. The Windows service uses it for the Stop control (winsvc_windows.go in cli).
	Stop <-chan struct{}
}

// Run starts the daemon and blocks until shutdown.
func Run(opts Options) error {
	if err := common.EnsureDirs(); err != nil {
		return err
	}
	sock := common.SocketPath()
	if c, err := net.Dial("unix", sock); err == nil {
		c.Close()
		return errors.New("daemon already running")
	}
	restartReq := make(chan struct{}, 1)
	upd := NewUpdater(UpdaterDeps{Version: opts.Version, Restart: func() {
		// Let the RPC reply and the last status message leave first.
		time.AfterFunc(restartDelay, func() {
			select {
			case restartReq <- struct{}{}:
			default:
			}
		})
	}})
	// An update that was installed but never became healthy is counted, and
	// rolled back after maxPendingAttempts starts, before anything is opened.
	if restart, err := upd.Recover(); err != nil {
		fmt.Fprintln(os.Stderr, "pm2go: update recovery:", err)
	} else if restart {
		fmt.Fprintln(os.Stderr, "pm2go: the new version did not start healthy; restarting the previous one")
		return execSelf(upd.d.ExePath)
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	_ = os.Chmod(sock, 0o600)
	ourSock, _ := os.Stat(sock)
	myPid := fmt.Sprint(os.Getpid())
	_ = os.WriteFile(common.PidFile(), []byte(myPid), 0o644)

	m := NewManager()
	quit := make(chan struct{})
	m.upd.Store(upd)
	s := &server{m: m, quit: quit}
	var onStop func()
	if opts.OnReady != nil {
		s.onLink, onStop = opts.OnReady(m)
	}
	monCtx, monCancel := context.WithCancel(context.Background())
	m.sampler.SetMountFilter(opts.Mounts)
	go m.RunMonitor(monCtx, ClampSampleInterval(opts.SampleInterval))
	if opts.MetricsListen != "" {
		stopMetrics, err := m.ServeMetrics(opts.MetricsListen, opts.Version)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pm2go: metrics endpoint:", err)
		} else {
			defer stopMetrics()
		}
	}
	// Take over the processes of a previous daemon before anything else
	// starts, so resurrect only adds what is really missing.
	if n := m.Adopt(); n > 0 {
		fmt.Fprintf(os.Stderr, "pm2go: adopted %d running process(es)\n", n)
	}
	// The SDK socket opens after adoption: apps that survived a daemon
	// restart reconnect to it and must find their process again.
	if err := m.ServeSDK(common.SDKSocketPath()); err != nil {
		fmt.Fprintln(os.Stderr, "pm2go: sdk socket:", err)
	}
	m.EnableState(monCtx)
	if opts.Resurrect {
		if _, err := m.Resurrect(); err != nil {
			fmt.Fprintln(os.Stderr, "pm2go: resurrect:", err)
		}
	}
	upd.MarkLoaded()
	go upd.RunGate(monCtx, time.Second)
	go upd.RunAuto(monCtx, time.Minute)

	// SIGINT and SIGTERM mean the daemon goes away (upgrade, restart): the
	// applications keep running and the next daemon adopts them. Only the
	// kill method stops them.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	var killed, restarting atomic.Bool
	go func() {
		select {
		case <-sigs:
		case <-opts.Stop:
		case <-quit:
			killed.Store(true)
		case <-restartReq:
			restarting.Store(true)
		}
		ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			break
		}
		go s.serve(conn)
	}
	monCancel()
	m.CloseSDK()
	if onStop != nil {
		onStop()
	}
	if killed.Load() {
		m.DisableState() // stop writing first: the next daemon must start empty
		m.StopAll()
	} else {
		releaseJobs()  // Windows: the job objects must not end the applications with this daemon
		m.persistNow() // leave the applications running for the next daemon
	}
	// Closing the listener already unlinked our socket. A replacement daemon
	// (started as soon as the old one stops answering) may have created its own
	// socket and pid file at the same paths by now, so only remove what is
	// still ours.
	if st, err := os.Stat(sock); err == nil && ourSock != nil && os.SameFile(st, ourSock) {
		_ = os.Remove(sock)
	}
	if b, err := os.ReadFile(common.PidFile()); err == nil && strings.TrimSpace(string(b)) == myPid {
		_ = os.Remove(common.PidFile())
	}
	if restarting.Load() {
		// An update replaced the binary: start it in this process's place.
		// The applications keep running and the new daemon adopts them.
		if err := execSelf(upd.d.ExePath); err != nil {
			if errors.Is(err, ErrServiceRestart) {
				return err // the service manager starts the new binary
			}
			// The new binary cannot be started: put the old one back.
			if rerr := upd.restorePrev(); rerr == nil {
				upd.recordRollback(&pendingUpdate{From: opts.Version}, fmt.Errorf("could not start the new binary: %w", err), true)
				os.Remove(common.UpdatePendingFile())
				return execSelf(upd.d.ExePath)
			}
			return err
		}
	}
	return nil
}

type server struct {
	m      *Manager
	quit   chan struct{}
	onLink func()
}

func (s *server) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	enc := json.NewEncoder(conn)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var req common.Request
		var resp common.Response
		if err := json.Unmarshal(line, &req); err != nil {
			resp = common.Response{Error: "bad request: " + err.Error()}
		} else {
			resp = s.handle(req)
		}
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func ok(v any) common.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return common.Response{Error: err.Error()}
	}
	return common.Response{OK: true, Data: b}
}

func fail(err error) common.Response { return common.Response{Error: err.Error()} }

func (s *server) handle(req common.Request) common.Response {
	var target common.TargetParams
	needTarget := func() error {
		if err := json.Unmarshal(req.Params, &target); err != nil || target.Target == "" {
			return errors.New("target is required")
		}
		return nil
	}
	switch req.Method {
	case common.MethodPing:
		return ok(map[string]int{"pid": os.Getpid()})
	case common.MethodSystem:
		return ok(s.m.System())
	case common.MethodList:
		return ok(s.m.List())
	case common.MethodStart:
		var sp common.StartParams
		if err := json.Unmarshal(req.Params, &sp); err != nil {
			return fail(err)
		}
		infos, err := s.m.Start(sp)
		if err != nil {
			return fail(err)
		}
		return ok(infos)
	case common.MethodScale:
		var sp common.ScaleParams
		if err := json.Unmarshal(req.Params, &sp); err != nil {
			return fail(err)
		}
		infos, err := s.m.Scale(sp.Name, sp.Count)
		if err != nil {
			return fail(err)
		}
		return ok(infos)
	case common.MethodStop, common.MethodRestart, common.MethodReload, common.MethodDelete, common.MethodDescribe:
		if err := needTarget(); err != nil {
			return fail(err)
		}
		var infos []common.ProcessInfo
		var err error
		switch req.Method {
		case common.MethodStop:
			infos, err = s.m.Stop(target.Target)
		case common.MethodRestart:
			infos, err = s.m.Restart(target.Target)
		case common.MethodReload:
			infos, err = s.m.Reload(target.Target)
		case common.MethodDelete:
			infos, err = s.m.Delete(target.Target)
		default:
			infos, err = s.m.Describe(target.Target)
		}
		if err != nil {
			return fail(err)
		}
		return ok(infos)
	case common.MethodFlush:
		if err := needTarget(); err != nil {
			return fail(err)
		}
		if err := s.m.Flush(target.Target); err != nil {
			return fail(err)
		}
		return ok(nil)
	case common.MethodSave:
		n, err := s.m.Save()
		if err != nil {
			return fail(err)
		}
		return ok(map[string]int{"saved": n})
	case common.MethodResurrect:
		infos, problems, err := s.m.ResurrectReport()
		if err != nil {
			return fail(err)
		}
		r := ok(infos)
		r.Warnings = problems
		return r
	case common.MethodStartBatch:
		var sp common.StartBatchParams
		if err := json.Unmarshal(req.Params, &sp); err != nil {
			return fail(err)
		}
		infos, err := s.m.StartBatch(sp)
		if err != nil {
			return fail(err)
		}
		return ok(infos)
	case common.MethodLink:
		if s.onLink != nil {
			s.onLink()
		}
		return ok(nil)
	case common.MethodKill:
		go func() { close(s.quit) }()
		return ok(nil)
	}
	if r, handled := s.handleUpdate(req); handled {
		return r
	}
	if r, handled := s.handleExtra(req); handled {
		return r
	}
	return common.Response{Error: "unknown method " + req.Method}
}
