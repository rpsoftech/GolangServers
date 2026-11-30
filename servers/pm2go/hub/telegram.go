package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"time"
)

// Levels, lowest to highest.
var levelRank = map[string]int{"info": 1, "warning": 2, "critical": 3}

func validLevel(l string) bool { _, ok := levelRank[l]; return ok }

// ---- Telegram ----

type telegramChannel struct {
	d      Destination
	client *http.Client
	base   string
	// buttons adds the inline keyboard to firing alerts; nil = none.
	buttons keyboardIssuer
}

// keyboardIssuer returns the reply_markup for an alert message, or nil.
type keyboardIssuer interface {
	Keyboard(d Destination, m Message) any
}

func (c *telegramChannel) ID() string   { return c.d.ID }
func (c *telegramChannel) Kind() string { return KindTelegram }

func (c *telegramChannel) Send(ctx context.Context, m Message) error {
	body := map[string]any{
		"chat_id": c.d.ChatID, "text": telegramText(m), "parse_mode": "HTML", "disable_web_page_preview": true}
	if c.buttons != nil {
		if kb := c.buttons.Keyboard(c.d, m); kb != nil {
			body["reply_markup"] = kb
		}
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/bot"+c.d.BotToken+"/sendMessage", bytes.NewReader(raw))
	if err != nil {
		return errors.New(cleanErr(err, c.d.BotToken))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return &sendError{msg: cleanErr(err, c.d.BotToken), retryable: true}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var e struct {
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal(b, &e)
	return &sendError{msg: redactAll(fmt.Sprintf("telegram %d: %s", resp.StatusCode, e.Description), c.d.BotToken),
		retryable: resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests,
		after:     time.Duration(e.Parameters.RetryAfter) * time.Second}
}

func telegramText(m Message) string {
	pre := ""
	if m.Hub != "" {
		pre = "<b>" + html.EscapeString("["+m.Hub+"]") + "</b> "
	}
	switch m.State {
	case StateTest:
		return pre + FormatAlert(StateFiring, m.Level, m.Rule, m.Server, m.Process, m.Detail)
	}
	return pre + FormatAlert(m.State, m.Level, m.Rule, m.Server, m.Process, m.Detail) + telegramExtras(m)
}

var levelIcon = map[string]string{"info": "🔵", "warning": "🟠", "critical": "🔴"}

// FormatAlert builds the Telegram HTML text for a firing or resolved alert.
func FormatAlert(state, level, rule, server, proc, detail string) string {
	icon := levelIcon[level]
	head := fmt.Sprintf("%s <b>%s</b> %s", icon, html.EscapeString(levelLabel(level)), html.EscapeString(rule))
	if state == StateResolved {
		head = fmt.Sprintf("✅ <b>RESOLVED</b> %s", html.EscapeString(rule))
	}
	switch state {
	case StateAcked:
		head = fmt.Sprintf("🙋 <b>ACKNOWLEDGED</b> %s", html.EscapeString(rule))
	case StateFlapping:
		head = fmt.Sprintf("🔁 <b>FLAPPING</b> %s", html.EscapeString(rule))
	}
	target := html.EscapeString(server)
	if proc != "" {
		target += " / " + html.EscapeString(proc)
	}
	return fmt.Sprintf("%s\n<b>%s</b>\n%s", head, target, html.EscapeString(detail))
}
