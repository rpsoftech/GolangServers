package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- fake servers ----

// fakeHTTP records JSON posts and answers with the next scripted status.
type fakeHTTP struct {
	srv    *httptest.Server
	mu     sync.Mutex
	reqs   []fakeReq
	script []int // statuses to answer, then 200
	retry  string
}

type fakeReq struct {
	path string
	hdr  http.Header
	body []byte
	at   time.Time
}

func newFakeHTTP(t *testing.T, status ...int) *fakeHTTP {
	f := &fakeHTTP{script: status}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, fakeReq{r.URL.Path, r.Header.Clone(), b, time.Now()})
		code := 200
		if len(f.script) > 0 {
			code, f.script = f.script[0], f.script[1:]
		}
		retry := f.retry
		f.mu.Unlock()
		if retry != "" && code == 429 {
			w.Header().Set("Retry-After", retry)
		}
		w.WriteHeader(code)
		io.WriteString(w, "ok")
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeHTTP) got() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeReq(nil), f.reqs...)
}

// fakeSMTP is a minimal in-process SMTP server (EHLO, STARTTLS, AUTH PLAIN, MAIL, RCPT, DATA).
type fakeSMTP struct {
	ln       net.Listener
	mu       sync.Mutex
	msgs     []smtpMsg
	tlsCfg   *tls.Config // non-nil: offer STARTTLS (or speak TLS from the start when implicit)
	implicit bool
	wantUser string
	wantPass string
	rejectTo bool
}

type smtpMsg struct {
	from, auth string
	to         []string
	data       string
	secure     bool
}

func newFakeSMTP(t *testing.T, tlsCfg *tls.Config, implicit bool) *fakeSMTP {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln, tlsCfg: tlsCfg, implicit: implicit}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	secure := false
	if f.implicit {
		c = tls.Server(c, f.tlsCfg)
		secure = true
	}
	r := bufio.NewReader(c)
	say := func(s string) { io.WriteString(c, s+"\r\n") }
	say("220 fake ESMTP")
	var m smtpMsg
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			ext := []string{"250-fake", "250-AUTH PLAIN"}
			if f.tlsCfg != nil && !secure {
				ext = append(ext, "250-STARTTLS")
			}
			ext = append(ext, "250 8BITMIME")
			for _, e := range ext {
				say(e)
			}
		case cmd == "STARTTLS":
			say("220 go ahead")
			c = tls.Server(c, f.tlsCfg)
			r = bufio.NewReader(c)
			say = func(s string) { io.WriteString(c, s+"\r\n") }
			secure = true
		case strings.HasPrefix(cmd, "AUTH PLAIN"):
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(line[len("AUTH PLAIN"):]))
			parts := strings.Split(string(raw), "\x00")
			if len(parts) == 3 && parts[1] == f.wantUser && parts[2] == f.wantPass {
				m.auth = parts[1]
				say("235 ok")
			} else {
				say("535 bad credentials")
			}
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			m.from = strings.Trim(line[len("MAIL FROM:"):], "<> ")
			if i := strings.Index(m.from, ">"); i > 0 {
				m.from = m.from[:i]
			}
			say("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			if f.rejectTo {
				say("550 no such user")
				continue
			}
			to := strings.Trim(line[len("RCPT TO:"):], "<> ")
			m.to = append(m.to, to)
			say("250 ok")
		case cmd == "DATA":
			say("354 go")
			var b bytes.Buffer
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, ".")) // dot-unstuffing is enough for tests
			}
			m.data, m.secure = b.String(), secure
			f.mu.Lock()
			f.msgs = append(f.msgs, m)
			f.mu.Unlock()
			m = smtpMsg{}
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (f *fakeSMTP) got() []smtpMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]smtpMsg(nil), f.msgs...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fastDispatcher is a Dispatcher on a fresh store with no rate limit and short backoff.
func fastDispatcher(t *testing.T) (*Dispatcher, *Store) {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	d := NewDispatcher(store)
	d.interval = func(string) time.Duration { return 0 }
	d.backoff = func(int) time.Duration { return 10 * time.Millisecond }
	return d, store
}

func sample(state string) Message {
	return Message{State: state, Level: "critical", Rule: "Disk almost full", Server: "web-1", Process: "api",
		Detail: "disk 97.0% <of> 100 GB & rising", Time: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)}
}

// ---- channels deliver against fakes ----

func TestSlackChannelPostsMrkdwn(t *testing.T) {
	f := newFakeHTTP(t)
	d, _ := fastDispatcher(t)
	x, err := d.Create(Destination{Kind: KindSlack, Name: "ops", Enabled: true, MinLevel: "info", URL: f.srv.URL + "/services/T0/B0/XYZ-secret"})
	if err != nil {
		t.Fatal(err)
	}
	d.Notify(sample(StateFiring), Route{})
	waitFor(t, "slack post", func() bool { return len(f.got()) == 1 })
	req := f.got()[0]
	var p struct {
		Text   string
		Blocks []struct {
			Text struct{ Type, Text string }
		}
	}
	if err := json.Unmarshal(req.body, &p); err != nil || req.path != "/services/T0/B0/XYZ-secret" {
		t.Fatalf("path %q body %s err %v", req.path, req.body, err)
	}
	txt := p.Blocks[0].Text.Text
	if p.Blocks[0].Text.Type != "mrkdwn" || !strings.Contains(txt, "*CRITICAL*") || !strings.Contains(txt, "*web-1 / api*") ||
		!strings.Contains(txt, "&lt;of&gt; 100 GB &amp; rising") || !strings.Contains(p.Text, "CRITICAL Disk almost full") {
		t.Fatalf("slack payload: %s", req.body)
	}
	if err := d.Test(context.Background(), x.ID); err != nil {
		t.Fatal(err)
	}
}

func TestWebhookSignsBodyAndRetries(t *testing.T) {
	f := newFakeHTTP(t, 500, 503) // two server errors, then success
	d, _ := fastDispatcher(t)
	d.Create(Destination{Kind: KindWebhook, Name: "hook", Enabled: true, MinLevel: "info", URL: f.srv.URL + "/in", Secret: "s3cr3t-key"})
	d.Notify(sample(StateFiring), Route{})
	waitFor(t, "3 attempts", func() bool { return len(f.got()) == 3 })
	waitFor(t, "idle", func() bool { return d.Pending() == 0 })
	for i, req := range f.got() {
		if want := Sign("s3cr3t-key", req.body); req.hdr.Get(SignatureHeader) != want || !strings.HasPrefix(want, "sha256=") {
			t.Fatalf("attempt %d signature %q, want %q", i, req.hdr.Get(SignatureHeader), want)
		}
	}
	var p map[string]any
	json.Unmarshal(f.got()[2].body, &p)
	if p["state"] != "firing" || p["level"] != "critical" || p["rule"] != "Disk almost full" || p["server"] != "web-1" ||
		p["process"] != "api" || p["time"] != "2026-03-04T05:06:07Z" {
		t.Fatalf("payload %v", p)
	}
	res, _ := d.Deliveries(0, 10)
	if len(res) != 1 || res[0]["status"] != DeliveryOK || res[0]["attempts"] != int64(3) {
		t.Fatalf("deliveries %v", res)
	}
}

func TestWebhookWithoutSecretHasNoSignatureAndClientErrorIsFinal(t *testing.T) {
	f := newFakeHTTP(t, 400)
	d, _ := fastDispatcher(t)
	d.Create(Destination{Kind: KindWebhook, Name: "hook", Enabled: true, MinLevel: "info", URL: f.srv.URL})
	d.Notify(sample(StateFiring), Route{})
	waitFor(t, "idle", func() bool { return d.Pending() == 0 })
	if reqs := f.got(); len(reqs) != 1 || reqs[0].hdr.Get(SignatureHeader) != "" {
		t.Fatalf("a 400 must not be retried and an unsigned hook has no header: %d %v", len(reqs), reqs[0].hdr)
	}
	res, _ := d.Deliveries(0, 10)
	if res[0]["status"] != DeliveryFailed || !strings.Contains(res[0]["error"].(string), "400") {
		t.Fatalf("deliveries %v", res)
	}
}

func TestRetryAfterIsHonouredOn429(t *testing.T) {
	f := newFakeHTTP(t, 429)
	f.retry = "1"
	d, _ := fastDispatcher(t)
	d.Create(Destination{Kind: KindWebhook, Name: "hook", Enabled: true, MinLevel: "info", URL: f.srv.URL})
	d.Notify(sample(StateFiring), Route{})
	waitFor(t, "2 attempts", func() bool { return len(f.got()) == 2 })
	if gap := f.got()[1].at.Sub(f.got()[0].at); gap < 900*time.Millisecond {
		t.Fatalf("retried after %s, Retry-After asked for 1s", gap)
	}
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	f := newFakeHTTP(t, 500, 500, 500, 500, 500, 500)
	d, store := fastDispatcher(t)
	d.Create(Destination{Kind: KindWebhook, Name: "hook", Enabled: true, MinLevel: "info", URL: f.srv.URL})
	var hist int64
	res, _ := store.db.Exec(`INSERT INTO alert_history(ts,state,notified) VALUES(1,'firing',0)`)
	hist, _ = res.LastInsertId()
	d.Notify(sample(StateFiring), Route{HistoryID: hist})
	waitFor(t, "idle", func() bool { return d.Pending() == 0 })
	if n := len(f.got()); n != d.maxAttempts {
		t.Fatalf("%d attempts, want %d", n, d.maxAttempts)
	}
	var n int
	var nerr string
	store.db.QueryRow(`SELECT notified, notify_error FROM alert_history WHERE id=?`, hist).Scan(&n, &nerr)
	if n != 0 || !strings.Contains(nerr, "hook") || !strings.Contains(nerr, "500") {
		t.Fatalf("history notified=%d error=%q", n, nerr)
	}
}

func TestPerDestinationRateLimit(t *testing.T) {
	f := newFakeHTTP(t)
	d, _ := fastDispatcher(t)
	d.interval = func(string) time.Duration { return 250 * time.Millisecond }
	d.Create(Destination{Kind: KindWebhook, Name: "a", Enabled: true, MinLevel: "info", URL: f.srv.URL + "/a"})
	d.Create(Destination{Kind: KindWebhook, Name: "b", Enabled: true, MinLevel: "info", URL: f.srv.URL + "/b"})
	for i := 0; i < 3; i++ {
		d.Notify(sample(StateFiring), Route{})
	}
	waitFor(t, "6 posts", func() bool { return len(f.got()) == 6 })
	at := map[string][]time.Time{}
	for _, r := range f.got() {
		at[r.path] = append(at[r.path], r.at)
	}
	for p, ts := range at {
		for i := 1; i < len(ts); i++ {
			if gap := ts[i].Sub(ts[i-1]); gap < 200*time.Millisecond {
				t.Fatalf("%s: messages %s apart, want >= 250ms", p, gap)
			}
		}
	}
	// the two destinations run in parallel: 3 messages at 250ms spacing take about 500ms, not 1.5s
	if span := f.got()[5].at.Sub(f.got()[0].at); span > 1200*time.Millisecond {
		t.Fatalf("destinations were serialised: %s", span)
	}
}

func TestTelegramRetriesOn429WithRetryAfter(t *testing.T) {
	var mu sync.Mutex
	var hits []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, time.Now())
		n := len(hits)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(429)
			io.WriteString(w, `{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":1}}`)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	d, _ := fastDispatcher(t)
	d.apiBase = srv.URL
	d.Create(Destination{Kind: KindTelegram, Name: "t", Enabled: true, MinLevel: "info", ChatID: "7", BotToken: "123:BOT"})
	d.Notify(sample(StateFiring), Route{})
	waitFor(t, "idle", func() bool { return d.Pending() == 0 })
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 2 || hits[1].Sub(hits[0]) < 900*time.Millisecond {
		t.Fatalf("hits %v", hits)
	}
}

func parseMail(t *testing.T, raw string) (*mail.Message, string, string) {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(m.Body, params["boundary"])
	parts := map[string]string{}
	for {
		p, err := mr.NextPart()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(quotedprintable.NewReader(p))
		typ, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		parts[typ] = string(b)
	}
	return m, parts["text/plain"], parts["text/html"]
}

func TestEmailPlainAuthAndMultipart(t *testing.T) {
	f := newFakeSMTP(t, nil, false)
	f.wantUser, f.wantPass = "mailer", "smtp-pass-1"
	d, _ := fastDispatcher(t)
	d.Create(Destination{Kind: KindEmail, Name: "mail", Enabled: true, MinLevel: "info", SMTPHost: "127.0.0.1", SMTPPort: f.port(), SMTPSecurity: "none",
		SMTPUser: "mailer", SMTPPassword: "smtp-pass-1", From: "pm2go <pm2go@example.com>", To: []string{"a@example.com", "Bob <b@example.com>"}})
	msg := sample(StateFiring)
	msg.Rule = "Disk\r\nBcc: evil@example.com" // header injection attempt
	d.Notify(msg, Route{})
	waitFor(t, "mail", func() bool { return len(f.got()) == 1 })
	got := f.got()[0]
	if got.auth != "mailer" || got.from != "pm2go@example.com" || len(got.to) != 2 || got.to[1] != "b@example.com" {
		t.Fatalf("envelope %+v", got)
	}
	m, plain, htm := parseMail(t, got.data)
	subj, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	if subj != "[CRITICAL] Disk  Bcc: evil@example.com - web-1 / api" || m.Header.Get("Bcc") != "" {
		t.Fatalf("subject %q, bcc %q", subj, m.Header.Get("Bcc"))
	}
	if !strings.Contains(plain, "disk 97.0% <of> 100 GB & rising") || !strings.Contains(htm, "&lt;of&gt; 100 GB &amp; rising") {
		t.Fatalf("bodies\nplain: %s\nhtml: %s", plain, htm)
	}
	// wrong password: permanent failure, recorded, not retried
	d.mu.Lock()
	d.dests[0].SMTPPassword = "wrong"
	d.mu.Unlock()
	d.Notify(sample(StateResolved), Route{})
	waitFor(t, "idle", func() bool { return d.Pending() == 0 })
	res, _ := d.Deliveries(0, 10)
	if res[0]["status"] != DeliveryFailed || res[0]["attempts"] != int64(1) || !strings.Contains(res[0]["error"].(string), "535") {
		t.Fatalf("deliveries %v", res)
	}
	subjRes := emailSubject(sample(StateResolved))
	if subjRes != "[RESOLVED] Disk almost full - web-1 / api" {
		t.Fatalf("resolved subject %q", subjRes)
	}
}

func selfSigned(t *testing.T) *tls.Config {
	t.Helper()
	c, k := writeCert(t, t.TempDir(), "127.0.0.1")
	pair, err := tls.LoadX509KeyPair(c, k)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}}
}

func TestEmailStartTLSAndImplicitTLS(t *testing.T) {
	for _, mode := range []string{"starttls", "tls"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeSMTP(t, selfSigned(t), mode == "tls")
			f.wantUser, f.wantPass = "u", "p"
			d, _ := fastDispatcher(t)
			d.smtpTLS = &tls.Config{InsecureSkipVerify: true} // the fake serves a self-signed certificate
			d.Create(Destination{Kind: KindEmail, Name: "mail", Enabled: true, MinLevel: "info", SMTPHost: "127.0.0.1", SMTPPort: f.port(), SMTPSecurity: mode,
				SMTPUser: "u", SMTPPassword: "p", From: "pm2go@example.com", To: []string{"a@example.com"}})
			d.Notify(sample(StateFiring), Route{})
			waitFor(t, "mail", func() bool { return len(f.got()) == 1 })
			if !f.got()[0].secure || f.got()[0].auth != "u" {
				t.Fatalf("not sent over TLS or not authenticated: %+v", f.got()[0])
			}
		})
	}
}

func TestEmailRejectedRecipientIsPermanent(t *testing.T) {
	f := newFakeSMTP(t, nil, false)
	f.rejectTo = true
	d, _ := fastDispatcher(t)
	d.Create(Destination{Kind: KindEmail, Name: "mail", Enabled: true, MinLevel: "info", SMTPHost: "127.0.0.1", SMTPPort: f.port(), SMTPSecurity: "none",
		From: "pm2go@example.com", To: []string{"a@example.com"}})
	d.Notify(sample(StateFiring), Route{})
	waitFor(t, "idle", func() bool { return d.Pending() == 0 })
	res, _ := d.Deliveries(0, 10)
	if res[0]["attempts"] != int64(1) || !strings.Contains(res[0]["error"].(string), "550") {
		t.Fatalf("deliveries %v", res)
	}
}

// ---- routing, levels, quiet hours ----

func TestRoutingByDestinationChatAndLevel(t *testing.T) {
	f := newFakeHTTP(t)
	d, _ := fastDispatcher(t)
	mk := func(name, level string) Destination {
		x, err := d.Create(Destination{Kind: KindWebhook, Name: name, Enabled: true, MinLevel: level, URL: f.srv.URL + "/" + name})
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	mk("a", "info")
	mk("b", "critical")
	c := mk("c", "info")
	d.Create(Destination{Kind: KindWebhook, Name: "off", Enabled: false, MinLevel: "info", URL: f.srv.URL + "/off"})
	warn := sample(StateFiring)
	warn.Level = "warning"
	count := func(m Message, r Route) []string {
		before := len(f.got())
		n := d.Notify(m, r)
		waitFor(t, "delivery", func() bool { return len(f.got()) == before+n })
		var paths []string
		for _, r := range f.got()[before:] {
			paths = append(paths, r.path)
		}
		return paths
	}
	if got := count(warn, Route{}); len(got) != 2 { // a and c; b wants critical, "off" is disabled
		t.Fatalf("no route, warning: %v", got)
	}
	if got := count(sample(StateFiring), Route{}); len(got) != 3 {
		t.Fatalf("no route, critical: %v", got)
	}
	if got := count(sample(StateFiring), Route{Destinations: []string{c.ID, "gone-id"}}); len(got) != 1 || got[0] != "/c" {
		t.Fatalf("explicit destination: %v", got)
	}
}

func TestQuietHoursWindowAndTimezone(t *testing.T) {
	q := QuietHours{TZ: "Asia/Kolkata", Start: "22:00", End: "07:00"}
	if err := q.validate(); err != nil || q.MinLevel != "critical" {
		t.Fatalf("validate %v %+v", err, q)
	}
	// 22:00 IST = 16:30 UTC
	at := func(h, m int) time.Time { return time.Date(2026, 5, 10, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		t    time.Time
		want bool
	}{
		{at(16, 29), false}, {at(16, 30), true}, {at(20, 0), true}, // midnight IST is 18:30 UTC
		{at(23, 59), true}, {at(0, 0), true}, {at(1, 29), true}, // 06:59 IST
		{at(1, 30), false}, {at(12, 0), false},
	} {
		if got := q.active(c.t); got != c.want {
			t.Errorf("%s UTC active = %v, want %v", c.t.Format("15:04"), got, c.want)
		}
	}
	day := QuietHours{TZ: "America/New_York", Start: "09:00", End: "17:00"} // same-day window, DST aware
	day.validate()
	if !day.active(time.Date(2026, 7, 1, 14, 0, 0, 0, time.UTC)) || day.active(time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC)) {
		t.Error("same-day window in New York (UTC-4 in July) is wrong")
	}
	for _, bad := range []QuietHours{{TZ: "Mars/Base", Start: "22:00", End: "07:00"}, {Start: "25:00", End: "07:00"},
		{Start: "22:00", End: "22:00"}, {Start: "22:00", End: "07:00", MinLevel: "loud"}, {Start: "10pm", End: "7am"}} {
		if bad.validate() == nil {
			t.Errorf("%+v should be invalid", bad)
		}
	}
}

func TestQuietHoursSuppressBelowLevelAndRecordIt(t *testing.T) {
	f := newFakeHTTP(t)
	d, store := fastDispatcher(t)
	d.Create(Destination{Kind: KindWebhook, Name: "night", Enabled: true, MinLevel: "info", URL: f.srv.URL,
		QuietHours: &QuietHours{TZ: "UTC", Start: "22:00", End: "07:00"}})
	night := time.Date(2026, 1, 1, 23, 30, 0, 0, time.UTC)
	m := sample(StateFiring)
	m.Level, m.Time = "warning", night
	if n := d.Notify(m, Route{}); n != 0 {
		t.Fatalf("warning queued during quiet hours: %d", n)
	}
	m.Level = "critical"
	if n := d.Notify(m, Route{}); n != 1 {
		t.Fatalf("critical must pass quiet hours: %d", n)
	}
	m.Level, m.Time = "warning", night.Add(8*time.Hour) // 07:30, window over
	if n := d.Notify(m, Route{}); n != 1 {
		t.Fatalf("warning after the window: %d", n)
	}
	waitFor(t, "2 posts", func() bool { return len(f.got()) == 2 })
	waitFor(t, "suppressed row", func() bool {
		var n int
		store.db.QueryRow(`SELECT COUNT(*) FROM alert_deliveries WHERE status=?`, DeliverySuppressed).Scan(&n)
		return n == 1
	})
	if _, err := d.Update(d.List()[0].ID, Destination{Name: "night", Enabled: true, URL: f.srv.URL, QuietHours: &QuietHours{TZ: "Nowhere/Land", Start: "22:00", End: "07:00"}}, false); err == nil {
		t.Fatal("bad time zone accepted")
	}
}

// ---- migration ----

func TestTelegramSettingMigratesToDestinationsAndOldRulesKeepWorking(t *testing.T) {
	home := t.TempDir()
	db := rawDB(t, home)
	if err := migrate(db, migrations[:2]); err != nil { // the schema before this change
		t.Fatal(err)
	}
	old := `{"enabled":true,"bot_token":"123:OLD-TOKEN","chats":[{"name":"all","chat_id":"1","min_level":"info"},{"name":"","chat_id":"-100200","min_level":"critical"},{"name":"dup","chat_id":"1","min_level":"bogus"}]}`
	if _, err := db.Exec(`INSERT INTO settings(key,value) VALUES('telegram',?)`, old); err != nil {
		t.Fatal(err)
	}
	rule, _ := json.Marshal(Rule{Name: "old rule", Enabled: true, Level: "critical", Type: TypeSystemCPU, Threshold: 50, Chats: []string{"-100200"}})
	db.Exec(`INSERT INTO alert_rules(body) VALUES(?)`, string(rule))
	db.Exec(`INSERT INTO alert_history(ts,rule_id,rule_name,level,server,proc,state,message,value,notified) VALUES(5,1,'r','warning','s','','firing','m',1,1)`)
	db.Close()

	store, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tg := newFakeTelegram(t)
	d := NewDispatcher(store)
	d.apiBase, d.interval = tg.srv.URL, func(string) time.Duration { return 0 }
	list := d.List()
	if len(list) != 3 {
		t.Fatalf("destinations: %+v", list)
	}
	if list[0].ID != "telegram-1" || list[0].Name != "all" || list[0].MinLevel != "info" || !list[0].Enabled || list[0].BotToken != "123:OLD-TOKEN" {
		t.Fatalf("first: %+v", list[0])
	}
	if list[1].Name != "-100200" || list[1].MinLevel != "critical" || list[2].ID != "telegram-1-2" || list[2].MinLevel != "warning" {
		t.Fatalf("others: %+v %+v", list[1], list[2])
	}
	var legacy string
	store.db.QueryRow(`SELECT value FROM settings WHERE key='telegram'`).Scan(&legacy)
	if legacy != old {
		t.Fatalf("legacy setting was changed: %s", legacy)
	}
	var n, silenced int
	store.db.QueryRow(`SELECT notified, silenced FROM alert_history WHERE id=1`).Scan(&n, &silenced)
	if n != 1 || silenced != 0 {
		t.Fatalf("old history row: notified=%d silenced=%d", n, silenced)
	}
	// the old rule only names a chat id and still reaches exactly that chat
	eng, err := NewEngine(store, NewRegistry(store, nil), d)
	if err != nil {
		t.Fatal(err)
	}
	rules := eng.Rules()
	var r Rule
	for _, x := range rules {
		if x.Name == "old rule" {
			r = x
		}
	}
	d.Notify(sample(StateFiring), Route{Chats: r.Chats})
	m := tg.wait(t, 1)
	if m[0]["chat_id"] != "-100200" {
		t.Fatalf("delivered to %v", m[0]["chat_id"])
	}
}

func TestMigrationWithoutTelegramSettingOrWithChannelsLeavesThemAlone(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if d := NewDispatcher(store); len(d.List()) != 0 {
		t.Fatalf("fresh install has destinations: %+v", d.List())
	}
	tx, _ := store.db.Begin()
	tx.Exec(`INSERT INTO settings(key,value) VALUES('telegram','{"enabled":true,"bot_token":"x","chats":[{"chat_id":"9"}]}')`)
	tx.Exec(`INSERT INTO settings(key,value) VALUES('channels','[]')`)
	if err := migrateTelegramToChannels(tx); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	var v string
	store.db.QueryRow(`SELECT value FROM settings WHERE key='channels'`).Scan(&v)
	if v != "[]" {
		t.Fatalf("existing channels overwritten: %s", v)
	}
}

// ---- silences ----

func TestSilenceSuppressesSendingKeepsHistoryAndSendsLateOnExpiry(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(Rule{Name: "cpu", Enabled: true, Level: "warning", Type: TypeProcCPU, Threshold: 80, NotifyResolved: true, Chats: []string{"1"}})
	now := e.clock
	_, err := e.eng.sil.Create(Silence{TSEnd: now.Add(30 * time.Minute).UnixMilli(), Server: "s1", Process: "api", Comment: "deploy", CreatedBy: "ops"}, now)
	if err != nil {
		t.Fatal(err)
	}
	e.setSnapshot("s1", 5, proc("api", 90, "online"))
	e.eng.Evaluate()
	e.advance(5 * time.Second)
	e.advance(5 * time.Second)
	e.idle(t)
	if e.tg.count() != 0 {
		t.Fatalf("sent %d messages while silenced", e.tg.count())
	}
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "firing" {
		t.Fatalf("the engine must still track the alert: %+v", a)
	}
	hist, _ := e.eng.History(10)
	if len(hist) != 1 || hist[0]["silenced"] != true || hist[0]["notified"] != false || hist[0]["state"] != "firing" {
		t.Fatalf("history while silenced: %v", hist)
	}
	e.advance(10 * time.Minute) // still silenced, still one history row
	if h, _ := e.eng.History(10); len(h) != 1 || e.tg.count() != 0 {
		t.Fatalf("history rows %d, messages %d", len(h), e.tg.count())
	}
	// a different target is not covered by the silence
	e.setSnapshot("s2", 5, proc("api", 95, "online"))
	e.setSnapshot("s1", 5, proc("api", 90, "online"))
	e.eng.Evaluate()
	e.advance(time.Second)
	m := e.tg.wait(t, 1)
	if !strings.Contains(m[0]["text"].(string), "s2") {
		t.Fatalf("expected the s2 alert: %v", m[0]["text"])
	}
	// the silence ends while s1/api still fires: it is notified late, on the same history row
	e.advance(25 * time.Minute)
	m = e.tg.wait(t, 2)
	late := m[1]["text"].(string)
	if !strings.Contains(late, "s1") || !strings.Contains(late, "silence ended") {
		t.Fatalf("late notification: %v", late)
	}
	e.idle(t)
	hist, _ = e.eng.History(10)
	var s1 map[string]any
	for _, h := range hist {
		if h["server"] == "s1" {
			s1 = h
		}
	}
	if s1 == nil || s1["notified"] != true || s1["silenced"] != true {
		t.Fatalf("late notification should update the original row: %v", hist)
	}
	e.advance(time.Minute)
	e.idle(t)
	if e.tg.count() != 2 {
		t.Fatalf("messages = %d, want 2", e.tg.count())
	}
}

func TestSilenceEndingAfterAlertResolvedSendsNothing(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(Rule{Name: "cpu", Enabled: true, Level: "warning", Type: TypeProcCPU, Threshold: 80, NotifyResolved: true})
	e.eng.sil.Create(Silence{TSEnd: e.clock.Add(time.Minute).UnixMilli()}, e.clock) // matches everything
	e.setSnapshot("s1", 5, proc("api", 90, "online"))
	e.eng.Evaluate()
	e.advance(5 * time.Second)
	e.setSnapshot("s1", 5, proc("api", 10, "online"))
	e.advance(time.Second)
	e.advance(11 * time.Second)
	e.advance(2 * time.Minute)
	e.idle(t)
	if e.tg.count() != 0 || len(e.eng.Active()) != 0 {
		t.Fatalf("messages %d active %v", e.tg.count(), e.eng.Active())
	}
}

func TestSilenceMatchingAndValidation(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := Silence{TSStart: now.UnixMilli(), TSEnd: now.Add(time.Hour).UnixMilli(), Server: "web-*"}
	if s.Matches(now, "r", "web-1", "", "info") {
		t.Fatal("only exact names or * match, not globs") // keep matchers simple and predictable
	}
	s = Silence{TSStart: now.UnixMilli(), TSEnd: now.Add(time.Hour).UnixMilli(), Server: "web-1", Level: "warning"}
	for _, c := range []struct {
		server, level string
		at            time.Time
		want          bool
	}{{"web-1", "warning", now, true}, {"web-1", "critical", now, false}, {"web-2", "warning", now, false},
		{"web-1", "warning", now.Add(-time.Millisecond), false}, {"web-1", "warning", now.Add(time.Hour), false}} {
		if got := s.Matches(c.at, "r", c.server, "p", c.level); got != c.want {
			t.Errorf("%+v = %v", c, got)
		}
	}
	d, store := fastDispatcher(t)
	_ = d
	sl := NewSilences(store)
	for _, bad := range []Silence{{}, {TSEnd: now.Add(-time.Hour).UnixMilli()}, {TSEnd: now.Add(100 * 24 * time.Hour).UnixMilli()},
		{TSEnd: now.Add(time.Hour).UnixMilli(), Level: "loud"}} {
		if _, err := sl.Create(bad, now); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

// ---- API: roles, audit, secrets ----

func TestChannelAndSilenceAPI(t *testing.T) {
	srv, api, _ := newAPI(t)
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "adm", roleAdmin))}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "opr", roleOperator))}
	vw := authz{cookie: mkSession(t, api, mkUser(t, api, "vwr", roleViewer))}
	hook := newFakeHTTP(t)

	r := do(t, srv, "POST", "/api/channels", fmt.Sprintf(`{"kind":"webhook","name":"hook","enabled":true,"url":%q,"secret":"HMAC-KEY-1"}`, hook.srv.URL+"/x/TOKEN-IN-URL"), ad)
	var v destView
	json.NewDecoder(r.Body).Decode(&v)
	if r.StatusCode != 200 || !v.URLSet || !v.SecretSet || v.ID == "" || v.MinLevel != "warning" {
		t.Fatalf("create = %d %+v", r.StatusCode, v)
	}
	if r := do(t, srv, "POST", "/api/channels", `{"kind":"slack","name":"no url"}`, ad); r.StatusCode != 400 {
		t.Fatalf("slack without url = %d", r.StatusCode)
	}
	// update without secrets keeps them
	if r := do(t, srv, "PUT", "/api/channels/"+v.ID, `{"name":"hook2","enabled":true,"min_level":"info"}`, ad); r.StatusCode != 200 {
		t.Fatalf("update = %d", r.StatusCode)
	}
	if d, _ := api.notif.Get(v.ID); d.Name != "hook2" || d.Secret != "HMAC-KEY-1" || !strings.Contains(d.URL, "TOKEN-IN-URL") {
		t.Fatalf("secrets lost on update: %+v", d)
	}
	if r := do(t, srv, "PUT", "/api/channels/"+v.ID, `{"kind":"slack","name":"x"}`, ad); r.StatusCode != 400 {
		t.Fatalf("kind change = %d", r.StatusCode)
	}
	if r := do(t, srv, "PUT", "/api/channels/"+v.ID, `{"name":"hook2","enabled":true,"clear_secret":true}`, ad); r.StatusCode != 200 {
		t.Fatal("clear secret failed")
	}
	if d, _ := api.notif.Get(v.ID); d.Secret != "" {
		t.Fatal("secret not cleared")
	}
	if r := do(t, srv, "POST", "/api/channels/"+v.ID+"/test", "", ad); r.StatusCode != 200 || len(hook.got()) != 1 {
		t.Fatalf("test = %d, posts %d", r.StatusCode, len(hook.got()))
	}
	if b := bodyOf(do(t, srv, "GET", "/api/channels", "", ad)); !strings.Contains(b, `"last_delivery":{"ts":`) || !strings.Contains(b, `"status":"ok"`) {
		t.Fatalf("last delivery missing: %s", b)
	}
	if r := do(t, srv, "POST", "/api/channels/nope/test", "", ad); r.StatusCode != 404 {
		t.Fatalf("test unknown = %d", r.StatusCode)
	}

	// silences: operator creates, viewer reads, viewer cannot create
	body := `{"duration_s":3600,"matcher_server":"box1","matcher_process":"api","comment":"deploy window"}`
	if r := do(t, srv, "POST", "/api/silences", body, vw); r.StatusCode != 403 {
		t.Fatalf("viewer silence = %d", r.StatusCode)
	}
	r = do(t, srv, "POST", "/api/silences", body, op)
	var sl Silence
	json.NewDecoder(r.Body).Decode(&sl)
	if r.StatusCode != 200 || sl.ID == 0 || sl.CreatedBy != "opr" || sl.TSEnd-sl.TSStart != 3600*1000 {
		t.Fatalf("create silence = %d %+v", r.StatusCode, sl)
	}
	if b := bodyOf(do(t, srv, "GET", "/api/silences", "", vw)); !strings.Contains(b, "deploy window") {
		t.Fatalf("viewer list: %s", b)
	}
	if r := do(t, srv, "POST", "/api/silences", `{"duration_s":60,"matcher_level":"loud"}`, op); r.StatusCode != 400 {
		t.Fatalf("bad level = %d", r.StatusCode)
	}
	if r := do(t, srv, "DELETE", fmt.Sprintf("/api/silences/%d", sl.ID), "", op); r.StatusCode != 204 {
		t.Fatalf("delete silence = %d", r.StatusCode)
	}
	if r := do(t, srv, "DELETE", fmt.Sprintf("/api/silences/%d", sl.ID), "", op); r.StatusCode != 404 {
		t.Fatalf("delete twice = %d", r.StatusCode)
	}
	if r := do(t, srv, "DELETE", "/api/channels/"+v.ID, "", ad); r.StatusCode != 204 {
		t.Fatalf("delete channel = %d", r.StatusCode)
	}
	// audit rows exist for every change
	var rows []AuditEntry
	json.NewDecoder(do(t, srv, "GET", "/api/audit?limit=200", "", ad).Body).Decode(&rows)
	seen := map[string]bool{}
	for _, a := range rows {
		seen[a.Action] = true
	}
	for _, want := range []string{"channel.create", "channel.update", "channel.test", "channel.delete", "silence.create", "silence.delete"} {
		if !seen[want] {
			t.Errorf("no audit row %q", want)
		}
	}
}

func TestSecretsNeverAppearInResponsesAuditOrLogs(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(io_Discard{})
	secrets := []string{"BOT-TOKEN-SECRET-123", "SLACK-PATH-SECRET-456", "HOOK-PATH-SECRET-789", "HMAC-SECRET-ABC", "SMTP-PASSWORD-DEF"}

	srv, api, _ := newAPI(t)
	api.notif.interval = func(string) time.Duration { return 0 }
	api.notif.backoff = func(int) time.Duration { return time.Millisecond }
	api.notif.maxAttempts = 2
	bad := newFakeHTTP(t, 500, 500, 500, 500, 500, 500, 500, 500) // every delivery fails
	smtpf := newFakeSMTP(t, nil, false)
	smtpf.wantUser, smtpf.wantPass = "mailer", "other-password" // auth fails, error mentions the server only
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "adm", roleAdmin))}
	vw := authz{cookie: mkSession(t, api, mkUser(t, api, "vwr", roleViewer))}

	// a Telegram base that refuses connections: the Go error text contains the request URL, which holds the token
	api.notif.apiBase = "http://127.0.0.1:1"
	for _, body := range []string{
		`{"kind":"telegram","name":"tg","enabled":true,"min_level":"info","chat_id":"1","bot_token":"BOT-TOKEN-SECRET-123"}`,
		fmt.Sprintf(`{"kind":"slack","name":"sl","enabled":true,"min_level":"info","url":%q}`, bad.srv.URL+"/SLACK-PATH-SECRET-456"),
		fmt.Sprintf(`{"kind":"webhook","name":"wh","enabled":true,"min_level":"info","url":%q,"secret":"HMAC-SECRET-ABC"}`, bad.srv.URL+"/HOOK-PATH-SECRET-789"),
		fmt.Sprintf(`{"kind":"email","name":"em","enabled":true,"min_level":"info","smtp_host":"127.0.0.1","smtp_port":%d,"smtp_security":"none","smtp_user":"mailer","smtp_password":"SMTP-PASSWORD-DEF","from":"a@example.com","to":["b@example.com"]}`, smtpf.port()),
	} {
		if r := do(t, srv, "POST", "/api/channels", body, ad); r.StatusCode != 200 {
			t.Fatalf("create: %d %s", r.StatusCode, bodyOf(r))
		}
	}
	var collected []string
	for _, x := range api.notif.List() {
		if r := do(t, srv, "POST", "/api/channels/"+x.ID+"/test", "", ad); r.StatusCode != 502 {
			t.Fatalf("test of %s = %d, want the failure to be reported", x.Name, r.StatusCode)
		} else {
			collected = append(collected, bodyOf(r))
		}
	}
	res, _ := api.store.db.Exec(`INSERT INTO alert_history(ts,rule_id,rule_name,level,server,proc,state,message,value,notified) VALUES(1,1,'r','critical','s','','firing','m',1,0)`)
	hist, _ := res.LastInsertId()
	api.notif.Notify(sample(StateFiring), Route{HistoryID: hist})
	waitFor(t, "deliveries to fail", func() bool { return api.notif.Pending() == 0 })
	for _, p := range []string{"/api/channels", "/api/alerts/history", "/api/alerts/deliveries", "/api/silences", "/api/alerts/rules", "/api/audit?limit=200", "/api/settings/info"} {
		for _, z := range []authz{ad, vw} {
			collected = append(collected, bodyOf(do(t, srv, "GET", p, "", z)))
		}
	}
	collected = append(collected, logs.String())
	all := strings.Join(collected, "\n")
	for _, s := range secrets {
		if strings.Contains(all, s) {
			t.Errorf("secret %q leaked", s)
		}
	}
	if !strings.Contains(logs.String(), "attempt 1 failed") {
		t.Errorf("expected delivery failures in the log to prove the log was checked:\n%s", logs.String())
	}
	d := api.notif.List()
	if got := d[0].BotToken + d[1].URL + d[2].Secret + d[3].SMTPPassword; got == "" {
		t.Fatal("secrets must still be stored")
	}
	if !strings.Contains(bodyOf(do(t, srv, "GET", "/api/channels", "", ad)), `"bot_token_set":true`) {
		t.Error("channels view should say the token is set")
	}
}

type io_Discard struct{}

func (io_Discard) Write(p []byte) (int, error) { return len(p), nil }

func TestHistoryAPIShowsSilencedAndDeliveryFields(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(Rule{Name: "cpu", Enabled: true, Level: "warning", Type: TypeProcCPU, Threshold: 80})
	e.setSnapshot("s1", 5, proc("api", 90, "online"))
	e.eng.Evaluate()
	e.advance(5 * time.Second)
	e.tg.wait(t, 1)
	e.idle(t)
	h, _ := e.eng.History(5)
	if len(h) != 1 || h[0]["notified"] != true || h[0]["notified_count"] != int64(1) || h[0]["notify_error"] != "" || h[0]["silenced"] != false {
		t.Fatalf("history %v", h)
	}
	del, _ := e.notif.Deliveries(h[0]["id"].(int64), 10)
	if len(del) != 1 || del[0]["status"] != DeliveryOK || del[0]["kind"] != KindTelegram {
		t.Fatalf("deliveries %v", del)
	}
}
