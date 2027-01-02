package whatsapp_webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
)

const (
	// requestTimeout covers a portal that fetches from another API (up to 10
	// seconds) while it handles a message.
	requestTimeout = 30 * time.Second
	// maxParallel is the number of message requests one token may have open at
	// the same time, and maxParallelStatus the number of status requests.
	maxParallel       = 8
	maxParallelStatus = 4
	// maxPending caps the waiting messages of one token, so a portal that is
	// down for long cannot use up the memory. New events are dropped above
	// it. maxPendingStatus is the same for statuses.
	maxPending       = 10000
	maxPendingStatus = maxPending / 2
)

// retryDelays are the waits between attempts, about 9 minutes in all. After
// the last one the event is dropped.
var retryDelays = []time.Duration{
	2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second,
	time.Minute, 2 * time.Minute, 5 * time.Minute,
}

// budget limits the calls of one kind for one token. Nothing is shared
// between tokens: a portal that hangs must not hold up another customer's
// portal. Messages and statuses have their own budgets, so a flood of statuses
// cannot hold up or push out what visitors write.
type budget struct {
	slots      chan struct{} // one entry per open request
	maxPending int
	pending    int // guarded by Dispatcher.mu
}

func newBudget(maxParallel, maxPending int) *budget {
	return &budget{slots: make(chan struct{}, maxParallel), maxPending: maxPending}
}

// destination is where the calls of one token go, with their limits.
type destination struct {
	target
	messages   *budget
	statuses   *budget
	references *references
	// unconfirmedGroups holds the messages to groups that WhatsApp did not
	// confirm yet, with the group in To.
	unconfirmedGroups *references
}

// job is one webhook call.
type job struct {
	target    target
	budget    *budget
	call      string // incoming, outgoing or status
	messageID string
	body      []byte
	notBefore time.Time
}

// Dispatcher sends webhook calls in the background. Calls of one lane go out
// one at a time and in order; lanes do not wait for each other.
//
// The queue is in memory: calls that are still waiting when the process ends
// are lost.
type Dispatcher struct {
	destinations map[string]destination
	client       *http.Client
	delays       []time.Duration

	statusDelay time.Duration

	stopping chan struct{} // closed by Flush: no more waiting for a retry
	stopOnce sync.Once
	ctx      context.Context
	cancel   context.CancelFunc
	lanesWG  sync.WaitGroup

	mu      sync.Mutex
	closed  bool
	pending int // calls of all tokens that are not finished
	lanes   map[string][]job
	held    map[string][]messageStatus // token|message id, until its send call is over
}

// NewDispatcher makes a dispatcher for the webhook settings, keyed by token.
func NewDispatcher(configs map[string]whatsapp_interfaces.WebhookConfig) *Dispatcher {
	ctx, cancel := context.WithCancel(context.Background())
	destinations := make(map[string]destination, len(configs))
	for token, to := range loadTargets(configs) {
		destinations[token] = destination{
			target:     to,
			messages:   newBudget(maxParallel, maxPending),
			statuses:   newBudget(maxParallelStatus, maxPendingStatus),
			references: newReferences(maxReferences),

			unconfirmedGroups: newReferences(maxReferences),
		}
	}
	return &Dispatcher{
		destinations: destinations,
		client: &http.Client{
			Timeout: requestTimeout,
			// A redirect could carry the secret to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		delays: retryDelays,

		statusDelay: statusDelay,

		stopping: make(chan struct{}),
		ctx:      ctx,
		cancel:   cancel,
		lanes:    make(map[string][]job),
		held:     make(map[string][]messageStatus),
	}
}

// Enabled reports whether token has a working webhook setting.
func (d *Dispatcher) Enabled(token string) bool {
	_, ok := d.destinations[token]
	return ok
}

// enqueue queues one call and returns at once. It does nothing for a token
// without a webhook or an event without an address. lane is the group of calls that must stay in order.
func (d *Dispatcher) enqueue(token, call, lane, messageID string, payload any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.enqueueLocked(0, token, call, lane, messageID, payload)
}

// enqueueLocked is enqueue for a caller that holds d.mu. The call goes out after
// delay.
func (d *Dispatcher) enqueueLocked(delay time.Duration, token, call, lane, messageID string, payload any) {
	to, ok := d.destinations[token]
	if !ok || to.addresses[call] == "" {
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		levellog.Errorf("[webhook] %s %s: %v", call, messageID, err)
		return
	}
	limits := to.messages
	if call == callStatus {
		limits = to.statuses
	}
	next := job{target: to.target, budget: limits, call: call, messageID: messageID, body: body, notBefore: time.Now().Add(delay)}
	lane = token + "|" + lane

	if d.closed || limits.pending >= limits.maxPending {
		levellog.Errorf("[webhook] %s %s dropped: closed %v, %d waiting", call, messageID, d.closed, limits.pending)
		return
	}
	d.pending++
	limits.pending++
	waiting, running := d.lanes[lane]
	d.lanes[lane] = append(waiting, next)
	if !running {
		d.lanesWG.Add(1)
		go d.runLane(lane)
	}
}

// runLane sends the calls of one lane until it is empty.
func (d *Dispatcher) runLane(lane string) {
	defer d.lanesWG.Done()
	for {
		d.mu.Lock()
		waiting := d.lanes[lane]
		if len(waiting) == 0 {
			delete(d.lanes, lane)
			d.mu.Unlock()
			return
		}
		next := waiting[0]
		waiting[0] = job{} // or the lane keeps the body in memory
		d.lanes[lane] = waiting[1:]
		d.mu.Unlock()

		// Only a status waits here. Flush does not cut this short: the portal
		// would not know the message yet and ignore the status.
		if delay := time.Until(next.notBefore); delay > 0 {
			select {
			case <-time.After(delay):
			case <-d.ctx.Done():
			}
		}
		d.deliver(next)

		d.mu.Lock()
		d.pending--
		next.budget.pending--
		d.mu.Unlock()
	}
}

// deliver sends one call, again after a wait when the failure may pass. When
// the server stops, a call that waits for a retry gets one last attempt.
func (d *Dispatcher) deliver(j job) {
	for attempt := 0; ; attempt++ {
		last := attempt >= len(d.delays) || d.isStopping()
		retryAfter, err := d.post(j)
		if err == nil {
			return
		}
		if last || retryAfter == noRetry {
			levellog.Errorf("[webhook] %s %s dropped after %d attempts: %v", j.call, j.messageID, attempt+1, err)
			return
		}
		delay := max(d.delays[attempt], retryAfter)
		levellog.Warnf("[webhook] %s %s failed, next attempt in %s: %v", j.call, j.messageID, delay, err)
		d.wait(delay)
	}
}

func (d *Dispatcher) isStopping() bool {
	select {
	case <-d.stopping:
		return true
	default:
		return false
	}
}

// wait sleeps for delay before a retry, or until Flush cuts it short.
func (d *Dispatcher) wait(delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-d.stopping:
	}
}

const (
	// noRetry is the wait after a failure that would only repeat.
	noRetry = time.Duration(-1)
	// maxRetryAfter caps the wait a portal may ask for.
	maxRetryAfter = 5 * time.Minute
)

// post makes one request. After a failure that may pass (no answer, a 5xx or a
// 429) retryAfter is the wait the portal asks for, or 0. After any other
// answer it is noRetry.
func (d *Dispatcher) post(j job) (retryAfter time.Duration, err error) {
	j.budget.slots <- struct{}{}
	defer func() { <-j.budget.slots }()

	req, err := http.NewRequestWithContext(d.ctx, http.MethodPost, j.target.addresses[j.call], bytes.NewReader(j.body))
	if err != nil {
		return noRetry, j.target.loggable(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Secret", j.target.secret)
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, j.target.loggable(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return 0, nil
	}
	err = fmt.Errorf("the portal answered %d: %s", resp.StatusCode, bytes.TrimSpace(answer))
	if j.target.exact {
		// Many servers repeat the path in an error page, and it can hold a key.
		err = fmt.Errorf("the app answered %d", resp.StatusCode)
	}
	if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
		return noRetry, err
	}
	// The cap comes before the multiplication, which could overflow.
	seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	seconds = min(max(seconds, 0), int(maxRetryAfter/time.Second))
	return time.Duration(seconds) * time.Second, err
}

// Flush ends the waiting for a retry: each of these calls goes out at once, and
// a call that fails from now on is not tried again. A status still waits for its
// delay. New calls are still taken. Use it as soon as the server starts
// to stop, because the process may be killed soon after.
func (d *Dispatcher) Flush() {
	d.stopOnce.Do(func() { close(d.stopping) })
}

// Close stops taking calls and gives each waiting call one attempt, until ctx
// ends. Give it more time than statusDelay.
func (d *Dispatcher) Close(ctx context.Context) {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.Flush()

	done := make(chan struct{})
	go func() {
		d.lanesWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		d.mu.Lock()
		levellog.Errorf("[webhook] stopping with %d calls not delivered", d.pending)
		d.mu.Unlock()
	}
	d.cancel()
}
