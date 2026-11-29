package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// EnvSocket names the environment variable pm2go sets to the SDK socket path.
const EnvSocket = "PMGO_SDK_SOCKET"

// Version is the SDK version sent in the hello message.
const Version = "0.1.0"

const (
	protocolVersion = 1
	maxLine         = 1 << 20 // longest message in either direction
	maxResult       = maxLine - 4096
	writeTimeout    = 10 * time.Second
	defaultInterval = 5 * time.Second
	actionTimeout   = 30 * time.Second
)

var errForbidden = errors.New("pm2go refused this process")

type config struct {
	socket      string
	name        string
	interval    time.Duration
	runtime     bool
	minBackoff  time.Duration
	maxBackoff  time.Duration
	forbidDelay time.Duration
}

// Option changes how Init behaves.
type Option func(*config)

// WithSocket connects to this unix socket instead of $PMGO_SDK_SOCKET.
func WithSocket(path string) Option { return func(c *config) { c.socket = path } }

// WithName overrides the process name sent to pm2go ($PMGO_NAME by default).
func WithName(name string) Option { return func(c *config) { c.name = name } }

// WithMetricsInterval sets how often metrics are sent (default 5 s, minimum 1 s).
func WithMetricsInterval(d time.Duration) Option {
	return func(c *config) { c.interval = max(d, time.Second) }
}

// WithRuntimeMetrics also calls EnableRuntimeMetrics.
func WithRuntimeMetrics() Option { return func(c *config) { c.runtime = true } }

type client struct {
	cfg    config
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup // running actions

	connected atomic.Bool
	out       chan []byte      // action results, written by the session loop
	pub       chan []byte      // lines from Publish (tracing and other add-on packages)
	errs      chan errorReport // error reports
	wake      chan struct{}    // re-send the action list
	flush     chan struct{}    // send metrics now
}

var global struct {
	mu sync.RWMutex
	c  *client
}

func current() *client {
	global.mu.RLock()
	defer global.mu.RUnlock()
	return global.c
}

// Init connects to the pm2go daemon of this machine in the background. It
// returns immediately, never blocks and never fails the app: when the app
// does not run under pm2go ($PMGO_SDK_SOCKET unset) it does nothing at all
// (no goroutine, no connection), and when the daemon is away it keeps
// retrying with backoff. Metrics, actions and error reports created before or
// after Init are all picked up. Calling Init again is harmless.
func Init(opts ...Option) {
	cfg := config{interval: defaultInterval, minBackoff: 500 * time.Millisecond, maxBackoff: 10 * time.Second, forbidDelay: time.Minute}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.socket == "" {
		cfg.socket = os.Getenv(EnvSocket)
	}
	if cfg.runtime {
		EnableRuntimeMetrics()
	}
	if cfg.socket == "" {
		return
	}
	global.mu.Lock()
	defer global.mu.Unlock()
	if global.c != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &client{cfg: cfg, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		out: make(chan []byte, 64), pub: make(chan []byte, 512), errs: make(chan errorReport, 64),
		wake: make(chan struct{}, 1), flush: make(chan struct{}, 1)}
	global.c = c
	go c.run()
}

// Close disconnects and stops the background goroutine. It waits briefly for
// running actions to return. The app may call Init again afterwards.
func Close() {
	global.mu.Lock()
	c := global.c
	global.c = nil
	global.mu.Unlock()
	if c == nil {
		return
	}
	c.cancel()
	<-c.done
	idle := make(chan struct{})
	go func() { c.wg.Wait(); close(idle) }()
	select {
	case <-idle:
	case <-time.After(2 * time.Second):
	}
}

// Enabled reports whether Init found a pm2go socket to talk to.
func Enabled() bool { return current() != nil }

// Connected reports whether the connection to the daemon is up right now.
func Connected() bool {
	c := current()
	return c != nil && c.connected.Load()
}

// Flush asks for the metrics to be sent now instead of at the next tick.
func Flush() {
	if c := current(); c != nil {
		select {
		case c.flush <- struct{}{}:
		default:
		}
	}
}

func (c *client) wakeActions() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *client) enqueueError(r errorReport) {
	if len(r.Message) > maxErrMessage {
		r.Message = r.Message[:maxErrMessage]
	}
	if len(r.Stack) > maxErrStack {
		r.Stack = r.Stack[:maxErrStack]
	}
	select {
	case c.errs <- r:
	default: // queue full: drop, an error storm must not grow memory
	}
}

func (c *client) run() {
	defer close(c.done)
	backoff := c.cfg.minBackoff
	for c.ctx.Err() == nil {
		var err error
		conn, derr := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(c.ctx, "unix", c.cfg.socket)
		if derr == nil {
			started := time.Now()
			err = c.session(conn)
			conn.Close()
			if time.Since(started) > 30*time.Second {
				backoff = c.cfg.minBackoff
			}
		}
		delay := backoff
		if errors.Is(err, errForbidden) {
			delay = c.cfg.forbidDelay
		}
		t := time.NewTimer(delay)
		select {
		case <-c.ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if backoff *= 2; backoff > c.cfg.maxBackoff {
			backoff = c.cfg.maxBackoff
		}
	}
}

// ---- wire ----

type inMsg struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Fatal   bool            `json:"fatal"`
	Kind    string          `json:"kind"`    // profile_call
	Seconds int             `json:"seconds"` // profile_call
}

func envInt(k string) int {
	n, _ := strconv.Atoi(os.Getenv(k))
	return n
}

func (c *client) hello() []byte {
	name := c.cfg.name
	if name == "" {
		name = os.Getenv("PMGO_NAME")
	}
	return mustJSON(map[string]any{"type": "hello", "v": protocolVersion, "pid": os.Getpid(), "name": name,
		"id": envInt("PMGO_ID"), "instance": envInt("PMGO_INSTANCE_ID"), "sdk_version": Version, "language": "go"})
}

func (c *client) metricsMsg() []byte {
	values, types := collectAll()
	if len(values) == 0 {
		return nil
	}
	return mustJSON(map[string]any{"type": "metrics", "ts": time.Now().UnixMilli(), "values": values, "types": types})
}

func (c *client) actionsMsg() []byte {
	list := actionList()
	if len(list) == 0 {
		return nil
	}
	return mustJSON(map[string]any{"type": "action_register", "actions": list})
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return append(b, '\n')
}

func write(conn net.Conn, b []byte) error {
	if b == nil {
		return nil
	}
	conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err := conn.Write(b)
	return err
}

// readLine reads one line of at most maxLine bytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxLine {
			return nil, errors.New("line too long")
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, err
	}
}

// session runs one connection until it fails or the SDK closes.
func (c *client) session(conn net.Conn) error {
	ctx, cancel := context.WithCancel(c.ctx)
	readErr := make(chan error, 1)
	go func() { readErr <- c.readLoop(ctx, conn) }()
	defer func() {
		cancel()
		conn.Close() // unblocks the reader
		<-readErr
		c.connected.Store(false)
	}()

	for _, b := range [][]byte{c.hello(), c.actionsMsg(), c.metricsMsg()} {
		if err := write(conn, b); err != nil {
			return err
		}
	}
	c.connected.Store(true)
	tick := time.NewTicker(c.cfg.interval)
	defer tick.Stop()
	for {
		var b []byte
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErr:
			readErr <- err // let the deferred receive see it too
			return err
		case <-tick.C:
			b = c.metricsMsg()
		case <-c.flush:
			b = c.metricsMsg()
		case <-c.wake:
			b = c.actionsMsg()
		case r := <-c.errs:
			b = mustJSON(map[string]any{"type": "error", "message": r.Message, "stack": r.Stack, "fingerprint": r.Fingerprint, "level": r.Level})
		case b = <-c.out:
		case b = <-c.pub:
		}
		if err := write(conn, b); err != nil {
			return err
		}
	}
}

func (c *client) readLoop(ctx context.Context, conn net.Conn) error {
	r := bufio.NewReaderSize(conn, 64<<10)
	for {
		line, err := readLine(r)
		if err != nil {
			return err
		}
		var m inMsg
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		switch m.Type {
		case "action_call":
			c.wg.Add(1)
			go c.callAction(ctx, m)
		case "profile_call":
			c.wg.Add(1)
			go c.profileCall(ctx, m)
		case "notice":
			if m.Fatal && m.Code == "forbidden" {
				return errForbidden
			}
			if m.Fatal {
				return fmt.Errorf("pm2go: %s: %s", m.Code, m.Message)
			}
		}
	}
}

func (c *client) callAction(ctx context.Context, m inMsg) {
	defer c.wg.Done()
	reply := func(ok bool, res any, errText string) {
		msg := map[string]any{"type": "action_result", "id": m.ID, "ok": ok}
		if ok {
			b, err := json.Marshal(res)
			switch {
			case err != nil:
				msg["ok"], msg["error"] = false, "result is not JSON: "+err.Error()
			case len(b) > maxResult:
				msg["ok"], msg["error"] = false, "result is larger than 1 MB"
			default:
				msg["result"] = json.RawMessage(b)
			}
		} else {
			msg["error"] = errText
		}
		select {
		case c.out <- mustJSON(msg):
		case <-c.ctx.Done():
		}
	}
	a := findAction(m.Name)
	if a == nil {
		reply(false, nil, fmt.Sprintf("unknown action %q", m.Name))
		return
	}
	var args map[string]any
	if len(m.Args) > 0 && string(m.Args) != "null" {
		if err := json.Unmarshal(m.Args, &args); err != nil {
			reply(false, nil, "args must be a JSON object")
			return
		}
	}
	actx, cancel := context.WithTimeout(c.ctx, actionTimeout)
	defer cancel()
	res, err := runAction(actx, a, args)
	if err != nil {
		reply(false, nil, err.Error())
		return
	}
	reply(true, res, "")
}
