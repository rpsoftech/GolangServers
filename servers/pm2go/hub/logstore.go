package hub

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Log storage defaults and limits. See docs/knowledge-base/pm2go-log-search.md.
const (
	defaultLogRetentionDays = 3
	defaultLogMaxMB         = 512
	defaultLogRatePerSec    = 500

	logMaxLine     = 8 << 10                // longer lines are cut (on a rune boundary) before storing
	logQueueCap    = 20000                  // lines waiting for the writer; more are dropped and counted
	logBatchLines  = 1000                   // the writer commits after this many lines ...
	logBatchEvery  = 500 * time.Millisecond // ... or this long
	logPruneChunk  = 5000
	logPruneEvery  = time.Minute
	logSearchMax   = 1000
	logSearchDef   = 200
	logQueryMaxLen = 500
	logMaxTerms    = 8
	logPreloadRing = 2000 // rows loaded into each in-memory ring at start
	logTruncMark   = " …[truncated]"
	logDropStream  = "hub" // stream of the marker lines the hub writes itself
)

// LogOptions configures OpenLogStore. Zero values mean the defaults.
type LogOptions struct {
	RetentionDays int
	MaxMB         int
	RatePerSec    int              // per process, lines per second
	QueueCap      int              // tests shrink it
	FlushEvery    time.Duration    // writer commit interval
	Now           func() time.Time // tests: fake clock for the rate limiter and retention
	PruneChunk    int              // rows per delete statement, 0 = 5000
}

type logRec struct {
	ts           int64
	server, name string
	inst         int
	stream, line string
}

type dropCount struct{ rate, full int64 }

type bucket struct {
	tokens float64
	last   time.Time
}

// LogRow is one stored line as returned by the API.
type LogRow struct {
	ID     int64  `json:"id"`
	TS     int64  `json:"ts"`
	Server string `json:"server"`
	Name   string `json:"name"`
	Inst   int    `json:"instance"`
	Stream string `json:"stream"`
	Err    bool   `json:"error"`
	Line   string `json:"line"`
}

// LogSource is one server/process pair that has stored lines.
type LogSource struct {
	Server string `json:"server"`
	Name   string `json:"name"`
}

// LogStore keeps process logs in logs.db: one writer goroutine fed by a
// bounded queue, search with FTS5, retention by age and size.
type LogStore struct {
	db    *sql.DB
	path  string
	now   func() time.Time // tests replace it (rate limiter clock)
	rate  int
	chunk int
	ch    chan logRec

	flushReq chan chan struct{}
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	wmu sync.Mutex // serialises writes: batch inserts, prune, delete

	mu      sync.Mutex // buckets, pending markers, per-process drop totals, limits, sources
	buckets map[string]*bucket
	pending map[string]*dropCount // drops since the last marker, per "server|name"
	dropTot map[string]*dropCount
	days    int
	maxMB   int
	sources map[LogSource]struct{}

	droppedRate atomic.Int64
	droppedFull atomic.Int64
	written     atomic.Int64
	writeErrors atomic.Int64
	lastDropLog time.Time

	beforeWrite func() // tests: stall the writer
}

// OpenLogStore opens or creates <home>/logs.db and starts the writer.
func OpenLogStore(home string, o LogOptions) (*LogStore, error) {
	path := filepath.Join(home, "logs.db")
	// auto_vacuum comes first: it only takes effect before the first table exists.
	dsn := "file:" + path + "?_pragma=auto_vacuum(2)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(4194304)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4) // WAL: readers do not block the writer
	if err := migrate(db, logMigrations); err != nil {
		db.Close()
		return nil, fmt.Errorf("logs.db: %w", err)
	}
	if o.RatePerSec <= 0 {
		o.RatePerSec = defaultLogRatePerSec
	}
	if o.QueueCap <= 0 {
		o.QueueCap = logQueueCap
	}
	if o.PruneChunk <= 0 {
		o.PruneChunk = logPruneChunk
	}
	if o.FlushEvery <= 0 {
		o.FlushEvery = logBatchEvery
	}
	s := &LogStore{db: db, path: path, now: time.Now, rate: o.RatePerSec, chunk: 0, ch: make(chan logRec, o.QueueCap),
		flushReq: make(chan chan struct{}), stop: make(chan struct{}), done: make(chan struct{}),
		buckets: map[string]*bucket{}, pending: map[string]*dropCount{}, dropTot: map[string]*dropCount{},
		sources: map[LogSource]struct{}{}}
	if o.Now != nil {
		s.now = o.Now
	}
	s.chunk = o.PruneChunk
	s.SetLimits(o.RetentionDays, o.MaxMB)
	s.refreshSources()
	go s.run(o.FlushEvery)
	return s, nil
}

// Close stops the writer after it has written everything queued.
func (s *LogStore) Close() error {
	s.stopOnce.Do(func() { close(s.stop) })
	<-s.done
	return s.db.Close()
}

// SetLimits changes retention. Zero or negative values select the defaults.
func (s *LogStore) SetLimits(days, maxMB int) {
	if days <= 0 {
		days = defaultLogRetentionDays
	}
	if maxMB <= 0 {
		maxMB = defaultLogMaxMB
	}
	s.mu.Lock()
	s.days, s.maxMB = days, maxMB
	s.mu.Unlock()
}

func (s *LogStore) limits() (days, maxMB int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.days, s.maxMB
}

// Enqueue offers a batch from an agent. It never blocks: a line that exceeds
// the per-process rate, or finds the queue full, is dropped and counted, and
// the writer stores a marker line for it later.
func (s *LogStore) Enqueue(server string, lines []common.LogLine) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range lines {
		key := server + "|" + l.Name
		b := s.buckets[key]
		if b == nil {
			b = &bucket{tokens: float64(2 * s.rate), last: now}
			s.buckets[key] = b
		}
		b.tokens += now.Sub(b.last).Seconds() * float64(s.rate)
		if max := float64(2 * s.rate); b.tokens > max {
			b.tokens = max
		}
		b.last = now
		if b.tokens < 1 {
			s.dropLocked(key, true)
			continue
		}
		b.tokens--
		ts := l.TS
		if ts <= 0 {
			ts = now.UnixMilli()
		}
		select {
		case s.ch <- logRec{ts: ts, server: server, name: l.Name, inst: l.Instance, stream: l.Stream, line: l.Line}:
		default:
			s.dropLocked(key, false)
		}
	}
}

func (s *LogStore) dropLocked(key string, rate bool) {
	p, t := s.pending[key], s.dropTot[key]
	if p == nil {
		p = &dropCount{}
		s.pending[key] = p
	}
	if t == nil {
		t = &dropCount{}
		s.dropTot[key] = t
	}
	if rate {
		p.rate++
		t.rate++
		s.droppedRate.Add(1)
	} else {
		p.full++
		t.full++
		s.droppedFull.Add(1)
	}
}

func (s *LogStore) run(every time.Duration) {
	defer close(s.done)
	batch := make([]logRec, 0, logBatchLines)
	tick := time.NewTicker(every)
	defer tick.Stop()
	prune := time.NewTicker(logPruneEvery)
	defer prune.Stop()
	drain := func() {
		for {
			select {
			case r := <-s.ch:
				batch = append(batch, r)
				if len(batch) >= logBatchLines {
					s.flush(batch)
					batch = batch[:0]
				}
			default:
				return
			}
		}
	}
	for {
		select {
		case r := <-s.ch:
			batch = append(batch, r)
			if len(batch) >= logBatchLines {
				s.flush(batch)
				batch = batch[:0]
			}
		case <-tick.C:
			s.flush(batch)
			batch = batch[:0]
		case <-prune.C:
			if _, err := s.Prune(); err != nil {
				log.Printf("log retention: %v", err)
			}
		case ack := <-s.flushReq:
			drain()
			s.flush(batch)
			batch = batch[:0]
			close(ack)
		case <-s.stop:
			drain()
			s.flush(batch)
			return
		}
	}
}

// Flush writes everything queued so far and returns. For tests and shutdown.
func (s *LogStore) Flush() {
	ack := make(chan struct{})
	select {
	case s.flushReq <- ack:
		<-ack
	case <-s.done:
	}
}

// cutLine shortens a line to the storage limit on a rune boundary.
func cutLine(line string) string {
	if len(line) <= logMaxLine {
		return line
	}
	n := logMaxLine - len(logTruncMark)
	for n > 0 && !utf8.RuneStart(line[n]) {
		n--
	}
	return line[:n] + logTruncMark
}

func (s *LogStore) flush(batch []logRec) {
	markers := s.takePending()
	if len(batch) == 0 && len(markers) == 0 {
		return
	}
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		s.writeErrors.Add(1)
		log.Printf("log store: %v", err)
		return
	}
	stmt, err := tx.Prepare(`INSERT INTO logs(ts,server,name,inst,stream,err,fp,line) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		s.writeErrors.Add(1)
		log.Printf("log store: %v", err)
		return
	}
	defer stmt.Close()
	seen := map[LogSource]struct{}{}
	n := int64(0)
	for _, r := range batch {
		line := cutLine(r.line)
		isErr, fp := 0, ""
		if IsErrorLine(line) {
			isErr, fp = 1, Fingerprint(line)
		}
		if _, err := stmt.Exec(r.ts, r.server, r.name, r.inst, r.stream, isErr, fp, line); err != nil {
			s.writeErrors.Add(1)
			continue
		}
		n++
		seen[LogSource{r.server, r.name}] = struct{}{}
	}
	now := s.now().UnixMilli()
	for _, m := range markers {
		if _, err := stmt.Exec(now, m.server, m.name, 0, logDropStream, 0, "", m.text); err != nil {
			s.writeErrors.Add(1)
			continue
		}
		seen[LogSource{m.server, m.name}] = struct{}{}
	}
	if err := tx.Commit(); err != nil {
		s.writeErrors.Add(1)
		log.Printf("log store commit: %v", err)
		return
	}
	s.written.Add(n)
	s.mu.Lock()
	for k := range seen {
		s.sources[k] = struct{}{}
	}
	s.mu.Unlock()
	if len(markers) > 0 && time.Since(s.lastDropLog) > 10*time.Second {
		s.lastDropLog = time.Now()
		for _, m := range markers {
			log.Printf("log ingest dropped lines for %s/%s: %s", m.server, m.name, m.text)
		}
	}
}

type dropMarker struct{ server, name, text string }

func (s *LogStore) takePending() []dropMarker {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	keys := make([]string, 0, len(s.pending))
	for k := range s.pending {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []dropMarker
	for _, k := range keys {
		p := s.pending[k]
		i := strings.IndexByte(k, '|')
		var why []string
		if p.rate > 0 {
			why = append(why, fmt.Sprintf("%d over the rate limit of %d lines/s", p.rate, s.rate))
		}
		if p.full > 0 {
			why = append(why, fmt.Sprintf("%d because the hub write queue was full", p.full))
		}
		out = append(out, dropMarker{server: k[:i], name: k[i+1:], text: "[pm2go] lines dropped: " + strings.Join(why, ", ")})
	}
	s.pending = map[string]*dropCount{}
	return out
}

// ---- search ----

// LogQuery selects lines. Zero values mean no filter.
type LogQuery struct {
	Server, Proc, Stream string
	Q                    string // text: words and "quoted phrases", all must match, case-insensitive substring
	FP                   string // issue fingerprint
	Errors               bool
	From, To             int64 // unix ms, inclusive
	BeforeID             int64 // cursor: only lines with a smaller id
	Limit                int
}

// LogPage is one page of results, newest first.
type LogPage struct {
	Lines        []LogRow `json:"lines"`
	NextBeforeID int64    `json:"next_before_id"` // pass as before_id for the next (older) page, 0 = no more
	Terms        []string `json:"terms"`          // the parsed search terms, for highlighting
}

// parseTerms splits q into terms: whitespace separated words and "quoted phrases".
func parseTerms(q string) []string {
	if len(q) > logQueryMaxLen {
		q = q[:logQueryMaxLen]
	}
	var terms []string
	var cur []rune
	inQuote := false
	end := func() {
		if t := strings.TrimSpace(string(cur)); t != "" && len(terms) < logMaxTerms {
			terms = append(terms, t)
		}
		cur = cur[:0]
	}
	for _, r := range q {
		switch {
		case r == '"':
			end()
			inQuote = !inQuote
		case !inQuote && (r == ' ' || r == '\t' || r == '\n' || r == '\r'):
			end()
		default:
			cur = append(cur, r)
		}
	}
	end()
	return terms
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// ftsPhrase quotes a term as one FTS5 string: inside double quotes every
// character is literal, a quote is written twice, so no input can add
// operators (AND, NEAR, *, column filters).
func ftsPhrase(t string) string { return `"` + strings.ReplaceAll(t, `"`, `""`) + `"` }

var errLogBadQuery = errors.New("bad log query")

func (s *LogStore) buildWhere(q LogQuery) (where string, args []any, terms []string, err error) {
	var conds []string
	add := func(c string, a ...any) { conds, args = append(conds, c), append(args, a...) }
	if q.Server != "" {
		add("l.server = ?", q.Server)
	}
	if q.Proc != "" {
		add("l.name = ?", q.Proc)
	}
	if q.Stream != "" {
		if q.Stream != "out" && q.Stream != "err" && q.Stream != logDropStream {
			return "", nil, nil, fmt.Errorf("%w: stream must be out, err or %s", errLogBadQuery, logDropStream)
		}
		add("l.stream = ?", q.Stream)
	}
	if q.Errors {
		add("l.err = 1")
	}
	if q.FP != "" {
		add("l.fp = ?", q.FP)
	}
	if q.From > 0 {
		add("l.ts >= ?", q.From)
	}
	if q.To > 0 {
		add("l.ts <= ?", q.To)
	}
	if q.BeforeID > 0 {
		add("l.id < ?", q.BeforeID)
	}
	terms = parseTerms(q.Q)
	var phrases []string
	for _, t := range terms {
		if utf8.RuneCountInString(t) >= 3 {
			phrases = append(phrases, ftsPhrase(t))
		} else { // the trigram index cannot match fewer than 3 characters
			add("instr(lower(l.line), ?) > 0", asciiLower(t))
		}
	}
	if len(phrases) > 0 {
		add("l.id IN (SELECT rowid FROM logs_fts WHERE logs_fts MATCH ?)", strings.Join(phrases, " AND "))
	}
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	return where, args, terms, nil
}

func scanRows(rows *sql.Rows) ([]LogRow, error) {
	defer rows.Close()
	out := []LogRow{}
	for rows.Next() {
		var r LogRow
		var e int
		if err := rows.Scan(&r.ID, &r.TS, &r.Server, &r.Name, &r.Inst, &r.Stream, &e, &r.Line); err != nil {
			return nil, err
		}
		r.Err = e == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

const logCols = `l.id, l.ts, l.server, l.name, l.inst, l.stream, l.err, l.line`

// Search returns one page of lines, newest first. Every user value is bound as
// a parameter; the text query reaches FTS5 only as quoted strings.
func (s *LogStore) Search(q LogQuery) (LogPage, error) {
	if q.Limit <= 0 {
		q.Limit = logSearchDef
	}
	if q.Limit > logSearchMax {
		q.Limit = logSearchMax
	}
	where, args, terms, err := s.buildWhere(q)
	if err != nil {
		return LogPage{}, err
	}
	rows, err := s.db.Query(`SELECT `+logCols+` FROM logs l`+where+` ORDER BY l.id DESC LIMIT ?`, append(args, q.Limit+1)...)
	if err != nil {
		return LogPage{}, err
	}
	out, err := scanRows(rows)
	if err != nil {
		return LogPage{}, err
	}
	page := LogPage{Terms: terms}
	if len(out) > q.Limit {
		out = out[:q.Limit]
		page.NextBeforeID = out[len(out)-1].ID
	}
	page.Lines = out
	if page.Terms == nil {
		page.Terms = []string{}
	}
	return page, nil
}

// Context returns up to n lines of the same process before and after line id
// (oldest first, the line itself included).
func (s *LogStore) Context(id int64, n int) ([]LogRow, error) {
	if n <= 0 {
		n = 20
	}
	if n > 200 {
		n = 200
	}
	var server, name string
	if err := s.db.QueryRow(`SELECT server, name FROM logs WHERE id = ?`, id).Scan(&server, &name); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT `+logCols+` FROM logs l WHERE l.server = ? AND l.name = ? AND l.id < ? ORDER BY l.id DESC LIMIT ?`, server, name, id, n)
	if err != nil {
		return nil, err
	}
	before, err := scanRows(rows)
	if err != nil {
		return nil, err
	}
	rows, err = s.db.Query(`SELECT `+logCols+` FROM logs l WHERE l.server = ? AND l.name = ? AND l.id >= ? ORDER BY l.id ASC LIMIT ?`, server, name, id, n+1)
	if err != nil {
		return nil, err
	}
	after, err := scanRows(rows)
	if err != nil {
		return nil, err
	}
	out := make([]LogRow, 0, len(before)+len(after))
	for i := len(before) - 1; i >= 0; i-- {
		out = append(out, before[i])
	}
	return append(out, after...), nil
}

// Recent returns the newest n lines of one process, oldest first (ring preload).
func (s *LogStore) Recent(server, name string, n int) ([]LogRow, error) {
	rows, err := s.db.Query(`SELECT `+logCols+` FROM logs l WHERE l.server = ? AND l.name = ? AND l.stream <> ? ORDER BY l.id DESC LIMIT ?`, server, name, logDropStream, n)
	if err != nil {
		return nil, err
	}
	out, err := scanRows(rows)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// Sources lists the server/process pairs that have stored lines.
func (s *LogStore) Sources() []LogSource {
	s.mu.Lock()
	out := make([]LogSource, 0, len(s.sources))
	for k := range s.sources {
		out = append(out, k)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *LogStore) refreshSources() {
	rows, err := s.db.Query(`SELECT server, name FROM logs GROUP BY server, name`)
	if err != nil {
		return
	}
	defer rows.Close()
	m := map[LogSource]struct{}{}
	for rows.Next() {
		var k LogSource
		if rows.Scan(&k.Server, &k.Name) == nil {
			m[k] = struct{}{}
		}
	}
	s.mu.Lock()
	s.sources = m
	s.mu.Unlock()
}

// ---- retention ----

// usedBytes is the part of the database file that holds data (pages minus the free list).
func (s *LogStore) usedBytes() (int64, error) {
	var pages, free, size int64
	if err := s.db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		return 0, err
	}
	if err := s.db.QueryRow(`PRAGMA freelist_count`).Scan(&free); err != nil {
		return 0, err
	}
	if err := s.db.QueryRow(`PRAGMA page_size`).Scan(&size); err != nil {
		return 0, err
	}
	return (pages - free) * size, nil
}

// FileBytes is the size of logs.db and its write-ahead log on disk.
func (s *LogStore) FileBytes() int64 {
	var n int64
	for _, p := range []string{s.path, s.path + "-wal"} {
		if st, err := os.Stat(p); err == nil {
			n += st.Size()
		}
	}
	return n
}

// Prune deletes lines older than the retention period, then the oldest lines
// until the data fits 90% of the size limit, in chunks so writes and readers
// keep going. It returns the number of rows deleted.
func (s *LogStore) Prune() (int64, error) {
	days, maxMB := s.limits()
	cut := s.now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	s.wmu.Lock()
	defer s.wmu.Unlock()
	var total int64
	for {
		res, err := s.db.Exec(`DELETE FROM logs WHERE id IN (SELECT id FROM logs WHERE ts < ? ORDER BY id LIMIT ?)`, cut, s.chunk)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < int64(s.chunk) {
			break
		}
	}
	limit := int64(maxMB) << 20
	// Deleted rows leave dead entries in the text index until it is merged, so the used size
	// only becomes truthful after a merge. Merge, then delete the oldest rows that exceed 90%
	// of the limit (estimated from the average cost per row), then merge again.
	for pass := 0; pass < 4; pass++ {
		used, err := s.usedBytes()
		if err != nil || used <= limit {
			break
		}
		s.optimizeLocked()
		if used, err = s.usedBytes(); err != nil || used <= limit {
			break
		}
		var rows int64
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM logs`).Scan(&rows); err != nil || rows == 0 {
			break
		}
		need := (used - limit/10*9) * rows / used
		if need < 1 {
			need = 1
		}
		for need > 0 {
			n := int64(s.chunk)
			if n > need {
				n = need
			}
			res, err := s.db.Exec(`DELETE FROM logs WHERE id IN (SELECT id FROM logs ORDER BY id LIMIT ?)`, n)
			if err != nil {
				return total, err
			}
			got, _ := res.RowsAffected()
			total += got
			need -= n
			if got == 0 {
				break
			}
		}
		s.optimizeLocked()
	}
	if total > 0 {
		s.compactLocked()
	}
	return total, nil
}

// optimizeLocked merges the text index into one segment, which drops the entries of deleted rows.
func (s *LogStore) optimizeLocked() {
	_, _ = s.db.Exec(`INSERT INTO logs_fts(logs_fts) VALUES('optimize')`)
	_, _ = s.db.Exec(`PRAGMA incremental_vacuum`)
}

// compactLocked returns free pages to the file system. wmu must be held.
func (s *LogStore) compactLocked() {
	_, _ = s.db.Exec(`PRAGMA incremental_vacuum`)
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	s.refreshSources()
}

// Delete removes stored lines: one server, one process, or lines older than
// before (unix ms). Empty filters and before = 0 delete everything.
func (s *LogStore) Delete(server, proc string, before int64) (int64, error) {
	var conds []string
	var args []any
	if server != "" {
		conds, args = append(conds, "server = ?"), append(args, server)
	}
	if proc != "" {
		conds, args = append(conds, "name = ?"), append(args, proc)
	}
	if before > 0 {
		conds, args = append(conds, "ts < ?"), append(args, before)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	var total int64
	for {
		res, err := s.db.Exec(`DELETE FROM logs WHERE id IN (SELECT id FROM logs`+where+` ORDER BY id LIMIT ?)`, append(append([]any{}, args...), s.chunk)...)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < int64(s.chunk) {
			break
		}
	}
	if total > 0 {
		s.compactLocked()
	}
	return total, nil
}

// ---- stats ----

// LogStats is what the dashboard shows about the log store.
type LogStats struct {
	Rows          int64       `json:"rows"`
	DataBytes     int64       `json:"data_bytes"`
	FileBytes     int64       `json:"file_bytes"`
	OldestTS      int64       `json:"oldest_ts"`
	Written       int64       `json:"written_lines"`
	DroppedRate   int64       `json:"dropped_rate_limited"`
	DroppedFull   int64       `json:"dropped_queue_full"`
	Dropped       int64       `json:"dropped_lines"`
	WriteErrors   int64       `json:"write_errors"`
	QueueLen      int         `json:"queue_len"`
	QueueCap      int         `json:"queue_cap"`
	RatePerSec    int         `json:"rate_per_sec"`
	RetentionDays int         `json:"retention_days"`
	MaxMB         int         `json:"max_mb"`
	Sources       []LogSource `json:"sources"`
	DroppedByProc []DropStat  `json:"dropped_by_process"`
}

// DropStat is the drop total of one process since the hub started.
type DropStat struct {
	Server      string `json:"server"`
	Name        string `json:"name"`
	RateLimited int64  `json:"rate_limited"`
	QueueFull   int64  `json:"queue_full"`
}

func (s *LogStore) Stats() LogStats {
	st := LogStats{QueueLen: len(s.ch), QueueCap: cap(s.ch), RatePerSec: s.rate, Written: s.written.Load(),
		DroppedRate: s.droppedRate.Load(), DroppedFull: s.droppedFull.Load(), WriteErrors: s.writeErrors.Load(), Sources: s.Sources()}
	st.Dropped = st.DroppedRate + st.DroppedFull
	st.RetentionDays, st.MaxMB = s.limits()
	_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(MIN(ts),0) FROM logs`).Scan(&st.Rows, &st.OldestTS)
	st.DataBytes, _ = s.usedBytes()
	st.FileBytes = s.FileBytes()
	s.mu.Lock()
	for k, d := range s.dropTot {
		i := strings.IndexByte(k, '|')
		st.DroppedByProc = append(st.DroppedByProc, DropStat{Server: k[:i], Name: k[i+1:], RateLimited: d.rate, QueueFull: d.full})
	}
	s.mu.Unlock()
	sort.Slice(st.DroppedByProc, func(i, j int) bool {
		a, b := st.DroppedByProc[i], st.DroppedByProc[j]
		return a.Server+"|"+a.Name < b.Server+"|"+b.Name
	})
	if st.DroppedByProc == nil {
		st.DroppedByProc = []DropStat{}
	}
	return st
}
