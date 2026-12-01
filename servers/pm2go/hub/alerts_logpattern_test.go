package hub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// logRule is a log_pattern rule that fires from the first pass unless mod changes it.
func logRule(t *testing.T, e *env, mod func(*Rule)) Rule {
	t.Helper()
	r := Rule{Name: "refused", Enabled: true, Level: "critical", Type: TypeLogPattern, Pattern: "connection refused",
		Count: 3, WindowS: 120, Chats: []string{"2"}, NotifyResolved: true}
	if mod != nil {
		mod(&r)
	}
	out, err := e.eng.AddRule(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// feed appends lines to the ring of a process, stamped with the fake clock (a fake log stream).
func (e *env) feed(server, name, stream string, lines ...string) {
	g := e.reg.ringFor(server, name)
	for _, l := range lines {
		g.add(logEntry{TS: e.clock.UnixMilli(), Stream: stream, Line: l})
	}
}

func (e *env) onlineProcs(server string, procs ...common.ProcessInfo) {
	e.setSnapshot(server, 5, procs...)
}

func TestLogPatternSustainedFiresRemindsAndResolves(t *testing.T) {
	e := setup(t)
	logRule(t, e, func(r *Rule) { r.DurationS = 60; r.RepeatS = 300 })
	e.onlineProcs("s1", proc("api", 1, "online"))
	e.feed("s1", "api", "err", "dial tcp 10.0.0.5:5432: connection refused", "dial tcp: connection refused", "ok line", "connection refused again")
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "pending" || a[0].Value != 3 {
		t.Fatalf("want one pending alert with 3 hits, got %+v", a)
	}
	e.advance(30 * time.Second)
	if a := e.eng.Active(); a[0].State != "pending" {
		t.Fatalf("fired before the sustained time: %+v", a)
	}
	e.feed("s1", "api", "err", "connection refused") // keeps the window full
	e.advance(31 * time.Second)
	a := e.eng.Active()
	if len(a) != 1 || a[0].State != "firing" {
		t.Fatalf("want firing, got %+v", a)
	}
	msgs := e.tg.waitLong(t, 1)
	txt := msgs[0]["text"].(string)
	if !strings.Contains(txt, "api") || !strings.Contains(txt, "containing") || !strings.Contains(txt, "last match") {
		t.Fatalf("message lacks pattern or sample: %s", txt)
	}
	// reminder after RepeatS while still firing
	e.feed("s1", "api", "err", "connection refused")
	e.advance(5 * time.Minute)
	e.feed("s1", "api", "err", "connection refused", "connection refused", "connection refused")
	e.advance(time.Second)
	msgs = e.tg.waitLong(t, 2)
	if !strings.Contains(msgs[1]["text"].(string), "still firing") {
		t.Fatalf("no reminder: %v", msgs[1]["text"])
	}
	// the window slides past every match: resolved
	e.advance(3 * time.Minute)
	e.advance(11 * time.Second)
	if len(e.eng.Active()) != 0 {
		t.Fatalf("should be resolved: %+v", e.eng.Active())
	}
	msgs = e.tg.waitLong(t, 3)
	if !strings.Contains(msgs[2]["text"].(string), "RESOLVED") {
		t.Fatalf("no resolved message: %v", msgs[2]["text"])
	}
}

func TestLogPatternDoesNotCountALineTwice(t *testing.T) {
	e := setup(t)
	logRule(t, e, func(r *Rule) { r.Count = 2 })
	e.onlineProcs("s1", proc("api", 1, "online"))
	e.feed("s1", "api", "out", "connection refused") // one line, many passes
	for i := 0; i < 5; i++ {
		e.advance(time.Second)
	}
	if len(e.eng.Active()) != 0 {
		t.Fatalf("one line counted more than once: %+v", e.eng.Active())
	}
	e.feed("s1", "api", "out", "connection refused") // same millisecond as the next pass reads
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].Value != 2 {
		t.Fatalf("want 2 hits, got %+v", a)
	}
	e.feed("s1", "api", "out", "connection refused") // same timestamp as the two before
	e.eng.Evaluate()
	if a := e.eng.Active(); a[0].Value != 3 {
		t.Fatalf("a line with an already seen timestamp was missed: %+v", a)
	}
}

func TestLogPatternRegexIgnoreCaseAndStream(t *testing.T) {
	e := setup(t)
	logRule(t, e, func(r *Rule) {
		r.MatchMode, r.Pattern, r.IgnoreCase, r.Stream, r.Count = MatchRegex, `timeout after \d+ms`, true, "err", 2
	})
	e.onlineProcs("s1", proc("api", 1, "online"))
	e.feed("s1", "api", "out", "TIMEOUT after 5ms") // wrong stream
	e.feed("s1", "api", "err", "Timeout After 250ms", "timeout after ms", "TIMEOUT after 9ms")
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].Value != 2 || !strings.Contains(a[0].Detail, `matching /timeout after \d+ms/`) {
		t.Fatalf("got %+v", a)
	}
}

func TestLogPatternCaseSensitiveByDefault(t *testing.T) {
	e := setup(t)
	logRule(t, e, func(r *Rule) { r.Count = 1 })
	e.onlineProcs("s1", proc("api", 1, "online"))
	e.feed("s1", "api", "out", "Connection Refused")
	e.eng.Evaluate()
	if len(e.eng.Active()) != 0 {
		t.Fatalf("case-sensitive rule matched: %+v", e.eng.Active())
	}
}

func TestLogPatternRespectsSilence(t *testing.T) {
	e := setup(t)
	logRule(t, e, nil)
	if _, err := e.eng.sil.Create(Silence{TSEnd: e.clock.Add(time.Hour).UnixMilli()}, e.clock); err != nil {
		t.Fatal(err)
	}
	e.onlineProcs("s1", proc("api", 1, "online"))
	e.feed("s1", "api", "err", "connection refused", "connection refused", "connection refused")
	e.eng.Evaluate()
	e.advance(time.Second)
	e.idle(t)
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "firing" {
		t.Fatalf("alert should still fire: %+v", a)
	}
	if e.tg.count() != 0 {
		t.Fatalf("message sent through a silence: %d", e.tg.count())
	}
	rows, _ := e.eng.History(10)
	if len(rows) != 1 || rows[0]["silenced"] != true {
		t.Fatalf("want one silenced history row: %v", rows)
	}
}

func TestLogPatternScopes(t *testing.T) {
	nsProc := func(name, ns string) common.ProcessInfo { p := proc(name, 1, "online"); p.Namespace = ns; return p }
	for _, tc := range []struct {
		scope string
		want  []string
	}{{"", []string{"a", "b", "c"}}, {ScopeNamespace, []string{"namespace:web"}}, {ScopeHost, []string{""}}} {
		e2 := setup(t)
		e2.onlineProcs("s1", nsProc("a", "web"), nsProc("b", "web"), nsProc("c", "jobs"))
		logRule(t, e2, func(r *Rule) { r.Pattern, r.Count, r.Scope = "boom", 2, tc.scope })
		e2.feed("s1", "a", "out", "boom")
		e2.feed("s1", "b", "out", "boom")
		e2.feed("s1", "c", "out", "boom")
		e2.eng.Evaluate()
		var got []string
		for _, a := range e2.eng.Active() {
			got = append(got, a.Process)
		}
		if tc.scope == "" { // one line per process is below the count of 2
			if len(got) != 0 {
				t.Fatalf("process scope: %v", got)
			}
			continue
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Fatalf("scope %q: got %v want %v", tc.scope, got, tc.want)
		}
	}
}

func TestLogPatternBudgetBoundsWorkAndSaysSo(t *testing.T) {
	e := setup(t)
	e.eng.lpLinesPerSec = 10 // bucket of 20 lines
	logRule(t, e, func(r *Rule) { r.Pattern, r.Count = "x", 5 })
	e.onlineProcs("s1", proc("api", 1, "online"))
	lines := make([]string, 1000)
	for i := range lines {
		lines[i] = "x"
	}
	e.feed("s1", "api", "out", lines...)
	e.eng.Evaluate()
	a := e.eng.Active()
	if len(a) != 1 || a[0].Value != 20 || !strings.Contains(a[0].Detail, "980 lines were not checked") {
		t.Fatalf("budget not applied or not reported: %+v", a)
	}
	e.advance(time.Second) // 10 more tokens, but only new lines are read: the skipped ones are gone for good
	if a := e.eng.Active(); a[0].Value != 20 {
		t.Fatalf("old lines were read again: %+v", a)
	}
	e.feed("s1", "api", "out", lines[:30]...)
	e.advance(time.Second)
	if a := e.eng.Active(); a[0].Value != 40 {
		t.Fatalf("want 20 more hits (10 tokens kept + 10 refilled), got %+v", a)
	}
}

func TestLogPatternSampleIsMaskedAndShort(t *testing.T) {
	e := setup(t)
	logRule(t, e, func(r *Rule) { r.Pattern, r.Count = "login", 1 })
	e.onlineProcs("s1", proc("api", 1, "online"))
	e.feed("s1", "api", "out", "login failed password=hunter2 for https://bob:s3cret@db.example/x\nnext "+strings.Repeat("y", 400))
	e.eng.Evaluate()
	d := e.eng.Active()[0].Detail
	for _, bad := range []string{"hunter2", "s3cret", "\n"} {
		if strings.Contains(d, bad) {
			t.Fatalf("detail leaks %q: %s", bad, d)
		}
	}
	if !strings.Contains(d, "password=***") || len(d) > 600 {
		t.Fatalf("detail: %d bytes: %s", len(d), d)
	}
}

func TestMaskSecrets(t *testing.T) {
	for in, want := range map[string]string{
		"token=abc123 ok":                          "token=*** ok",
		`{"password": "p w"}`:                      `{"password": "*** w"}`,
		"Authorization: Bearer abcdefgh12345":      "Authorization: ***",
		"GET https://u:pw@host/x":                  "GET https://u:***@host/x",
		"key " + strings.Repeat("A1", 20) + " end": "key *** end",
		"nothing secret here":                      "nothing secret here",
	} {
		if got := maskSecrets(in); got != want {
			t.Errorf("maskSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLogPatternValidation(t *testing.T) {
	base := Rule{Name: "x", Level: "warning", Type: TypeLogPattern, Pattern: "boom", Count: 1, WindowS: 60}
	cases := map[string]func(*Rule){
		"pattern is required":                func(r *Rule) { r.Pattern = "  " },
		"pattern is too long":                func(r *Rule) { r.Pattern = strings.Repeat("a", 501) },
		"not a valid regular expression":     func(r *Rule) { r.MatchMode, r.Pattern = MatchRegex, "(a" },
		"RE2 syntax":                         func(r *Rule) { r.MatchMode, r.Pattern = MatchRegex, `(a)\1` },
		"match_mode must be":                 func(r *Rule) { r.MatchMode = "glob" },
		"scope must be":                      func(r *Rule) { r.Scope = "cluster" },
		"count and window_s must be > 0":     func(r *Rule) { r.Count = 0 },
		"window_s must be at most":           func(r *Rule) { r.WindowS = 86401 },
		"count must be at most":              func(r *Rule) { r.Count = 100001 },
		"stream must be out, err or empty":   func(r *Rule) { r.Stream = "both" },
		"duration_s and repeat_s must be >=": func(r *Rule) { r.DurationS = -1 },
	}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for want, mod := range cases {
		r := base
		mod(&r)
		if err := r.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want error containing %q, got %v", want, err)
		}
	}
	long := base
	long.MatchMode, long.Pattern = MatchRegex, strings.Repeat("(a|b)*", 80) // catastrophic in a backtracking engine, linear in RE2
	if err := long.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLogPatternRegexIsLinearTime(t *testing.T) {
	r := Rule{Name: "x", Level: "info", Type: TypeLogPattern, MatchMode: MatchRegex, Pattern: `(a+)+$`, Count: 1, WindowS: 60}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	compileRule(&r)
	line := strings.Repeat("a", 3000) + "!"
	start := time.Now()
	for i := 0; i < 50; i++ {
		if r.lineMatches(line) {
			t.Fatal("must not match")
		}
	}
	if d := time.Since(start); d > 30*time.Second { // a backtracking engine would not finish at all
		t.Fatalf("regex too slow: %s", d)
	}
}

func TestLogPatternRuleJSONShapeAndUpdate(t *testing.T) {
	e := setup(t)
	r := logRule(t, e, func(r *Rule) { r.MatchMode, r.Pattern, r.IgnoreCase, r.Scope = MatchRegex, "a.b", true, ScopeHost })
	b, _ := json.Marshal(r)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for k, want := range map[string]any{"type": "log_pattern", "pattern": "a.b", "match_mode": "regex", "ignore_case": true, "scope": "host", "count": float64(3), "window_s": float64(120)} {
		if m[k] != want {
			t.Errorf("json %s = %v, want %v", k, m[k], want)
		}
	}
	// a stored rule comes back compiled after a reload, and an update starts from a clean state
	if err := e.eng.loadRules(); err != nil {
		t.Fatal(err)
	}
	e.onlineProcs("s1", proc("api", 1, "online"))
	e.feed("s1", "api", "out", "A-B", "a/b", "axb")
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].Value != 3 {
		t.Fatalf("after reload: %+v", a)
	}
	r.Pattern = "zzz"
	if _, err := e.eng.UpdateRule(r.ID, r); err != nil {
		t.Fatal(err)
	}
	e.eng.Evaluate()
	if len(e.eng.Active()) != 0 {
		t.Fatalf("updated rule kept old matches: %+v", e.eng.Active())
	}
}

// A long line is cut at a rune boundary: a split rune would read as U+FFFD
// and match a rule that looks for it.
func TestLogPatternCutKeepsRunesWhole(t *testing.T) {
	r := Rule{Name: "x", Level: "info", Type: TypeLogPattern, MatchMode: MatchRegex, Pattern: `\x{FFFD}`, Count: 1, WindowS: 60}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	compileRule(&r)
	// the two byte rune starts at byte 4095 and would be cut in half at 4096
	line := strings.Repeat("a", logScanMaxBytes-1) + "é" + "tail"
	if r.lineMatches(line) {
		t.Fatal("the cut split a rune")
	}
	// text before the cut still matches
	c := Rule{Name: "y", Level: "info", Type: TypeLogPattern, Pattern: "needle", Count: 1, WindowS: 60}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	compileRule(&c)
	if !c.lineMatches("needle" + strings.Repeat("é", logScanMaxBytes)) {
		t.Fatal("match before the cut was lost")
	}
}
