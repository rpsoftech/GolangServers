package hub

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // quiet hours need zone names on minimal images
)

// Message states.
const (
	StateFiring   = "firing"
	StateResolved = "resolved"
	StateTest     = "test"
	StateAcked    = "acknowledged" // an operator acknowledged a firing alert (alert_ack.go)
	StateFlapping = "flapping"     // the alert fires and resolves too often (flap.go)
)

// Message is one notification, independent of how a channel formats it.
type Message struct {
	State   string    `json:"state"` // firing, resolved or test
	Level   string    `json:"level"`
	Rule    string    `json:"rule"`
	Server  string    `json:"server"`
	Process string    `json:"process"`
	Detail  string    `json:"detail"`
	Time    time.Time `json:"time"`
	Hub     string    `json:"hub,omitempty"` // hub_name setting, prefixed to every notification
	// Runbook (http or https only) and Description come from the rule and are appended to the message.
	Runbook     string `json:"runbook_url,omitempty"`
	Description string `json:"description,omitempty"`
	// AlertKey identifies the alert of a firing message; the Telegram buttons act on it (telegram_bot.go).
	AlertKey string `json:"-"`
}

// Channel delivers a Message to one destination. Each implementation formats
// the message itself. A returned error may be a *sendError to control retries.
type Channel interface {
	ID() string
	Kind() string
	Send(ctx context.Context, m Message) error
}

// sendError marks a failure as retryable (network, 5xx, 429) and optionally
// carries the delay the remote asked for.
type sendError struct {
	msg       string
	retryable bool
	after     time.Duration
}

func (e *sendError) Error() string { return e.msg }

func retryable(err error) (bool, time.Duration) {
	var se *sendError
	if errors.As(err, &se) {
		return se.retryable, se.after
	}
	return false, 0
}

// Channel kinds.
const (
	KindTelegram = "telegram"
	KindSlack    = "slack"
	KindWebhook  = "webhook"
	KindEmail    = "email"
)

// SignatureHeader carries the HMAC-SHA256 of the webhook body: "sha256=<hex>".
const SignatureHeader = "X-Pm2go-Signature"

// QuietHours mutes messages below MinLevel while the local time (in TZ) is in
// [Start, End). Start may be later than End: the window then wraps midnight.
type QuietHours struct {
	TZ       string `json:"tz"`
	Start    string `json:"start"`     // "22:00"
	End      string `json:"end"`       // "07:00"
	MinLevel string `json:"min_level"` // lowest level still delivered during the window, default critical
}

func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, fmt.Errorf("time %q must look like 22:00", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func (q *QuietHours) validate() error {
	if q.TZ == "" {
		q.TZ = "UTC"
	}
	if _, err := time.LoadLocation(q.TZ); err != nil {
		return fmt.Errorf("quiet hours: unknown time zone %q", q.TZ)
	}
	a, err := parseClock(q.Start)
	if err != nil {
		return fmt.Errorf("quiet hours start: %w", err)
	}
	b, err := parseClock(q.End)
	if err != nil {
		return fmt.Errorf("quiet hours end: %w", err)
	}
	if a == b {
		return errors.New("quiet hours: start and end must differ")
	}
	if q.MinLevel == "" {
		q.MinLevel = "critical"
	}
	if !validLevel(q.MinLevel) {
		return fmt.Errorf("quiet hours: bad min_level %q", q.MinLevel)
	}
	return nil
}

// active reports whether t falls inside the window.
func (q *QuietHours) active(t time.Time) bool {
	loc, err := time.LoadLocation(q.TZ)
	if err != nil {
		return false
	}
	a, err1 := parseClock(q.Start)
	b, err2 := parseClock(q.End)
	if err1 != nil || err2 != nil {
		return false
	}
	l := t.In(loc)
	m := l.Hour()*60 + l.Minute()
	if a < b {
		return m >= a && m < b
	}
	return m >= a || m < b
}

// Destination is the stored configuration of one channel. It holds secrets;
// it must never be written to an API response (use destView) or a log.
type Destination struct {
	ID         string      `json:"id"`
	Kind       string      `json:"kind"`
	Name       string      `json:"name"`
	Enabled    bool        `json:"enabled"`
	MinLevel   string      `json:"min_level"`
	QuietHours *QuietHours `json:"quiet_hours,omitempty"`

	// telegram
	BotToken string `json:"bot_token,omitempty"` // secret
	ChatID   string `json:"chat_id,omitempty"`
	// slack and webhook
	URL    string `json:"url,omitempty"`    // secret (a Slack webhook URL is a credential)
	Secret string `json:"secret,omitempty"` // secret, webhook HMAC key
	// email
	SMTPHost     string   `json:"smtp_host,omitempty"`
	SMTPPort     int      `json:"smtp_port,omitempty"`
	SMTPSecurity string   `json:"smtp_security,omitempty"` // starttls (default), tls or none
	SMTPUser     string   `json:"smtp_user,omitempty"`
	SMTPPassword string   `json:"smtp_password,omitempty"` // secret
	From         string   `json:"from,omitempty"`
	To           []string `json:"to,omitempty"`
}

func (d Destination) secrets() []string {
	var out []string
	for _, s := range []string{d.BotToken, d.URL, d.Secret, d.SMTPPassword} {
		if s != "" {
			out = append(out, s)
		}
	}
	if u, err := url.Parse(d.URL); err == nil && u.Path != "" && len(u.Path) > 4 {
		out = append(out, u.Path) // the secret part of a webhook URL
	}
	return out
}

// redactAll removes every secret from s.
func redactAll(s string, secrets ...string) string {
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "***")
		}
	}
	return s
}

// cleanErr turns a transport error into text without the request URL (a
// *url.Error prints it, and the URL is a credential for Slack and Telegram).
func cleanErr(err error, secrets ...string) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return redactAll(err.Error(), secrets...)
}

// Validate normalises and checks the destination. Secrets may be empty here
// (an update keeps the stored one); requireSecrets is checked by the caller.
func (d *Destination) Validate() error {
	d.Name = strings.TrimSpace(d.Name)
	if d.Name == "" {
		return errors.New("name is required")
	}
	if d.MinLevel == "" {
		d.MinLevel = "warning"
	}
	if !validLevel(d.MinLevel) {
		return fmt.Errorf("bad min_level %q", d.MinLevel)
	}
	if d.QuietHours != nil {
		if err := d.QuietHours.validate(); err != nil {
			return err
		}
	}
	switch d.Kind {
	case KindTelegram:
		if strings.TrimSpace(d.ChatID) == "" {
			return errors.New("chat_id is required")
		}
	case KindSlack, KindWebhook:
		if d.URL != "" {
			u, err := url.Parse(d.URL)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return errors.New("url must be an http or https URL")
			}
		}
	case KindEmail:
		if strings.TrimSpace(d.SMTPHost) == "" {
			return errors.New("smtp_host is required")
		}
		switch d.SMTPSecurity {
		case "":
			d.SMTPSecurity = "starttls"
		case "starttls", "tls", "none":
		default:
			return errors.New("smtp_security must be starttls, tls or none")
		}
		if d.SMTPPort == 0 {
			d.SMTPPort = map[string]int{"starttls": 587, "tls": 465, "none": 25}[d.SMTPSecurity]
		}
		if d.SMTPPort < 1 || d.SMTPPort > 65535 {
			return errors.New("smtp_port out of range")
		}
		if _, err := mail.ParseAddress(d.From); err != nil {
			return errors.New("from must be an email address")
		}
		if len(d.To) == 0 {
			return errors.New("to needs at least one address")
		}
		for _, a := range d.To {
			if _, err := mail.ParseAddress(a); err != nil {
				return fmt.Errorf("bad address %q", a)
			}
		}
	default:
		return fmt.Errorf("unknown kind %q", d.Kind)
	}
	return nil
}

// requireSecrets reports the first missing mandatory secret.
func (d Destination) requireSecrets() error {
	switch d.Kind {
	case KindTelegram:
		if d.BotToken == "" {
			return errors.New("bot_token is required")
		}
	case KindSlack, KindWebhook:
		if d.URL == "" {
			return errors.New("url is required")
		}
	}
	return nil
}

// destView is the API shape of a destination: secrets are replaced by *_set flags.
type destView struct {
	ID           string      `json:"id"`
	Kind         string      `json:"kind"`
	Name         string      `json:"name"`
	Enabled      bool        `json:"enabled"`
	MinLevel     string      `json:"min_level"`
	QuietHours   *QuietHours `json:"quiet_hours,omitempty"`
	ChatID       string      `json:"chat_id,omitempty"`
	TokenSet     bool        `json:"bot_token_set,omitempty"`
	URLSet       bool        `json:"url_set,omitempty"`
	URLHost      string      `json:"url_host,omitempty"`
	SecretSet    bool        `json:"secret_set,omitempty"`
	SMTPHost     string      `json:"smtp_host,omitempty"`
	SMTPPort     int         `json:"smtp_port,omitempty"`
	SMTPSecurity string      `json:"smtp_security,omitempty"`
	SMTPUser     string      `json:"smtp_user,omitempty"`
	PasswordSet  bool        `json:"smtp_password_set,omitempty"`
	From         string      `json:"from,omitempty"`
	To           []string    `json:"to,omitempty"`
	Last         *lastResult `json:"last_delivery,omitempty"`
}

func (d Destination) view() destView {
	v := destView{ID: d.ID, Kind: d.Kind, Name: d.Name, Enabled: d.Enabled, MinLevel: d.MinLevel, QuietHours: d.QuietHours,
		ChatID: d.ChatID, TokenSet: d.BotToken != "", URLSet: d.URL != "", SecretSet: d.Secret != "",
		SMTPHost: d.SMTPHost, SMTPPort: d.SMTPPort, SMTPSecurity: d.SMTPSecurity, SMTPUser: d.SMTPUser,
		PasswordSet: d.SMTPPassword != "", From: d.From, To: d.To}
	if u, err := url.Parse(d.URL); err == nil {
		v.URLHost = u.Host
	}
	return v
}

// build creates the Channel for a destination. opts carries test hooks.
func (d Destination) build(o chanOpts) Channel {
	switch d.Kind {
	case KindTelegram:
		return &telegramChannel{d: d, client: o.client, base: o.telegramBase, buttons: o.buttons}
	case KindSlack:
		return &slackChannel{d: d, client: o.client}
	case KindWebhook:
		return &webhookChannel{d: d, client: o.client}
	case KindEmail:
		return &emailChannel{d: d, tlsCfg: o.smtpTLS}
	}
	return nil
}

type chanOpts struct {
	client       *http.Client
	telegramBase string
	smtpTLS      *tls.Config // nil = default verification
	buttons      keyboardIssuer
}

func levelLabel(l string) string {
	switch l {
	case "critical":
		return "CRITICAL"
	case "warning":
		return "WARNING"
	}
	return "INFO"
}

func targetOf(m Message) string {
	if m.Process != "" {
		return m.Server + " / " + m.Process
	}
	return m.Server
}

// headline is the first line of a message in plain text.
func headline(m Message) string {
	switch m.State {
	case StateResolved:
		return hubPrefix(m) + "RESOLVED " + m.Rule
	case StateTest:
		return hubPrefix(m) + "TEST " + m.Rule
	case StateAcked:
		return hubPrefix(m) + "ACKNOWLEDGED " + m.Rule
	case StateFlapping:
		return hubPrefix(m) + "FLAPPING " + m.Rule
	}
	return hubPrefix(m) + levelLabel(m.Level) + " " + m.Rule
}

// ---- HTTP helpers ----

func postJSON(ctx context.Context, c *http.Client, u string, body []byte, hdr map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return &sendError{msg: cleanErr(err), retryable: true}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return httpFailure(resp, b)
}

func httpFailure(resp *http.Response, body []byte) error {
	se := &sendError{msg: fmt.Sprintf("http %d", resp.StatusCode),
		retryable: resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 && s <= 300 {
		se.after = time.Duration(s) * time.Second
	}
	if t := strings.TrimSpace(string(body)); t != "" && len(t) < 200 {
		se.msg += ": " + strings.Map(func(r rune) rune {
			if r < 32 {
				return ' '
			}
			return r
		}, t)
	}
	return se
}

// ---- Slack incoming webhook ----

type slackChannel struct {
	d      Destination
	client *http.Client
}

func (c *slackChannel) ID() string   { return c.d.ID }
func (c *slackChannel) Kind() string { return KindSlack }

var slackEsc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

var slackIcon = map[string]string{"info": ":large_blue_circle:", "warning": ":large_orange_circle:", "critical": ":red_circle:"}

func slackPayload(m Message) []byte {
	head := fmt.Sprintf("%s *%s* %s", slackIcon[m.Level], levelLabel(m.Level), slackEsc.Replace(m.Rule))
	switch m.State {
	case StateResolved:
		head = ":white_check_mark: *RESOLVED* " + slackEsc.Replace(m.Rule)
	case StateTest:
		head = ":test_tube: *TEST* " + slackEsc.Replace(m.Rule)
	case StateAcked:
		head = ":raised_hand: *ACKNOWLEDGED* " + slackEsc.Replace(m.Rule)
	case StateFlapping:
		head = ":repeat: *FLAPPING* " + slackEsc.Replace(m.Rule)
	}
	head = slackEsc.Replace(hubPrefix(m)) + head
	text := fmt.Sprintf("%s\n*%s*\n%s", head, slackEsc.Replace(targetOf(m)), slackEsc.Replace(m.Detail)) + slackExtras(m)
	b, _ := json.Marshal(map[string]any{
		"text":   strings.ReplaceAll(headline(m)+" - "+targetOf(m), "\n", " "), // notification fallback
		"blocks": []any{map[string]any{"type": "section", "text": map[string]string{"type": "mrkdwn", "text": text}}},
	})
	return b
}

func (c *slackChannel) Send(ctx context.Context, m Message) error {
	return postJSON(ctx, c.client, c.d.URL, slackPayload(m), nil)
}

// ---- generic webhook ----

type webhookChannel struct {
	d      Destination
	client *http.Client
}

func (c *webhookChannel) ID() string   { return c.d.ID }
func (c *webhookChannel) Kind() string { return KindWebhook }

// Sign returns the signature header value for body.
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func webhookPayload(m Message) []byte {
	b, _ := json.Marshal(map[string]any{"state": m.State, "level": m.Level, "rule": m.Rule, "server": m.Server,
		"process": m.Process, "detail": m.Detail, "time": m.Time.UTC().Format(time.RFC3339), "time_ms": m.Time.UnixMilli(), "hub": m.Hub})
	if m.Runbook != "" || m.Description != "" { // only when set, so existing consumers see the same payload as before
		var x map[string]any
		_ = json.Unmarshal(b, &x)
		if u := safeRunbook(m.Runbook); u != "" {
			x["runbook_url"] = u
		}
		if m.Description != "" {
			x["description"] = m.Description
		}
		b, _ = json.Marshal(x)
	}
	return b
}

func (c *webhookChannel) Send(ctx context.Context, m Message) error {
	body := webhookPayload(m)
	hdr := map[string]string{"User-Agent": "pm2go-hub"}
	if c.d.Secret != "" {
		hdr[SignatureHeader] = Sign(c.d.Secret, body)
	}
	return postJSON(ctx, c.client, c.d.URL, body, hdr)
}

// ---- SMTP email ----

type emailChannel struct {
	d      Destination
	tlsCfg *tls.Config
}

func (c *emailChannel) ID() string   { return c.d.ID }
func (c *emailChannel) Kind() string { return KindEmail }

func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, s)
}

func emailSubject(m Message) string {
	tag := levelLabel(m.Level)
	switch m.State {
	case StateResolved:
		tag = "RESOLVED"
	case StateTest:
		tag = "TEST"
	case StateAcked:
		tag = "ACKNOWLEDGED"
	case StateFlapping:
		tag = "FLAPPING"
	}
	return oneLine(fmt.Sprintf("%s[%s] %s - %s", hubPrefix(m), tag, m.Rule, targetOf(m)))
}

func emailBody(d Destination, m Message, boundary string) []byte {
	var b bytes.Buffer
	from, _ := mail.ParseAddress(d.From)
	fmt.Fprintf(&b, "From: %s\r\n", from.String())
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(d.To, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", emailSubject(m)))
	fmt.Fprintf(&b, "Date: %s\r\n", m.Time.Format(time.RFC1123Z))
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=%s\r\n\r\n", boundary)
	mw := multipart.NewWriter(&b)
	_ = mw.SetBoundary(boundary)
	plain := fmt.Sprintf("%s\r\n%s\r\n%s\r\n\r\nLevel: %s\r\nState: %s\r\nTime: %s\r\n",
		oneLine(headline(m)), oneLine(targetOf(m)), m.Detail, m.Level, m.State, m.Time.UTC().Format(time.RFC3339))
	plain = strings.Replace(plain, "\r\n\r\nLevel:", plainExtras(m)+"\r\n\r\nLevel:", 1)
	htmlBody := fmt.Sprintf("<h3>%s</h3><p><b>%s</b></p><p>%s</p><p><small>level %s, state %s, %s</small></p>",
		html.EscapeString(headline(m)), html.EscapeString(targetOf(m)), html.EscapeString(m.Detail),
		html.EscapeString(m.Level), html.EscapeString(m.State), m.Time.UTC().Format(time.RFC3339))
	htmlBody = strings.Replace(htmlBody, "<p><small>", htmlExtras(m)+"<p><small>", 1)
	for _, part := range []struct{ typ, text string }{{"text/plain", plain}, {"text/html", htmlBody}} {
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", part.typ+"; charset=utf-8")
		h.Set("Content-Transfer-Encoding", "quoted-printable")
		w, _ := mw.CreatePart(h)
		qp := quotedprintable.NewWriter(w)
		_, _ = qp.Write([]byte(part.text))
		_ = qp.Close()
	}
	_ = mw.Close()
	return b.Bytes()
}

func (c *emailChannel) Send(ctx context.Context, m Message) error {
	d := c.d
	addr := net.JoinHostPort(d.SMTPHost, strconv.Itoa(d.SMTPPort))
	cfg := c.tlsCfg
	if cfg == nil {
		cfg = &tls.Config{ServerName: d.SMTPHost, MinVersion: tls.VersionTLS12}
	}
	dl := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dl.DialContext(ctx, "tcp", addr)
	if err != nil {
		return &sendError{msg: cleanErr(err, d.SMTPPassword), retryable: true}
	}
	if end, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(end)
	}
	if d.SMTPSecurity == "tls" {
		conn = tls.Client(conn, cfg)
	}
	cl, err := smtp.NewClient(conn, d.SMTPHost)
	if err != nil {
		conn.Close()
		return smtpFailure(err, d)
	}
	defer cl.Close()
	if d.SMTPSecurity == "starttls" {
		if err := cl.StartTLS(cfg); err != nil {
			return smtpFailure(err, d)
		}
	}
	if d.SMTPUser != "" {
		if err := cl.Auth(smtp.PlainAuth("", d.SMTPUser, d.SMTPPassword, d.SMTPHost)); err != nil {
			return smtpFailure(err, d)
		}
	}
	from, _ := mail.ParseAddress(d.From)
	if err := cl.Mail(from.Address); err != nil {
		return smtpFailure(err, d)
	}
	for _, t := range d.To {
		a, _ := mail.ParseAddress(t)
		if err := cl.Rcpt(a.Address); err != nil {
			return smtpFailure(err, d)
		}
	}
	w, err := cl.Data()
	if err != nil {
		return smtpFailure(err, d)
	}
	if _, err := w.Write(emailBody(d, m, "pm2go-"+strconv.FormatInt(m.Time.UnixNano(), 36))); err != nil {
		return smtpFailure(err, d)
	}
	if err := w.Close(); err != nil {
		return smtpFailure(err, d)
	}
	return cl.Quit()
}

func smtpFailure(err error, d Destination) error {
	msg := redactAll(err.Error(), d.SMTPPassword)
	var te *textproto.Error
	if errors.As(err, &te) {
		return &sendError{msg: "smtp " + msg, retryable: te.Code >= 400 && te.Code < 500}
	}
	return &sendError{msg: "smtp: " + msg, retryable: true}
}
