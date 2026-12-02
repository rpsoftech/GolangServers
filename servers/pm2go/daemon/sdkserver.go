package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// The SDK server is the daemon's side of the transport apps use to talk to
// pm2go: a unix socket, newline-delimited JSON, one connection per managed
// process. The protocol is documented in docs/knowledge-base/pm2go-sdk-protocol.md.
// Message types are dispatched through a handler registry (sdkHandlers), so a
// new feature (tracing, profiling) adds a type with one registration.

const (
	sdkMaxLine         = 1 << 20 // longest line accepted in either direction
	sdkMaxMetrics      = 200     // metric names kept per process
	sdkMaxMetricName   = 160     // bytes; the Go SDK adds up to ".count" to names of at most 128
	sdkMaxActions      = 100
	sdkMaxActionName   = 128
	sdkMaxActionDesc   = 500
	sdkMaxActionArgs   = 20
	sdkMaxErrMessage   = 8 << 10
	sdkMaxErrStack     = 32 << 10
	sdkHelloWait       = 10 * time.Second
	sdkWriteWait       = 10 * time.Second
	sdkNoticeEvery     = 10 * time.Second // at most one rate-limit notice per connection and type
	defaultActionWait  = 30 * time.Second
	sdkProtocolVersion = 1
)

// sdkHandler processes one message type. raw is the whole line. Returning an
// error sends a warning notice to the app and keeps the connection.
type sdkHandler struct {
	fn     func(c *sdkConn, raw []byte) error
	burst  int     // messages allowed at once
	perSec float64 // sustained messages per second
}

type sdkServer struct {
	m    *Manager
	path string
	ln   net.Listener

	actionWait  time.Duration // how long an action call waits for the app
	profileWait time.Duration // extra time a profile capture may take beyond its duration, 0 = default

	mu       sync.Mutex
	conns    map[*sdkConn]struct{}
	handlers map[string]sdkHandler
	closed   bool
	wg       sync.WaitGroup
}

// sdkSocketMode is 0666 where the OS names the peer's pid: apps started as
// another user (uid/gid) must be able to connect, and authenticate then checks
// the peer pid against the managed processes, so a foreign user gets nothing.
// Elsewhere the pid in the hello is trusted, so the socket stays 0600.
var sdkSocketMode = func() os.FileMode {
	if peerPIDSupported {
		return 0o666
	}
	return 0o600
}()

// ServeSDK starts the SDK server on a unix socket at path (see sdkSocketMode) and
// from then on exports it to children as PMGO_SDK_SOCKET. It must run before
// the processes that should use it are spawned.
func (m *Manager) ServeSDK(path string) error {
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	_ = os.Chmod(path, sdkSocketMode)
	s := &sdkServer{m: m, path: path, ln: ln, actionWait: defaultActionWait,
		conns: map[*sdkConn]struct{}{}, handlers: map[string]sdkHandler{}}
	s.registerBuiltins()
	s.registerProfile()
	if !m.sdk.CompareAndSwap(nil, s) {
		ln.Close()
		return errors.New("sdk server already running")
	}
	go s.accept()
	return nil
}

// CloseSDK stops the SDK server and drops every app connection.
func (m *Manager) CloseSDK() {
	s := m.sdk.Swap(nil)
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	conns := make([]*sdkConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	s.ln.Close()
	for _, c := range conns {
		c.close()
	}
	s.wg.Wait()
	_ = os.Remove(s.path)
}

// SetAppErrorHook registers the receiver of error reports; it must not block.
func (m *Manager) SetAppErrorHook(f func(common.AppError)) {
	m.hookMu.Lock()
	m.onAppErr = f
	m.hookMu.Unlock()
}

func (m *Manager) appErrorHook() func(common.AppError) {
	m.hookMu.RLock()
	defer m.hookMu.RUnlock()
	return m.onAppErr
}

// sdkSocket is the path exported to children, "" while the server is off.
func (m *Manager) sdkSocket() string {
	if s := m.sdk.Load(); s != nil {
		return s.path
	}
	return ""
}

// handle registers (or replaces) the handler of a message type.
func (s *sdkServer) handle(typ string, burst int, perSec float64, fn func(*sdkConn, []byte) error) {
	s.mu.Lock()
	s.handlers[typ] = sdkHandler{fn: fn, burst: burst, perSec: perSec}
	s.mu.Unlock()
}

func (s *sdkServer) registerBuiltins() {
	s.handle("metrics", 10, 1, (*sdkConn).onMetrics)
	s.handle("error", 20, 5, (*sdkConn).onError)
	s.handle("action_register", 5, 0.5, (*sdkConn).onActionRegister)
	s.handle("action_result", 100, 100, (*sdkConn).onActionResult)
	s.registerTrace() // sdktrace.go
}

func (s *sdkServer) accept() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(conn)
		}()
	}
}

// ---- one connection ----

type sdkConn struct {
	s    *sdkServer
	conn net.Conn
	proc *Proc
	done chan struct{}
	once sync.Once

	wmu sync.Mutex // serialises writes

	mu      sync.Mutex // everything below
	vals    map[string]float64
	types   map[string]string
	actions []common.ActionInfo
	pending map[string]chan actionReply
	seq     int
	lim     map[string]*bucket
	noticed map[string]time.Time
	prof    *profileJob // profile capture in flight (sdkprofile.go)
}

type actionReply struct {
	ok     bool
	result json.RawMessage
	err    string
}

// bucket is a token bucket.
type bucket struct {
	tokens, burst, perSec float64
	last                  time.Time
}

func (b *bucket) allow(now time.Time) bool {
	b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.perSec)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (c *sdkConn) close() {
	c.once.Do(func() {
		close(c.done)
		c.conn.Close()
	})
}

func (c *sdkConn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.sendRaw(append(b, '\n'))
}

func (c *sdkConn) sendRaw(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.conn.SetWriteDeadline(time.Now().Add(sdkWriteWait))
	_, err := c.conn.Write(b)
	return err
}

// notice tells the app about a problem. A fatal notice is followed by a close.
func (c *sdkConn) notice(code, msg string, fatal bool) {
	_ = c.send(map[string]any{"type": "notice", "code": code, "message": msg, "fatal": fatal})
}

// readLine reads one line of at most sdkMaxLine bytes.
func readSDKLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > sdkMaxLine {
			return nil, errTooLong
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, err
	}
}

var errTooLong = errors.New("line too long")

type sdkHello struct {
	Type       string `json:"type"`
	V          int    `json:"v"`
	PID        int    `json:"pid"`
	Name       string `json:"name"`
	ID         *int   `json:"id"`
	Instance   *int   `json:"instance"`
	SDKVersion string `json:"sdk_version"`
	Language   string `json:"language"`
}

func (s *sdkServer) serve(conn net.Conn) {
	c := &sdkConn{s: s, conn: conn, done: make(chan struct{}), vals: map[string]float64{},
		types: map[string]string{}, pending: map[string]chan actionReply{},
		lim: map[string]*bucket{}, noticed: map[string]time.Time{}}
	defer c.close()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()

	r := bufio.NewReaderSize(conn, 64<<10)
	conn.SetReadDeadline(time.Now().Add(sdkHelloWait))
	line, err := readSDKLine(r)
	if err != nil {
		return
	}
	var h sdkHello
	if json.Unmarshal(line, &h) != nil || h.Type != "hello" {
		c.notice("bad_hello", "the first message must be hello", true)
		return
	}
	if h.V > sdkProtocolVersion {
		c.notice("unsupported_version", fmt.Sprintf("daemon speaks protocol %d", sdkProtocolVersion), true)
		return
	}
	p, code, msg := s.authenticate(conn, h)
	if p == nil {
		c.notice(code, msg, true)
		return
	}
	c.proc = p
	conn.SetReadDeadline(time.Time{})
	old := p.sdk.attach(c)
	if old != nil {
		old.close()
	}
	defer func() {
		p.sdk.detach(c)
		c.failPending("app disconnected")
	}()
	_ = c.send(map[string]any{"type": "hello_ack", "v": sdkProtocolVersion, "limits": map[string]int{
		"max_line": sdkMaxLine, "max_metrics": sdkMaxMetrics, "max_metric_name": sdkMaxMetricName,
		"max_actions": sdkMaxActions}})

	for {
		line, err := readSDKLine(r)
		if err != nil {
			if errors.Is(err, errTooLong) {
				c.notice("line_too_long", fmt.Sprintf("messages are limited to %d bytes", sdkMaxLine), true)
			}
			return
		}
		select {
		case <-c.done:
			return
		default:
		}
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &head) != nil {
			c.warn("bad_json", "message is not valid JSON")
			continue
		}
		s.mu.Lock()
		hd, ok := s.handlers[head.Type]
		s.mu.Unlock()
		if !ok {
			c.warn("unknown_type", fmt.Sprintf("unknown message type %q", head.Type))
			continue
		}
		if !c.allow(head.Type, hd) {
			c.warn("rate_limited", fmt.Sprintf("too many %q messages, dropped", head.Type))
			continue
		}
		if err := hd.fn(c, line); err != nil {
			c.warn("bad_message", head.Type+": "+err.Error())
		}
	}
}

func (c *sdkConn) allow(typ string, h sdkHandler) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.lim[typ]
	now := time.Now()
	if b == nil {
		b = &bucket{tokens: float64(h.burst), burst: float64(h.burst), perSec: h.perSec, last: now}
		c.lim[typ] = b
	}
	return b.allow(now)
}

// warn sends a non-fatal notice, at most one per code every sdkNoticeEvery.
func (c *sdkConn) warn(code, msg string) {
	c.mu.Lock()
	last, seen := c.noticed[code]
	now := time.Now()
	if seen && now.Sub(last) < sdkNoticeEvery {
		c.mu.Unlock()
		return
	}
	c.noticed[code] = now
	c.mu.Unlock()
	c.notice(code, msg, false)
}

// authenticate finds the managed process the peer belongs to. Where the OS
// reports the peer's pid (Linux SO_PEERCRED, macOS LOCAL_PEERPID) that pid is
// used; elsewhere the pid in the hello is trusted, which only keeps honest
// mistakes out (the socket is mode 0600 and owned by the daemon's user).
func (s *sdkServer) authenticate(conn net.Conn, h sdkHello) (p *Proc, code, msg string) {
	pid, ok := 0, false
	if uc, isUnix := conn.(*net.UnixConn); isUnix {
		pid, ok = peerPID(uc)
	}
	if !ok {
		pid = h.PID
	}
	if pid <= 0 {
		return nil, "unknown_process", "cannot tell which process this is"
	}
	p = s.m.procOfPID(pid)
	if p == nil {
		return nil, "unknown_process", "the connecting process does not belong to a process managed by pm2go"
	}
	cfg, _ := p.config()
	if (h.Name != "" && h.Name != cfg.Name) || (h.ID != nil && *h.ID != p.id) || (h.Instance != nil && *h.Instance != p.instance) {
		return nil, "forbidden", "hello does not match the managed process of this pid"
	}
	return p, "", ""
}

// procOfPID returns the process whose process group contains pid.
func (m *Manager) procOfPID(pid int) *Proc {
	m.mu.Lock()
	procs := append([]*Proc(nil), m.procs...)
	m.mu.Unlock()
	group, gerr := groupOf(pid)
	for _, p := range procs {
		p.mu.Lock()
		leader := p.pid
		p.mu.Unlock()
		if leader > 0 && (pid == leader || (gerr == nil && group == leader)) {
			return p
		}
	}
	return nil
}

// ---- handlers ----

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (c *sdkConn) onMetrics(raw []byte) error {
	var m struct {
		Values map[string]float64 `json:"values"`
		Types  map[string]string  `json:"types"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	names := make([]string, 0, len(m.Values))
	for n := range m.Values {
		if n != "" && len(n) <= sdkMaxMetricName {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	dropped := len(m.Values) - len(names)
	if len(names) > sdkMaxMetrics {
		dropped += len(names) - sdkMaxMetrics
		names = names[:sdkMaxMetrics]
	}
	vals := make(map[string]float64, len(names))
	types := make(map[string]string, len(names))
	for _, n := range names {
		vals[n] = m.Values[n]
		switch t := m.Types[n]; t {
		case "gauge", "counter", "meter", "histogram":
			types[n] = t
		default:
			types[n] = "gauge"
		}
	}
	c.mu.Lock()
	c.vals, c.types = vals, types // the message is the full current set
	c.mu.Unlock()
	if dropped > 0 {
		c.warn("too_many_metrics", fmt.Sprintf("at most %d metrics of %d bytes per process; %d dropped", sdkMaxMetrics, sdkMaxMetricName, dropped))
	}
	return nil
}

func (c *sdkConn) onError(raw []byte) error {
	var e common.AppError
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	if e.Message == "" {
		return errors.New("message is required")
	}
	cfg, _ := c.proc.config()
	e.TS = time.Now().UnixMilli()
	e.ID, e.Instance, e.Name = c.proc.id, c.proc.instance, cfg.Name
	e.Message, e.Stack = clip(e.Message, sdkMaxErrMessage), clip(e.Stack, sdkMaxErrStack)
	e.Fingerprint = clip(e.Fingerprint, 200)
	switch e.Level {
	case "error", "warning", "fatal":
	default:
		e.Level = "error"
	}
	if h := c.s.m.appErrorHook(); h != nil {
		h(e)
	}
	return nil
}

func (c *sdkConn) onActionRegister(raw []byte) error {
	var m struct {
		Actions []common.ActionInfo `json:"actions"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	var list []common.ActionInfo
	seen := map[string]bool{}
	for _, a := range m.Actions {
		if a.Name == "" || len(a.Name) > sdkMaxActionName || seen[a.Name] || len(list) >= sdkMaxActions {
			continue
		}
		seen[a.Name] = true
		a.Description = clip(a.Description, sdkMaxActionDesc)
		if len(a.Args) > sdkMaxActionArgs {
			a.Args = a.Args[:sdkMaxActionArgs]
		}
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	c.mu.Lock()
	c.actions = list
	c.mu.Unlock()
	return nil
}

func (c *sdkConn) onActionResult(raw []byte) error {
	var m struct {
		ID     string          `json:"id"`
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	c.mu.Lock()
	ch := c.pending[m.ID]
	delete(c.pending, m.ID)
	c.mu.Unlock()
	if ch != nil {
		ch <- actionReply{ok: m.OK, result: m.Result, err: m.Error}
	}
	return nil
}

func (c *sdkConn) failPending(why string) {
	c.mu.Lock()
	pend := c.pending
	c.pending = map[string]chan actionReply{}
	c.mu.Unlock()
	for _, ch := range pend {
		ch <- actionReply{err: why}
	}
}

func (c *sdkConn) hasAction(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, a := range c.actions {
		if a.Name == name {
			return true
		}
	}
	return false
}

// call sends an action_call and waits for the reply.
func (c *sdkConn) call(name string, args json.RawMessage, wait time.Duration) (json.RawMessage, error) {
	ch := make(chan actionReply, 1)
	c.mu.Lock()
	c.seq++
	id := "a" + strconv.Itoa(c.seq)
	c.pending[id] = ch
	c.mu.Unlock()
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if err := c.send(map[string]any{"type": "action_call", "id": id, "name": name, "args": args}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, errors.New("app disconnected")
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case r := <-ch:
		if r.err != "" || !r.ok {
			if r.err == "" {
				r.err = "action failed"
			}
			return nil, errors.New(r.err)
		}
		return r.result, nil
	case <-c.done:
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		select { // the reply may have arrived just before the close
		case r := <-ch:
			if r.ok && r.err == "" {
				return r.result, nil
			}
		default:
		}
		return nil, errors.New("app disconnected")
	case <-t.C:
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("action %q timed out after %s", name, wait.Round(time.Millisecond))
	}
}

// ---- per-process state ----

// procSDK holds the SDK connection of a Proc.
type procSDK struct {
	mu   sync.Mutex
	conn *sdkConn
}

// attach makes c the connection of the process and returns the one it replaced.
func (s *procSDK) attach(c *sdkConn) *sdkConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.conn
	s.conn = c
	return old
}

func (s *procSDK) detach(c *sdkConn) {
	s.mu.Lock()
	if s.conn == c {
		s.conn = nil
	}
	s.mu.Unlock()
}

func (s *procSDK) get() *sdkConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

// fill copies the custom metrics and actions into info. Nothing is reported
// for a process that is not running.
func (s *procSDK) fill(info *common.ProcessInfo) {
	c := s.get()
	if c == nil || info.PID == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.vals) > 0 {
		info.Custom = make(map[string]float64, len(c.vals))
		info.CustomTypes = make(map[string]string, len(c.types))
		for k, v := range c.vals {
			info.Custom[k] = v
		}
		for k, v := range c.types {
			info.CustomTypes[k] = v
		}
	}
	if len(c.actions) > 0 {
		info.Actions = append([]common.ActionInfo(nil), c.actions...)
	}
}

// ---- action calls ----

// CallAction runs an app action. target is a process name or id; instance
// picks one instance, otherwise the first one that registered the action.
func (m *Manager) CallAction(target string, instance *int, name string, args json.RawMessage) (json.RawMessage, error) {
	s := m.sdk.Load()
	if s == nil {
		return nil, errors.New("the SDK server is not running")
	}
	if name == "" {
		return nil, errors.New("action name is required")
	}
	if len(args) > 0 && string(args) != "null" {
		var obj map[string]any
		if json.Unmarshal(args, &obj) != nil {
			return nil, errors.New("args must be a JSON object")
		}
	}
	procs, err := m.resolve(target)
	if err != nil {
		return nil, err
	}
	sort.Slice(procs, func(i, j int) bool { return procs[i].instance < procs[j].instance })
	var connected, matching *sdkConn
	for _, p := range procs {
		if instance != nil && p.instance != *instance {
			continue
		}
		c := p.sdk.get()
		if c == nil || !p.Running() {
			continue
		}
		if connected == nil {
			connected = c
		}
		if matching == nil && c.hasAction(name) {
			matching = c
		}
	}
	switch {
	case connected == nil:
		return nil, errors.New("the app is not connected to pm2go (does it call sdk.Init, and is it running?)")
	case matching == nil:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return matching.call(name, args, s.actionWait)
}
