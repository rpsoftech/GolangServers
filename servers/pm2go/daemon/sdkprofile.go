package daemon

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"
)

// Remote profiling over the SDK socket (docs/knowledge-base/pm2go-profiling.md).
// CaptureProfile sends profile_call to one instance, the app answers with
// profile_chunk messages (or profile_error), and the daemon reassembles them.

const (
	// MaxProfileBytes caps the size of one profile (decoded).
	MaxProfileBytes = 64 << 20
	// profileChunkMax is the largest decoded chunk the SDK sends.
	profileChunkMax = 256 << 10
	// maxProfileChunks bounds sequence numbers a client can use.
	maxProfileChunks  = MaxProfileBytes/profileChunkMax*2 + 16
	maxProfileSeconds = 60
	// defaultProfileSlack is how long past the requested duration the daemon
	// waits for the last chunk before giving up.
	defaultProfileSlack = 3 * time.Minute
)

var profileKinds = map[string]bool{"cpu": true, "heap": true, "goroutine": true, "mutex": true, "block": true}

// profileAssembler puts chunks back together. Chunks may arrive in any order
// and more than once; a profile is complete when the last chunk and every
// chunk before it are present.
type profileAssembler struct {
	max     int
	chunks  map[int][]byte
	size    int
	lastSeq int // -1 until the chunk flagged last arrived
}

func newProfileAssembler(max int) *profileAssembler {
	return &profileAssembler{max: max, chunks: map[int][]byte{}, lastSeq: -1}
}

// add stores one chunk. An identical duplicate is ignored. Errors are final:
// the capture must be abandoned.
func (a *profileAssembler) add(seq int, data []byte, last bool) error {
	if seq < 0 || seq >= maxProfileChunks {
		return fmt.Errorf("chunk number %d is out of range", seq)
	}
	if len(data) > profileChunkMax {
		return fmt.Errorf("chunk %d is larger than %d bytes", seq, profileChunkMax)
	}
	if last {
		if a.lastSeq >= 0 && a.lastSeq != seq {
			return fmt.Errorf("two different last chunks (%d and %d)", a.lastSeq, seq)
		}
		if hi := a.maxSeq(); hi > seq {
			return fmt.Errorf("chunk %d is past the last chunk %d", hi, seq)
		}
		a.lastSeq = seq
	} else if a.lastSeq >= 0 && seq >= a.lastSeq {
		return fmt.Errorf("chunk %d is past the last chunk %d", seq, a.lastSeq)
	}
	if old, dup := a.chunks[seq]; dup {
		if string(old) != string(data) {
			return fmt.Errorf("chunk %d arrived twice with different content", seq)
		}
		return nil
	}
	if a.size+len(data) > a.max {
		return fmt.Errorf("profile is larger than the limit of %d MB", a.max>>20)
	}
	a.chunks[seq] = data
	a.size += len(data)
	return nil
}

func (a *profileAssembler) maxSeq() int {
	m := -1
	for s := range a.chunks {
		m = max(m, s)
	}
	return m
}

// complete reports whether every chunk up to the last one is present.
func (a *profileAssembler) complete() bool {
	return a.lastSeq >= 0 && len(a.chunks) == a.lastSeq+1
}

// bytes joins the chunks, or says which ones are missing.
func (a *profileAssembler) bytes() ([]byte, error) {
	if a.lastSeq < 0 {
		return nil, fmt.Errorf("profile truncated: the last chunk never arrived (%d chunks received)", len(a.chunks))
	}
	var missing []int
	for i := 0; i <= a.lastSeq; i++ {
		if _, ok := a.chunks[i]; !ok {
			if len(missing) < 5 {
				missing = append(missing, i)
			}
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("profile truncated: %d of %d chunks received, missing chunk %d", len(a.chunks), a.lastSeq+1, missing[0])
	}
	out := make([]byte, 0, a.size)
	for i := 0; i <= a.lastSeq; i++ {
		out = append(out, a.chunks[i]...)
	}
	return out, nil
}

// profileJob is the capture in flight on one SDK connection.
type profileJob struct {
	id   string
	asm  *profileAssembler
	done chan struct{} // closed when finished (data or err set)
	data []byte
	err  error
}

// finish ends the job once; the caller holds c.mu.
func (j *profileJob) finish(data []byte, err error) {
	select {
	case <-j.done:
		return
	default:
	}
	j.data, j.err = data, err
	close(j.done)
}

func (s *sdkServer) registerProfile() {
	// A full capture is up to 256 chunks of 256 KB, sent back to back.
	s.handle("profile_chunk", 600, 600, (*sdkConn).onProfileChunk)
	s.handle("profile_error", 5, 1, (*sdkConn).onProfileError)
}

func (c *sdkConn) onProfileChunk(raw []byte) error {
	var m struct {
		ID   string `json:"id"`
		Seq  int    `json:"seq"`
		Data string `json:"data"`
		Last bool   `json:"last"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	data, err := base64.StdEncoding.DecodeString(m.Data)
	if err != nil {
		return fmt.Errorf("data is not base64: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.prof
	if j == nil || j.id != m.ID {
		return nil // late chunk of a finished or unknown capture
	}
	if err := j.asm.add(m.Seq, data, m.Last); err != nil {
		j.finish(nil, err)
		return nil
	}
	if j.asm.complete() {
		out, err := j.asm.bytes()
		j.finish(out, err)
	}
	return nil
}

func (c *sdkConn) onProfileError(raw []byte) error {
	var m struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if j := c.prof; j != nil && j.id == m.ID {
		j.finish(nil, errors.New(clip(m.Message, 500)))
	}
	return nil
}

// ProfileResult is a captured profile and where it came from.
type ProfileResult struct {
	Data     []byte // gzip-compressed pprof protobuf
	Name     string
	Instance int
	PID      int
}

// CaptureProfile asks one running instance of target to capture a profile
// (kind cpu, heap, goroutine, mutex or block; seconds only for cpu) and
// returns it. Without instance it uses the first connected instance. One
// capture runs at a time per process. It blocks for the whole capture.
func (m *Manager) CaptureProfile(target string, instance *int, kind string, seconds int) (ProfileResult, error) {
	s := m.sdk.Load()
	if s == nil {
		return ProfileResult{}, errors.New("the SDK server is not running")
	}
	if !profileKinds[kind] {
		return ProfileResult{}, fmt.Errorf("unknown profile kind %q", kind)
	}
	if kind == "cpu" && (seconds < 1 || seconds > maxProfileSeconds) {
		return ProfileResult{}, fmt.Errorf("seconds must be between 1 and %d", maxProfileSeconds)
	}
	if target == "" || target == "all" {
		return ProfileResult{}, errors.New("target must name one process")
	}
	procs, err := m.resolve(target)
	if err != nil {
		return ProfileResult{}, err
	}
	sort.Slice(procs, func(i, j int) bool { return procs[i].instance < procs[j].instance })
	var p *Proc
	var c *sdkConn
	for _, cand := range procs {
		if instance != nil && cand.instance != *instance {
			continue
		}
		if cc := cand.sdk.get(); cc != nil && cand.Running() {
			p, c = cand, cc
			break
		}
	}
	if c == nil {
		return ProfileResult{}, errors.New("the app is not connected to pm2go (does it call sdk.Init, and is it running?)")
	}

	c.mu.Lock()
	if c.prof != nil {
		c.mu.Unlock()
		return ProfileResult{}, errors.New("a profile capture is already running for this process")
	}
	c.seq++
	j := &profileJob{id: "p" + strconv.Itoa(c.seq), asm: newProfileAssembler(MaxProfileBytes), done: make(chan struct{})}
	c.prof = j
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.prof == j {
			c.prof = nil
		}
		c.mu.Unlock()
	}()

	if err := c.send(map[string]any{"type": "profile_call", "id": j.id, "kind": kind, "seconds": seconds}); err != nil {
		return ProfileResult{}, errors.New("app disconnected")
	}
	wait := time.Duration(seconds)*time.Second + s.profileSlack()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-j.done:
	case <-c.done:
		c.mu.Lock()
		// the last chunk may have been processed just before the close
		if !j.asm.complete() {
			_, terr := j.asm.bytes()
			if terr == nil {
				terr = errors.New("profile truncated")
			}
			j.finish(nil, fmt.Errorf("app disconnected during the capture: %v", terr))
		}
		c.mu.Unlock()
		<-j.done
	case <-t.C:
		c.mu.Lock()
		_, terr := j.asm.bytes()
		j.finish(nil, fmt.Errorf("timed out waiting for the profile: %v", terr))
		c.mu.Unlock()
	}
	c.mu.Lock()
	data, err := j.data, j.err
	c.mu.Unlock()
	if err != nil {
		return ProfileResult{}, err
	}
	p.mu.Lock()
	pid := p.pid
	p.mu.Unlock()
	return ProfileResult{Data: data, Name: target, Instance: p.instance, PID: pid}, nil
}

func (s *sdkServer) profileSlack() time.Duration {
	if s.profileWait > 0 {
		return s.profileWait
	}
	return defaultProfileSlack
}
