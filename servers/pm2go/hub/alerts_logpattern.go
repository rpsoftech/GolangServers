package hub

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// TypeLogPattern fires when log lines that contain a text, or match a regular
// expression, show up Count times within WindowS. Scope picks what is counted
// together: one process (default), every process of a namespace, or every
// process of the host. Docs: docs/knowledge-base/pm2go-log-pattern-alerts.md.
const TypeLogPattern = "log_pattern"

// Match modes and scopes of a log_pattern rule.
const (
	MatchContains = "contains" // plain text, the default
	MatchRegex    = "regex"    // RE2 (Go regexp), linear time

	ScopeProcess   = "process" // one alert per process, the default
	ScopeNamespace = "namespace"
	ScopeHost      = "host"
)

// Limits that keep a rule from slowing the hub.
const (
	logPatternMaxLen    = 500    // characters of the pattern
	logPatternMaxCount  = 100000 // matching lines
	logPatternMaxWindow = 86400  // seconds
	logScanMaxBytes     = 4096   // longer lines are matched on their first 4 KB only
	logSampleMax        = 200    // bytes of the sample line shown in the alert
	logBudgetPerSecond  = 2000   // lines one rule may test per second, in all its targets together
	logBudgetBurstSecs  = 2      // the budget may accumulate for this many seconds
	logPatternIdleDrop  = time.Hour
)

// validateLogPattern checks the fields only a log_pattern rule uses.
func (r *Rule) validateLogPattern() error {
	if r.Count <= 0 || r.WindowS <= 0 {
		return errors.New("count and window_s must be > 0")
	}
	if r.Count > logPatternMaxCount {
		return fmt.Errorf("count must be at most %d", logPatternMaxCount)
	}
	if r.WindowS > logPatternMaxWindow {
		return fmt.Errorf("window_s must be at most %d (one day)", logPatternMaxWindow)
	}
	if strings.TrimSpace(r.Pattern) == "" {
		return errors.New("pattern is required (the text or regular expression to look for)")
	}
	if utf8.RuneCountInString(r.Pattern) > logPatternMaxLen {
		return fmt.Errorf("pattern is too long: at most %d characters", logPatternMaxLen)
	}
	switch r.MatchMode {
	case "", MatchContains:
	case MatchRegex:
		if _, err := regexp.Compile(r.regexSource()); err != nil {
			return fmt.Errorf("pattern is not a valid regular expression (RE2 syntax, no backreferences or lookaround): %w", err)
		}
	default:
		return errors.New("match_mode must be contains or regex")
	}
	switch r.Scope {
	case "", ScopeProcess, ScopeNamespace, ScopeHost:
	default:
		return errors.New("scope must be process, namespace or host")
	}
	return nil
}

func (r *Rule) regexSource() string {
	if r.IgnoreCase {
		return "(?i)" + r.Pattern
	}
	return r.Pattern
}

// compileLogPattern prepares the matcher of a log_pattern rule. The rule was
// validated before, so a compile error cannot happen; a rule loaded from an
// old or hand-edited database row that does not compile never matches.
func compileLogPattern(r *Rule) {
	r.re, r.needle = nil, ""
	if r.MatchMode == MatchRegex {
		r.re, _ = regexp.Compile(r.regexSource())
		return
	}
	r.needle = r.Pattern
	if r.IgnoreCase {
		r.needle = strings.ToLower(r.Pattern)
	}
}

func (r *Rule) lineMatches(line string) bool {
	if len(line) > logScanMaxBytes {
		// cut on a rune boundary, a split rune would match as garbage
		n := logScanMaxBytes
		for n > 0 && !utf8.RuneStart(line[n]) {
			n--
		}
		line = line[:n]
	}
	if r.MatchMode == MatchRegex {
		return r.re != nil && r.re.MatchString(line)
	}
	if r.needle == "" {
		return false
	}
	if r.IgnoreCase {
		line = strings.ToLower(line)
	}
	return strings.Contains(line, r.needle)
}

// lpProc is what the engine remembers of one (rule, server, process): how far
// it has read the log ring and which lines matched inside the window.
type lpProc struct {
	rule     *Rule // a changed rule (new pointer) starts from scratch
	curTS    int64 // newest line timestamp read
	curN     int   // lines read that carry exactly curTS
	hits     []int64
	sample   string
	sampleTS int64
	skipped  int // lines in the window that were not tested because of the budget
	touched  time.Time
}

// lpBudget is a token bucket per rule: lines it may still test.
type lpBudget struct {
	rule   *Rule
	tokens float64
	last   time.Time
}

type lpTarget struct {
	hits    int
	skipped int
	sample  string
	sampleT int64
}

// observeLogPattern evaluates one rule against one online host.
func (e *Engine) observeLogPattern(r *Rule, sv ServerState, now time.Time) []observation {
	e.lpMu.Lock()
	defer e.lpMu.Unlock()
	if e.lpProcs == nil {
		e.lpProcs, e.lpBudgets = map[string]*lpProc{}, map[string]*lpBudget{}
	}
	e.lpSweep(now)
	bk := fmt.Sprintf("%p", r)
	b := e.lpBudgets[bk]
	if b == nil || b.rule != r {
		b = &lpBudget{rule: r, tokens: float64(e.lpRate() * logBudgetBurstSecs), last: now}
		e.lpBudgets[bk] = b
	} else if d := now.Sub(b.last); d > 0 {
		b.tokens = min(b.tokens+d.Seconds()*float64(e.lpRate()), float64(e.lpRate()*logBudgetBurstSecs))
		b.last = now
	}
	window := time.Duration(r.WindowS) * time.Second
	since := now.Add(-window)
	cutoff := since.UnixMilli()
	targets := map[string]*lpTarget{}
	var order []string
	seenProc := map[string]bool{}
	for _, p := range sv.Snapshot.Processes {
		if !matches(r.Process, p.Name) || seenProc[p.Name] {
			continue
		}
		seenProc[p.Name] = true
		label := ""
		switch r.Scope {
		case ScopeHost:
		case ScopeNamespace:
			ns := p.Namespace
			if ns == "" {
				ns = "default"
			}
			label = "namespace:" + ns
		default:
			label = p.Name
		}
		t := targets[label]
		if t == nil {
			t = &lpTarget{}
			targets[label] = t
			order = append(order, label)
		}
		k := fmt.Sprintf("%p|%s|%s", r, sv.Name, p.Name)
		st := e.lpProcs[k]
		if st == nil || st.rule != r {
			st = &lpProc{rule: r}
			e.lpProcs[k] = st
		}
		st.touched = now
		e.lpScan(r, b, st, e.reg.LogsSince(sv.Name, p.Name, since), cutoff)
		t.hits += len(st.hits)
		t.skipped += st.skipped
		if st.sample != "" && st.sampleTS >= t.sampleT {
			t.sample, t.sampleT = st.sample, st.sampleTS
		}
	}
	sort.Strings(order)
	out := make([]observation, 0, len(order))
	for _, label := range order {
		t := targets[label]
		d := fmt.Sprintf("%d log lines %s in %s (threshold %d)", t.hits, describeMatch(r), window, r.Count)
		if t.sample != "" {
			d += fmt.Sprintf("; last match: %q", t.sample)
		}
		if t.skipped > 0 {
			d += fmt.Sprintf("; %d lines were not checked: the rule reached its limit of %d lines per second", t.skipped, e.lpRate())
		}
		out = append(out, observation{server: sv.Name, proc: label, hit: t.hits >= r.Count, value: float64(t.hits), detail: d})
	}
	return out
}

func describeMatch(r *Rule) string {
	if r.MatchMode == MatchRegex {
		return fmt.Sprintf("matching /%s/", clipRunes(r.Pattern, 80))
	}
	return fmt.Sprintf("containing %q", clipRunes(r.Pattern, 80))
}

// lpScan reads the lines newer than the cursor, tests as many as the budget
// allows, and drops matches that left the window.
func (e *Engine) lpScan(r *Rule, b *lpBudget, st *lpProc, lines []logEntry, cutoff int64) {
	st.skipped = 0
	atCur := 0
	for _, l := range lines {
		if l.TS < st.curTS {
			continue
		}
		if l.TS == st.curTS {
			atCur++
			if atCur <= st.curN {
				continue
			}
		} else {
			st.curTS, st.curN, atCur = l.TS, 0, 1
		}
		st.curN = atCur
		if r.Stream != "" && l.Stream != r.Stream {
			continue
		}
		if b.tokens < 1 {
			st.skipped++
			continue
		}
		b.tokens--
		if r.lineMatches(l.Line) {
			st.hits = append(st.hits, l.TS)
			st.sample, st.sampleTS = sampleLine(l.Line), l.TS
		}
	}
	keep := st.hits[:0]
	for _, ts := range st.hits {
		if ts >= cutoff {
			keep = append(keep, ts)
		}
	}
	st.hits = keep
	if len(keep) == 0 {
		st.sample = ""
	}
}

// lpSweep forgets state of rules that were changed, deleted or never see a host again.
func (e *Engine) lpSweep(now time.Time) {
	for k, s := range e.lpProcs {
		if now.Sub(s.touched) > logPatternIdleDrop {
			delete(e.lpProcs, k)
		}
	}
	for k, b := range e.lpBudgets {
		if now.Sub(b.last) > logPatternIdleDrop {
			delete(e.lpBudgets, k)
		}
	}
}

func (e *Engine) lpRate() int {
	if e.lpLinesPerSec > 0 {
		return e.lpLinesPerSec
	}
	return logBudgetPerSecond
}

// sampleLine makes a log line safe to show in a message: control characters
// become spaces, secrets are masked, and the result is cut to logSampleMax.
func sampleLine(line string) string {
	line = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, line)
	return clipRunes(strings.TrimSpace(maskSecrets(line)), logSampleMax)
}

func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

var (
	secretKV   = regexp.MustCompile(`(?i)\b(pass(?:word|wd)?|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie|session[_-]?id)\b(["']?\s*[:=]\s*["']?)(?:bearer\s+|basic\s+)?[^\s"',;&]+`)
	secretBear = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	secretURL  = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s:/@]+):[^\s@/]+@`)
	secretBlob = regexp.MustCompile(`\b[A-Za-z0-9_-]{32,}\b`)
	secretMask = "***"
)

// maskSecrets hides the usual ways a secret appears in a log line: key=value
// pairs with a secret-like key, bearer tokens, passwords in URLs and long
// random-looking strings. It is a best effort; apps should not log secrets.
func maskSecrets(s string) string {
	s = secretURL.ReplaceAllString(s, "${1}:"+secretMask+"@")
	s = secretKV.ReplaceAllString(s, "${1}${2}"+secretMask)
	s = secretBear.ReplaceAllString(s, "${1} "+secretMask)
	return secretBlob.ReplaceAllString(s, secretMask)
}
