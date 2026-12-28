package whatsapp_webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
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
	messages *budget
	statuses *budget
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

	stopping chan struct{} // closed by Close: no more waiting for a retry
	ctx      context.Context
	cancel   context.CancelFunc
	lanesWG  sync.WaitGroup

	mu      sync.Mutex
	closed  bool
	pending int // calls of all tokens that are not finished
	lanes   map[string][]job
}

// NewDispatcher makes a dispatcher for the webhook settings, keyed by token.
func NewDispatcher(configs map[string]whatsapp_interfaces.WebhookConfig) *Dispatcher {
	ctx, cancel := context.WithCancel(context.Background())
	destinations := make(map[string]destination, len(configs))
	for token, to := range loadTargets(configs) {
		destinations[token] = destination{
			target:   to,
			messages: newBudget(maxParallel, maxPending),
			statuses: newBudget(maxParallelStatus, maxPendingStatus),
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
	}
}

// Enabled reports whether token has a working webhook setting.
func (d *Dispatcher) Enabled(token string) bool {
	_, ok := d.destinations[token]
	return ok
}

// enqueue queues one call and returns at once. It does nothing for a token
// without a webhook. lane is the group of calls that must stay in order.
func (d *Dispatcher) enqueue(token, call, lane, messageID string, payload any) {
	d.enqueueAfter(0, token, call, lane, messageID, payload)
}

// enqueueAfter is enqueue for a call that must wait for delay first.
func (d *Dispatcher) enqueueAfter(delay time.Duration, token, call, lane, messageID string, payload any) {
	to, ok := d.destinations[token]
	if !ok {
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		log.Printf("[webhook] %s %s: %v", call, messageID, err)
		return
	}
	limits := to.messages
	if call == callStatus {
		limits = to.statuses
	}
	next := job{target: to.target, budget: limits, call: call, messageID: messageID, body: body, notBefore: time.Now().Add(delay)}
	lane = token + "|" + lane

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || limits.pending >= limits.maxPending {
		log.Printf("[webhook] %s %s dropped: closed %v, %d waiting", call, messageID, d.closed, limits.pending)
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
		d.lanes[lane] = waiting[1:]
		d.mu.Unlock()

		// Close cuts this wait short; the call then goes out at once.
		if delay := time.Until(next.notBefore); delay > 0 {
			d.wait(delay)
		}
		d.deliver(next)

		d.mu.Lock()
		d.pending--
		next.budget.pending--
		d.mu.Unlock()
	}
}

// deliver sends one call, again after a wait when the failure may pass.
func (d *Dispatcher) deliver(j job) {
	for attempt := 0; ; attempt++ {
		retry, err := d.post(j)
		if err == nil {
			return
		}
		if !retry || attempt >= len(d.delays) {
			log.Printf("[webhook] %s %s dropped after %d attempts: %v", j.call, j.messageID, attempt+1, err)
			return
		}
		log.Printf("[webhook] %s %s failed, next attempt in %s: %v", j.call, j.messageID, d.delays[attempt], err)
		if !d.wait(d.delays[attempt]) {
			log.Printf("[webhook] %s %s dropped: the server is stopping", j.call, j.messageID)
			return
		}
	}
}

// wait sleeps for delay. It returns false when Close cut it short.
func (d *Dispatcher) wait(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-d.stopping:
		return false
	}
}

// post makes one request. retry says whether a failure is worth another
// attempt: no answer or a 5xx is, any other answer is not.
func (d *Dispatcher) post(j job) (retry bool, err error) {
	j.budget.slots <- struct{}{}
	defer func() { <-j.budget.slots }()

	req, err := http.NewRequestWithContext(d.ctx, http.MethodPost, j.target.baseURL+j.call, bytes.NewReader(j.body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Secret", j.target.secret)
	resp, err := d.client.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	return resp.StatusCode >= 500, fmt.Errorf("the portal answered %d: %s", resp.StatusCode, bytes.TrimSpace(answer))
}

// Close stops taking calls and gives each waiting call one attempt, until ctx
// ends. Calls that fail are not tried again.
func (d *Dispatcher) Close(ctx context.Context) {
	d.mu.Lock()
	alreadyClosed := d.closed
	d.closed = true
	d.mu.Unlock()
	if !alreadyClosed {
		close(d.stopping)
	}

	done := make(chan struct{})
	go func() {
		d.lanesWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		d.mu.Lock()
		log.Printf("[webhook] stopping with %d calls not delivered", d.pending)
		d.mu.Unlock()
	}
	d.cancel()
}
