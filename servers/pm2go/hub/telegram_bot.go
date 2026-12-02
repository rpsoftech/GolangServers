package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Telegram inline buttons on alert messages (issue #169): acknowledge, silence
// for one hour, restart the process. The hub polls the Bot API (getUpdates), so
// it needs no public route and no webhook secret. See pm2go-telegram-bot.md.

const (
	settingTelegramBot = "telegram_bot"

	defaultButtonTTL = 6 * time.Hour
	minButtonTTL     = time.Minute
	maxButtonTTL     = 7 * 24 * time.Hour
	maxGroups        = 4096 // bound on remembered keyboards; the oldest go first
	silenceFor       = time.Hour
	longPollSeconds  = 25
)

// Button actions, the last part of the callback data.
const (
	actAck     = "a"
	actSilence = "s"
	actRestart = "r"
)

// TelegramUser maps one Telegram user id to a hub account. The role is read
// from the account at every press, so demoting or disabling the account takes
// effect at once.
type TelegramUser struct {
	TelegramID int64  `json:"telegram_id"`
	Username   string `json:"username"`
}

// BotSettings is the stored configuration (settings table, key telegram_bot).
// It holds no secret: the bot token is the one of the chosen Telegram channel,
// which the secret box already encrypts.
type BotSettings struct {
	Enabled       bool           `json:"enabled"`
	DestinationID string         `json:"destination_id"` // the Telegram channel whose token and chat the buttons use
	TTLSeconds    int            `json:"ttl_seconds"`    // 0 = 6 hours
	Users         []TelegramUser `json:"users"`
}

func (s BotSettings) ttl() time.Duration {
	if s.TTLSeconds <= 0 {
		return defaultButtonTTL
	}
	return time.Duration(s.TTLSeconds) * time.Second
}

func (s BotSettings) userFor(id int64) (string, bool) {
	for _, u := range s.Users {
		if u.TelegramID == id {
			return u.Username, true
		}
	}
	return "", false
}

// group is one alert message with its keyboard.
type group struct {
	key, rule, server, proc, level string
	chat                           string
	expires                        time.Time
	created                        time.Time
	used                           map[string]bool
	busy                           map[string]bool // actions running right now
}

// TelegramBot issues the keyboards and handles the button presses.
type TelegramBot struct {
	store   *Store
	engine  *Engine
	notif   *Dispatcher
	command func(server string, c common.Command) error
	now     func() time.Time
	client  *http.Client
	// pollS is the getUpdates long-poll time in seconds (tests use 0). idle is the wait while the bot is off.
	pollS int
	idle  time.Duration

	mu     sync.Mutex // guards groups, used and busy; never held across network or agent calls
	groups map[string]*group
	offset int64
}

// NewTelegramBot builds the bot. command runs a process command on an agent
// (Registry.Command in production).
func NewTelegramBot(store *Store, engine *Engine, notif *Dispatcher, command func(string, common.Command) error) *TelegramBot {
	return &TelegramBot{store: store, engine: engine, notif: notif, command: command, now: time.Now,
		client: &http.Client{}, pollS: longPollSeconds, idle: 5 * time.Second, groups: map[string]*group{}}
}

// LoadBotSettings reads the stored settings.
func LoadBotSettings(s *Store) BotSettings {
	var b BotSettings
	_, _ = s.GetSetting(settingTelegramBot, &b)
	return b
}

// Validate checks settings against the hub's channels and accounts.
func (b *TelegramBot) Validate(s *BotSettings) error {
	if s.TTLSeconds != 0 && (s.TTLSeconds < int(minButtonTTL/time.Second) || s.TTLSeconds > int(maxButtonTTL/time.Second)) {
		return fmt.Errorf("ttl_seconds must be 0 (default) or between %d and %d", int(minButtonTTL/time.Second), int(maxButtonTTL/time.Second))
	}
	if s.Enabled || s.DestinationID != "" {
		d, ok := b.notif.Get(s.DestinationID)
		if !ok || d.Kind != KindTelegram {
			return errors.New("destination_id must be the id of a Telegram channel")
		}
	}
	seen := map[int64]bool{}
	for i := range s.Users {
		u := &s.Users[i]
		u.Username = strings.TrimSpace(u.Username)
		if u.TelegramID == 0 {
			return errors.New("telegram_id is required")
		}
		if seen[u.TelegramID] {
			return fmt.Errorf("telegram id %d is mapped twice", u.TelegramID)
		}
		seen[u.TelegramID] = true
		if _, _, err := b.store.userWithHash(u.Username); err != nil {
			return fmt.Errorf("no hub account %q", u.Username)
		}
	}
	return nil
}

// Save validates and stores the settings.
func (b *TelegramBot) Save(s BotSettings) (BotSettings, error) {
	if s.Users == nil {
		s.Users = []TelegramUser{}
	}
	if err := b.Validate(&s); err != nil {
		return s, err
	}
	return s, b.store.PutSetting(settingTelegramBot, s)
}

// ---- keyboards ----

// Keyboard returns the inline keyboard for an alert message sent to d, or nil
// when the bot is off, d is not the bot's channel or the message is not a
// firing alert. It remembers the alert so a later press can act on it.
func (b *TelegramBot) Keyboard(d Destination, m Message) any {
	if m.AlertKey == "" || m.State != StateFiring {
		return nil
	}
	s := LoadBotSettings(b.store)
	if !s.Enabled || s.DestinationID != d.ID {
		return nil
	}
	now := b.now()
	g := &group{key: m.AlertKey, rule: m.Rule, server: m.Server, proc: m.Process, level: m.Level, chat: d.ChatID,
		created: now, expires: now.Add(s.ttl()), used: map[string]bool{}, busy: map[string]bool{}}
	id := randHex(8)
	b.mu.Lock()
	b.purge(now)
	b.groups[id] = g
	b.mu.Unlock()
	return map[string]any{"inline_keyboard": [][]map[string]string{b.row(id, g)}}
}

// row lists the buttons not used yet.
func (b *TelegramBot) row(id string, g *group) []map[string]string {
	row := []map[string]string{}
	add := func(act, label string) {
		if !g.used[act] {
			row = append(row, map[string]string{"text": label, "callback_data": id + ":" + act})
		}
	}
	add(actAck, "Acknowledge")
	add(actSilence, "Silence 1 h")
	if g.proc != "" {
		add(actRestart, "Restart")
	}
	return row
}

// purge drops expired groups and, over the bound, the oldest ones. Caller holds mu.
func (b *TelegramBot) purge(now time.Time) {
	for id, g := range b.groups {
		if !now.Before(g.expires) {
			delete(b.groups, id)
		}
	}
	for len(b.groups) >= maxGroups {
		oldest, at := "", time.Time{}
		for id, g := range b.groups {
			if oldest == "" || g.created.Before(at) {
				oldest, at = id, g.created
			}
		}
		delete(b.groups, oldest)
	}
}

// ---- Bot API ----

// tgMessage is the part of a Telegram message the bot reads.
type tgMessage struct {
	MessageID int64 `json:"message_id"`
	Chat      struct {
		ID int64 `json:"id"`
	} `json:"chat"`
}

// tgUpdate is the part of a Telegram update the bot reads.
type tgUpdate struct {
	UpdateID      int64 `json:"update_id"`
	CallbackQuery *struct {
		ID   string `json:"id"`
		From struct {
			ID int64 `json:"id"`
		} `json:"from"`
		Data    string     `json:"data"`
		Message *tgMessage `json:"message"`
	} `json:"callback_query"`
}

// call posts one Bot API method and decodes the "result" into out (may be nil).
func (b *TelegramBot) call(ctx context.Context, d Destination, method string, body any, out any) error {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.notif.apiBase+"/bot"+d.BotToken+"/"+method, bytes.NewReader(raw))
	if err != nil {
		return errors.New(cleanErr(err, d.BotToken))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return errors.New(cleanErr(err, d.BotToken))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var env struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	_ = json.Unmarshal(data, &env)
	if resp.StatusCode != http.StatusOK || !env.OK {
		return errors.New(redactAll(fmt.Sprintf("telegram %s: %d %s", method, resp.StatusCode, env.Description), d.BotToken))
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

// Poll fetches and handles one batch of updates. It returns the number handled.
func (b *TelegramBot) Poll(ctx context.Context) (int, error) {
	s := LoadBotSettings(b.store)
	if !s.Enabled {
		return 0, nil
	}
	d, ok := b.notif.Get(s.DestinationID)
	if !ok || d.Kind != KindTelegram || d.BotToken == "" {
		return 0, errors.New("telegram bot: the chosen channel is gone or has no bot token")
	}
	var ups []tgUpdate
	pctx, cancel := context.WithTimeout(ctx, time.Duration(b.pollS+20)*time.Second)
	defer cancel()
	err := b.call(pctx, d, "getUpdates", map[string]any{"offset": b.offset, "timeout": b.pollS,
		"allowed_updates": []string{"callback_query"}}, &ups)
	if err != nil {
		return 0, err
	}
	for _, u := range ups {
		if u.UpdateID >= b.offset {
			b.offset = u.UpdateID + 1 // confirm: Telegram does not send it again
		}
		if u.CallbackQuery != nil {
			b.handleCallback(ctx, s, d, u)
		}
	}
	return len(ups), nil
}

// Run polls until stop closes. While the bot is off it only re-reads the settings.
func (b *TelegramBot) Run(stop <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-stop; cancel() }()
	failures := 0
	for ctx.Err() == nil {
		wait := time.Duration(0)
		if !LoadBotSettings(b.store).Enabled {
			wait = b.idle
		} else if _, err := b.Poll(ctx); err != nil && ctx.Err() == nil {
			failures++
			if failures == 1 || failures%20 == 0 {
				log.Printf("telegram bot: %v", err)
			}
			wait = min(time.Duration(failures)*2*time.Second, time.Minute)
		} else {
			failures = 0
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
		}
	}
}

// ---- button presses ----

func (b *TelegramBot) audit(user string, tgID int64, action, target, detail string, ok bool) {
	b.store.Audit(AuditEntry{User: user, IP: "telegram", Action: action, Target: target,
		Detail: strings.TrimSpace(fmt.Sprintf("%s (telegram user %d)", detail, tgID)), Success: ok})
}

// handleCallback checks the press in this order: the Telegram user maps to an
// enabled hub account, the keyboard is known and not expired, the press came
// from the channel's chat, the account has the role, the button was not used.
func (b *TelegramBot) handleCallback(ctx context.Context, s BotSettings, d Destination, u tgUpdate) {
	cq := u.CallbackQuery
	reply := func(text string) {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := b.call(rctx, d, "answerCallbackQuery", map[string]any{"callback_query_id": cq.ID, "text": text, "show_alert": true}, nil); err != nil {
			log.Printf("telegram bot: %v", err)
		}
	}
	name, mapped := s.userFor(cq.From.ID)
	if !mapped {
		b.audit("", cq.From.ID, "telegram.denied", "", "unknown telegram user", false)
		reply("Not allowed: this Telegram account is not linked to a hub account.")
		return
	}
	user, _, err := b.store.userWithHash(name)
	if err != nil || user.Disabled {
		b.audit(name, cq.From.ID, "telegram.denied", "", "linked account is missing or disabled", false)
		reply("Not allowed: the linked hub account is disabled.")
		return
	}
	id, act, ok := strings.Cut(cq.Data, ":")
	if !ok || (act != actAck && act != actSilence && act != actRestart) {
		b.audit(user.Username, cq.From.ID, "telegram.denied", "", "bad callback data", false)
		reply("Unknown button.")
		return
	}
	now := b.now()
	// Validate and claim the action under the lock; the slow parts (agent
	// command, Telegram HTTP calls) run unlocked so Keyboard is never blocked.
	deny, g := b.claim(id, act, user, cq.From.ID, cq.Message, now)
	if g == nil {
		deny(reply)
		return
	}
	target := g.server + procSuffix(g.proc)
	msg, err := b.perform(act, g, user.Username, now)
	b.mu.Lock()
	delete(g.busy, act)
	if err == nil {
		g.used[act] = true
	}
	b.mu.Unlock()
	if err != nil {
		b.audit(user.Username, cq.From.ID, "telegram."+actName(act), target, "failed: "+err.Error(), false)
		reply("Failed: " + err.Error())
		return
	}
	b.audit(user.Username, cq.From.ID, "telegram."+actName(act), target, g.rule+": "+msg, true)
	reply(msg)
	b.refresh(ctx, d, id, g, cq.Message.MessageID)
}

// claim runs the checks that need the group and marks the action in flight.
// It returns the group on success; otherwise a nil group and a function that
// audits the denial and sends the reply (called by the caller, unlocked).
func (b *TelegramBot) claim(id, act string, user User, tgID int64, m *tgMessage, now time.Time) (func(func(string)), *group) {
	b.mu.Lock()
	defer b.mu.Unlock()
	denied := func(target, detail, text string) (func(func(string)), *group) {
		return func(reply func(string)) {
			b.audit(user.Username, tgID, "telegram."+actName(act), target, detail, false)
			reply(text)
		}, nil
	}
	g := b.groups[id]
	if g == nil || !now.Before(g.expires) {
		delete(b.groups, id)
		return denied("", "button expired", "This button has expired. Use the dashboard.")
	}
	target := g.server + procSuffix(g.proc)
	if m == nil || strconv.FormatInt(m.Chat.ID, 10) != strings.TrimSpace(g.chat) {
		return denied(target, "press from another chat", "Not allowed from this chat.")
	}
	need := roleOperator
	if act == actRestart {
		need = roleAdmin
	}
	if roleRank[user.Role] < roleRank[need] {
		return denied(target, "denied: requires "+need, "Not allowed: this needs the "+need+" role.")
	}
	if g.used[act] || g.busy[act] {
		return denied(target, "replay: button already used", "Already done.")
	}
	g.busy[act] = true
	return nil, g
}

func actName(act string) string {
	switch act {
	case actAck:
		return "ack"
	case actSilence:
		return "silence"
	}
	return "restart"
}

func (b *TelegramBot) perform(act string, g *group, user string, now time.Time) (string, error) {
	switch act {
	case actAck:
		if _, err := b.engine.Ack(g.key, user+" (telegram)", "via Telegram button", 0); err != nil {
			return "", err
		}
		return "Acknowledged.", nil
	case actSilence:
		_, err := b.engine.sil.Create(Silence{TSStart: now.UnixMilli(), TSEnd: now.Add(silenceFor).UnixMilli(),
			Rule: g.rule, Server: g.server, Process: g.proc, Comment: "silenced for 1 h from a Telegram button", CreatedBy: user}, now)
		if err != nil {
			return "", err
		}
		return "Silenced for 1 hour.", nil
	}
	if err := b.command(g.server, common.Command{Action: "restart", Target: g.proc}); err != nil {
		return "", err
	}
	return "Restart sent.", nil
}

// refresh swaps the keyboard for the buttons that are still unused.
func (b *TelegramBot) refresh(ctx context.Context, d Destination, id string, g *group, msgID int64) {
	chat, err := strconv.ParseInt(strings.TrimSpace(g.chat), 10, 64)
	if err != nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b.mu.Lock()
	row := b.row(id, g)
	b.mu.Unlock()
	kb := map[string]any{"inline_keyboard": [][]map[string]string{row}}
	if err := b.call(rctx, d, "editMessageReplyMarkup", map[string]any{"chat_id": chat, "message_id": msgID, "reply_markup": kb}, nil); err != nil {
		log.Printf("telegram bot: %v", err)
	}
}
