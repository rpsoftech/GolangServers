package hub

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func newLogs(t *testing.T, o LogOptions) *LogStore {
	t.Helper()
	ls, err := OpenLogStore(t.TempDir(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ls.Close() })
	return ls
}

func ll(name, stream, line string, ts int64) common.LogLine {
	return common.LogLine{TS: ts, Name: name, Stream: stream, Line: line}
}

func mustSearch(t *testing.T, ls *LogStore, q LogQuery) LogPage {
	t.Helper()
	p, err := ls.Search(q)
	if err != nil {
		t.Fatalf("search %+v: %v", q, err)
	}
	return p
}

func lineTexts(p LogPage) []string {
	var out []string
	for _, l := range p.Lines {
		out = append(out, l.Line)
	}
	return out
}

func seed(t *testing.T, ls *LogStore) {
	t.Helper()
	ls.Enqueue("box1", []common.LogLine{
		ll("api", "out", "GET /health 200", 1000),
		ll("api", "out", "user login ok name=alice", 2000),
		ll("api", "err", "ERROR database timeout after 30s", 3000),
		ll("worker", "out", "job 17 done", 4000),
		ll("worker", "err", "panic: nil pointer dereference", 5000),
		ll("api", "out", "100% done, files=*.log", 6000),
	})
	ls.Enqueue("box2", []common.LogLine{ll("api", "out", "user login ok name=bob", 7000)})
	ls.Flush()
}

func TestLogSearchFilters(t *testing.T) {
	ls := newLogs(t, LogOptions{})
	seed(t, ls)
	cases := []struct {
		name string
		q    LogQuery
		want []string // newest first
	}{
		{"word", LogQuery{Q: "login"}, []string{"user login ok name=bob", "user login ok name=alice"}},
		{"word case-insensitive", LogQuery{Q: "LOGIN", Server: "box1"}, []string{"user login ok name=alice"}},
		{"substring", LogQuery{Q: "timeo"}, []string{"ERROR database timeout after 30s"}},
		{"phrase", LogQuery{Q: `"login ok name=a"`}, []string{"user login ok name=alice"}},
		{"phrase must stay together", LogQuery{Q: `"ok login"`}, nil},
		{"two words are ANDed", LogQuery{Q: "login alice"}, []string{"user login ok name=alice"}},
		{"short term", LogQuery{Q: "17"}, []string{"job 17 done"}},
		{"process", LogQuery{Server: "box1", Proc: "worker"}, []string{"panic: nil pointer dereference", "job 17 done"}},
		{"server", LogQuery{Server: "box2"}, []string{"user login ok name=bob"}},
		{"time range", LogQuery{From: 2000, To: 4000}, []string{"job 17 done", "ERROR database timeout after 30s", "user login ok name=alice"}},
		{"stream", LogQuery{Stream: "err"}, []string{"panic: nil pointer dereference", "ERROR database timeout after 30s"}},
		{"errors only", LogQuery{Errors: true}, []string{"panic: nil pointer dereference", "ERROR database timeout after 30s"}},
		{"errors and text", LogQuery{Errors: true, Q: "panic"}, []string{"panic: nil pointer dereference"}},
		{"nothing matches", LogQuery{Q: "zebra"}, nil},
	}
	for _, c := range cases {
		got := lineTexts(mustSearch(t, ls, c.q))
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := ls.Search(LogQuery{Stream: "bogus"}); err == nil {
		t.Error("unknown stream accepted")
	}
}

func TestLogSearchPagination(t *testing.T) {
	ls := newLogs(t, LogOptions{RatePerSec: 1_000_000})
	var lines []common.LogLine
	for i := 1; i <= 2500; i++ {
		lines = append(lines, ll("api", "out", fmt.Sprintf("request %d handled", i), int64(i)))
	}
	ls.Enqueue("box1", lines)
	ls.Flush()
	var got []string
	q := LogQuery{Q: "handled", Limit: 400}
	pages := 0
	for {
		p := mustSearch(t, ls, q)
		pages++
		for _, l := range p.Lines {
			got = append(got, l.Line)
		}
		if p.NextBeforeID == 0 {
			break
		}
		q.BeforeID = p.NextBeforeID
	}
	if len(got) != 2500 || pages != 7 {
		t.Fatalf("got %d lines in %d pages, want 2500 in 7", len(got), pages)
	}
	for i, l := range got {
		if want := fmt.Sprintf("request %d handled", 2500-i); l != want {
			t.Fatalf("line %d = %q, want %q (order or gap)", i, l, want)
		}
	}
	if p := mustSearch(t, ls, LogQuery{Limit: 100000}); len(p.Lines) != logSearchMax {
		t.Fatalf("limit not capped: %d", len(p.Lines))
	}
}

func TestLogSearchInjectionIsHarmless(t *testing.T) {
	ls := newLogs(t, LogOptions{})
	seed(t, ls)
	nasty := []string{`"`, `""`, `"""`, `%`, `*`, `_`, `'`, `\`, `NEAR(`, `NEAR(a b)`, `a" OR "b`, `login" OR "x`, `AND`, `OR`, `NOT`, `-login`,
		`line:login`, `^login`, `login*`, `(`, `)`, `{line}: login`, `'; DROP TABLE logs; --`, `" ; DROP TABLE logs; --`, `%' OR '1'='1`,
		`logs_fts MATCH`, "\x00", strings.Repeat(`"a `, 400), "login\" NEAR(\"ok", `'%'`}
	for _, q := range nasty {
		if _, err := ls.Search(LogQuery{Q: q}); err != nil {
			t.Errorf("query %q failed: %v", q, err)
		}
		for _, field := range []func(s string) LogQuery{
			func(s string) LogQuery { return LogQuery{Server: s} }, func(s string) LogQuery { return LogQuery{Proc: s} },
			func(s string) LogQuery { return LogQuery{FP: s} }} {
			if p, err := ls.Search(field(q)); err != nil || len(p.Lines) != 0 {
				t.Errorf("filter value %q: lines=%d err=%v", q, len(p.Lines), err)
			}
		}
	}
	// A bare % or * is a literal character, not a wildcard.
	if got := lineTexts(mustSearch(t, ls, LogQuery{Q: "%"})); len(got) != 1 || !strings.Contains(got[0], "100%") {
		t.Errorf("%% matched %q", got)
	}
	if got := lineTexts(mustSearch(t, ls, LogQuery{Q: "*.log"})); len(got) != 1 {
		t.Errorf("*.log matched %q", got)
	}
	// An operator word inside quotes is only text.
	if got := mustSearch(t, ls, LogQuery{Q: "login NEAR(ok"}); len(got.Lines) != 0 {
		t.Errorf("NEAR matched %v", got.Lines)
	}
	if p := mustSearch(t, ls, LogQuery{}); len(p.Lines) != 7 {
		t.Fatalf("table damaged, %d lines left", len(p.Lines))
	}
}

func TestLogContextAndFingerprint(t *testing.T) {
	ls := newLogs(t, LogOptions{})
	seed(t, ls)
	p := mustSearch(t, ls, LogQuery{Q: "timeout"})
	if len(p.Lines) != 1 {
		t.Fatal("setup")
	}
	ctx, err := ls.Context(p.Lines[0].ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range ctx {
		got = append(got, l.Line)
	}
	// same process only (box1/api), one before and one after
	want := "user login ok name=alice|ERROR database timeout after 30s|100% done, files=*.log"
	if strings.Join(got, "|") != want {
		t.Fatalf("context = %q, want %q", got, want)
	}
	if _, err := ls.Context(999999, 5); err == nil {
		t.Fatal("context of a missing line should fail")
	}
	// issue link: all lines of one fingerprint
	ls.Enqueue("box1", []common.LogLine{ll("api", "err", "ERROR database timeout code 7", 8000), ll("api", "err", "ERROR database timeout code 8", 8500), ll("api", "err", "ERROR other thing", 9000)})
	ls.Flush()
	fp := Fingerprint("ERROR database timeout code 9")
	if got := lineTexts(mustSearch(t, ls, LogQuery{FP: fp})); len(got) != 2 { // codes 7 and 8; the seeded "after 30s" line has another shape
		t.Fatalf("fingerprint lines = %q", got)
	}
}

func TestLogTruncatesLongLines(t *testing.T) {
	ls := newLogs(t, LogOptions{})
	long := strings.Repeat("é", 20000) // 2 bytes per rune
	ls.Enqueue("box1", []common.LogLine{ll("api", "out", long, 1), ll("api", "out", strings.Repeat("x", 100), 2)})
	ls.Flush()
	p := mustSearch(t, ls, LogQuery{})
	if n := len(p.Lines[1].Line); n > logMaxLine || !strings.HasSuffix(p.Lines[1].Line, logTruncMark) {
		t.Fatalf("long line not cut: %d bytes", n)
	}
	if strings.ToValidUTF8(p.Lines[1].Line, "") != p.Lines[1].Line {
		t.Fatal("cut inside a rune")
	}
	if len(p.Lines[0].Line) != 100 {
		t.Fatal("short line changed")
	}
}

// A stalled writer must not block ingest: Enqueue returns at once, the lines
// that do not fit are counted and a marker line records the loss.
func TestLogIngestNeverBlocksAndCountsDrops(t *testing.T) {
	release := make(chan struct{})
	ls := newLogs(t, LogOptions{QueueCap: 100, RatePerSec: 1_000_000})
	ls.beforeWrite = func() { <-release } // set before the first write: the writer has seen no data yet
	const total = 5000
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < total/50; i++ {
			var b []common.LogLine
			for j := 0; j < 50; j++ {
				b = append(b, ll("api", "out", fmt.Sprintf("line %d", i*50+j), int64(i*50+j+1)))
			}
			ls.Enqueue("box1", b)
		}
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second): // generous: only a blocked producer can miss it
		t.Fatal("Enqueue blocked while the writer was stalled")
	}
	st := ls.Stats()
	if st.DroppedFull == 0 || st.DroppedFull >= total {
		t.Fatalf("dropped_queue_full = %d", st.DroppedFull)
	}
	close(release)
	ls.Flush()
	stored := mustSearch(t, ls, LogQuery{Stream: "out", Limit: 1000})
	n := int64(len(stored.Lines))
	for p := stored; p.NextBeforeID != 0; {
		p = mustSearch(t, ls, LogQuery{Stream: "out", Limit: 1000, BeforeID: p.NextBeforeID})
		n += int64(len(p.Lines))
	}
	if n+ls.Stats().DroppedFull != total {
		t.Fatalf("stored %d + dropped %d != produced %d", n, ls.Stats().DroppedFull, total)
	}
	m := mustSearch(t, ls, LogQuery{Stream: logDropStream})
	if len(m.Lines) == 0 || !strings.Contains(m.Lines[0].Line, "write queue was full") {
		t.Fatalf("no drop marker: %v", m.Lines)
	}
	if len(ls.Stats().DroppedByProc) != 1 {
		t.Fatalf("per process drops: %+v", ls.Stats().DroppedByProc)
	}
}

// 5000 lines per second for a while from one process: ingest stays fast and every line
// is either stored or counted as dropped.
func TestLogSustained5kPerSecond(t *testing.T) {
	ls := newLogs(t, LogOptions{RatePerSec: 10000})
	seconds, perSec, batch := 3, 5000, 50
	if raceOn {
		seconds = 1
	}
	var produced int64
	var worst time.Duration
	start := time.Now()
	for tick := 0; tick < seconds*perSec/batch; tick++ {
		var b []common.LogLine
		for j := 0; j < batch; j++ {
			produced++
			b = append(b, ll("api", "out", fmt.Sprintf("sustained line %d with some text to index", produced), produced))
		}
		t0 := time.Now()
		ls.Enqueue("box1", b)
		if d := time.Since(t0); d > worst {
			worst = d
		}
		time.Sleep(time.Until(start.Add(time.Duration(tick+1) * time.Second * time.Duration(batch) / time.Duration(perSec))))
	}
	ls.Flush()
	if worst > 2*time.Second { // a stalled ingest takes far longer; a slow CI box does not reach this
		t.Fatalf("slowest Enqueue took %v", worst)
	}
	st := ls.Stats()
	if st.Rows+st.Dropped != produced {
		t.Fatalf("rows %d + dropped %d != produced %d", st.Rows, st.Dropped, produced)
	}
	t.Logf("produced %d, stored %d, dropped %d, slowest Enqueue %v", produced, st.Rows, st.Dropped, worst)
}

func TestLogPerProcessRateLimit(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	ls := newLogs(t, LogOptions{RatePerSec: 10, Now: clock})
	batch := func(name string, n int) []common.LogLine {
		var b []common.LogLine
		for i := 0; i < n; i++ {
			b = append(b, ll(name, "out", fmt.Sprintf("%s %d", name, i), int64(i+1)))
		}
		return b
	}
	ls.Enqueue("box1", batch("noisy", 100)) // burst allowance is 2 seconds' worth = 20
	ls.Enqueue("box1", batch("quiet", 5))   // another process has its own budget
	ls.Flush()
	if n := len(mustSearch(t, ls, LogQuery{Proc: "noisy", Stream: "out"}).Lines); n != 20 {
		t.Fatalf("noisy stored %d, want 20", n)
	}
	if n := len(mustSearch(t, ls, LogQuery{Proc: "quiet", Stream: "out"}).Lines); n != 5 {
		t.Fatalf("quiet stored %d, want 5", n)
	}
	m := mustSearch(t, ls, LogQuery{Proc: "noisy", Stream: logDropStream})
	if len(m.Lines) != 1 || !strings.Contains(m.Lines[0].Line, "80 over the rate limit of 10 lines/s") {
		t.Fatalf("marker = %v", m.Lines)
	}
	mu.Lock()
	now = now.Add(time.Second) // one second refills 10 lines
	mu.Unlock()
	ls.Enqueue("box1", batch("noisy", 30))
	ls.Flush()
	if n := len(mustSearch(t, ls, LogQuery{Proc: "noisy", Stream: "out"}).Lines); n != 30 {
		t.Fatalf("after refill noisy has %d, want 30", n)
	}
	if ls.Stats().DroppedRate != 80+20 {
		t.Fatalf("dropped_rate_limited = %d", ls.Stats().DroppedRate)
	}
}

func TestLogRetentionByAge(t *testing.T) {
	now := time.Now()
	ls := newLogs(t, LogOptions{RetentionDays: 2, Now: func() time.Time { return now }})
	day := int64(24 * time.Hour / time.Millisecond)
	nowMs := now.UnixMilli()
	ls.Enqueue("box1", []common.LogLine{ll("api", "out", "three days old", nowMs-3*day), ll("api", "out", "one day old", nowMs-day), ll("api", "out", "fresh", nowMs)})
	ls.Flush()
	n, err := ls.Prune()
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, err %v", n, err)
	}
	if got := lineTexts(mustSearch(t, ls, LogQuery{})); strings.Join(got, "|") != "fresh|one day old" {
		t.Fatalf("left %q", got)
	}
	if got := mustSearch(t, ls, LogQuery{Q: "three"}); len(got.Lines) != 0 {
		t.Fatal("deleted line is still in the text index")
	}
}

// Soak: far more data than the size limit is written while the pruner runs; the
// file stays within a small multiple of the limit and the newest lines are kept.
func TestLogRetentionBoundsFileSize(t *testing.T) {
	maxMB, perRound, rounds := 2, 1000, 24
	if raceOn {
		maxMB, perRound, rounds = 1, 400, 20
	}
	ls := newLogs(t, LogOptions{MaxMB: maxMB, RatePerSec: 10_000_000, QueueCap: 100000, PruneChunk: 300})
	pad := strings.Repeat("0123456789abcdef", 8) // 128 bytes of text per line
	id := 0
	var worst, worstPeak int64
	for round := 0; round < rounds; round++ {
		var b []common.LogLine
		for i := 0; i < perRound; i++ {
			id++
			b = append(b, ll("api", "out", fmt.Sprintf("soak %d %s", id, pad), time.Now().UnixMilli()))
		}
		ls.Enqueue("box1", b)
		ls.Flush()
		peak := ls.FileBytes() // before the prune: the most the file ever holds between two prune ticks
		if _, err := ls.Prune(); err != nil {
			t.Fatal(err)
		}
		if peak > worstPeak {
			worstPeak = peak
		}
		if st, err := os.Stat(ls.path); err == nil && st.Size() > worst { // the database file; the WAL is bounded separately
			worst = st.Size()
		}
		if round%8 == 0 {
			t.Logf("round %d: peak %d KB, after prune %d KB, rows %d", round, peak>>10, ls.FileBytes()>>10, ls.Stats().Rows)
		}
	}
	// 24k lines of ~140 bytes plus the index is ~15 MB without retention. After each prune the file
	// is back near the limit; between prunes it grows by what was ingested, one round (about 0.7 MB) here.
	if limit := int64(maxMB) << 20 * 3 / 2; worst > limit {
		t.Fatalf("database file after prune reached %d bytes, limit %d", worst, limit)
	}
	if limit := int64(maxMB) << 20 * 4; worstPeak > limit {
		t.Fatalf("file plus WAL peak %d bytes, limit %d", worstPeak, limit)
	}
	st := ls.Stats()
	if st.Rows == 0 || st.Rows >= int64(id)/2 {
		t.Fatalf("rows left = %d of %d", st.Rows, id)
	}
	newest := mustSearch(t, ls, LogQuery{Limit: 1}).Lines[0].Line
	if !strings.HasPrefix(newest, fmt.Sprintf("soak %d ", id)) {
		t.Fatalf("newest line lost: %q", newest)
	}
	t.Logf("%d lines written, %d kept, worst file size %d KB", id, st.Rows, worst>>10)
}

func TestLogDelete(t *testing.T) {
	ls := newLogs(t, LogOptions{})
	seed(t, ls)
	if n, err := ls.Delete("box1", "worker", 0); err != nil || n != 2 {
		t.Fatalf("deleted %d, err %v", n, err)
	}
	if n, _ := ls.Delete("", "", 3000); n != 2 { // api lines at 1000 and 2000
		t.Fatalf("deleted %d older than 3000", n)
	}
	if got := mustSearch(t, ls, LogQuery{Q: "database"}); len(got.Lines) != 1 {
		t.Fatal("index lost a surviving line")
	}
	if src := ls.Sources(); len(src) != 2 {
		t.Fatalf("sources = %v", src)
	}
}

func TestLogsSurviveRestartAndPreloadRing(t *testing.T) {
	home := t.TempDir()
	ls, err := OpenLogStore(home, LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var lines []common.LogLine
	for i := 1; i <= 50; i++ {
		lines = append(lines, ll("api", "out", fmt.Sprintf("before restart %d", i), int64(i)))
	}
	ls.Enqueue("box1", lines)
	if err := ls.Close(); err != nil { // Close writes what is queued
		t.Fatal(err)
	}
	ls, err = OpenLogStore(home, LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	if n := ls.Stats().Rows; n != 50 {
		t.Fatalf("rows after restart = %d", n)
	}
	e := setup(t)
	e.reg.AttachLogStore(ls)
	ring := e.reg.RecentLogs("box1", "api", 0)
	if len(ring) != 50 || ring[0].Line != "before restart 1" || ring[49].Line != "before restart 50" {
		t.Fatalf("ring after preload has %d lines", len(ring))
	}
	if got := e.reg.LogsSince("box1", "api", time.UnixMilli(40)); len(got) != 11 {
		t.Fatalf("LogsSince = %d lines", len(got))
	}
	// new lines go to ring and database
	e.reg.OnLogs("box1", []common.LogLine{ll("api", "out", "after restart", 100)})
	ls.Flush()
	if r := e.reg.RecentLogs("box1", "api", 1); len(r) != 1 || r[0].Line != "after restart" {
		t.Fatal("ring not updated")
	}
	if p := mustSearch(t, ls, LogQuery{Q: "after restart"}); len(p.Lines) != 1 {
		t.Fatal("OnLogs did not reach the store")
	}
}

func TestLogMigrationsAreConsecutive(t *testing.T) {
	for i, m := range logMigrations {
		if m.version != i+1 {
			t.Fatalf("log migration %d has version %d", i, m.version)
		}
	}
}
