package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// fakeBotAPI is a fake Telegram Bot API: it records every call and serves
// the queued callback updates to getUpdates.
type fakeBotAPI struct {
	srv *httptest.Server
	mu  sync.Mutex
	// calls are the recorded requests, in order.
	calls []botCall
	// queue holds the updates the next getUpdates returns.
	queue []map[string]any
	// failMethod makes that method answer 500 with a description holding the bot token.
	failMethod string
}

type botCall struct {
	method string
	body   map[string]any
}

func newFakeBotAPI(t *testing.T) *fakeBotAPI {
	f := &fakeBotAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		f.mu.Lock()
		f.calls = append(f.calls, botCall{method, m})
		fail := f.failMethod == method
		var result any = true
		if method == "getUpdates" {
			result, f.queue = f.queue, nil
			if result.([]map[string]any) == nil {
				result = []map[string]any{}
			}
		}
		f.mu.Unlock()
		if fail {
			w.WriteHeader(500)
			io.WriteString(w, `{"ok":false,"description":"boom TOKEN"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBotAPI) byMethod(method string) []botCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []botCall
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeBotAPI) waitCalls(t *testing.T, method string, n int) []botCall {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if l := f.byMethod(method); len(l) >= n {
			return l
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("want %d %s calls, got %d", n, method, len(f.byMethod(method)))
	return nil
}

// press queues a callback_query update.
func (f *fakeBotAPI) press(updateID, tgUser, chat int64, data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, map[string]any{"update_id": updateID, "callback_query": map[string]any{
		"id": fmt.Sprintf("cb%d", updateID), "from": map[string]any{"id": tgUser}, "data": data,
		"message": map[string]any{"message_id": 77, "chat": map[string]any{"id": chat}}}})
}

// botEnv is an engine with one firing process alert whose message carries buttons.
type botEnv struct {
	*env
	api  *fakeBotAPI
	bot  *TelegramBot
	dest Destination
	data map[string]string // action letter to callback_data of the firing message
	cmds []common.Command  // commands the bot sent to agents
	cmdE error
	cmu  sync.Mutex
}

const (
	tgAlice = 1001 // operator
	tgBob   = 1002 // viewer
	tgCarol = 1003 // admin
	botChat = 2    // the chat of the "oncall" channel the rule sends to
)

func newBotEnv(t *testing.T, ttl int) *botEnv {
	t.Helper()
	e := setup(t)
	b := &botEnv{env: e, api: newFakeBotAPI(t)}
	e.notif.apiBase = b.api.srv.URL
	for _, u := range []struct{ name, role string }{{"alice", roleOperator}, {"bob", roleViewer}, {"carol", roleAdmin}} {
		if _, err := e.store.CreateUser(u.name, "a-long-test-passw0rd", u.role, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range e.notif.List() {
		if d.ChatID == "2" {
			b.dest = d
		}
	}
	b.bot = NewTelegramBot(e.store, e.eng, e.notif, func(server string, c common.Command) error {
		b.cmu.Lock()
		defer b.cmu.Unlock()
		b.cmds = append(b.cmds, c)
		return b.cmdE
	})
	b.bot.pollS = 0
	b.bot.now = func() time.Time { return e.clock }
	e.notif.buttons = b.bot
	if _, err := b.bot.Save(BotSettings{Enabled: true, DestinationID: b.dest.ID, TTLSeconds: ttl, Users: []TelegramUser{
		{TelegramID: tgAlice, Username: "alice"}, {TelegramID: tgBob, Username: "bob"}, {TelegramID: tgCarol, Username: "carol"}}}); err != nil {
		t.Fatal(err)
	}
	return b
}

// fire makes the "api" process alert fire and returns the keyboard of its message.
func (b *botEnv) fire(t *testing.T) {
	t.Helper()
	if _, err := b.eng.AddRule(Rule{Name: "cpu", Enabled: true, Level: "critical", Type: TypeProcCPU, Threshold: 80, DurationS: 1,
		Chats: []string{"2"}, NotifyResolved: true}); err != nil {
		t.Fatal(err)
	}
	b.setSnapshot("s1", 5, proc("api", 90, "online"))
	b.eng.Evaluate()
	b.advance(2 * time.Second)
	sent := b.api.waitCalls(t, "sendMessage", 1)
	kb, _ := sent[0].body["reply_markup"].(map[string]any)
	rows, _ := kb["inline_keyboard"].([]any)
	if len(rows) != 1 {
		t.Fatalf("want one keyboard row, got %v", sent[0].body["reply_markup"])
	}
	b.data = map[string]string{}
	for _, x := range rows[0].([]any) {
		d := x.(map[string]any)["callback_data"].(string)
		b.data[d[strings.Index(d, ":")+1:]] = d
	}
}

func (b *botEnv) poll(t *testing.T) {
	t.Helper()
	if _, err := b.bot.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// pressPoll queues one press and handles it.
func (b *botEnv) pressPoll(t *testing.T, id, tgUser, chat int64, data string) string {
	t.Helper()
	before := len(b.api.byMethod("answerCallbackQuery"))
	b.api.press(id, tgUser, chat, data)
	b.poll(t)
	answers := b.api.byMethod("answerCallbackQuery")
	if len(answers) != before+1 {
		t.Fatalf("want one answer to the press, got %d new", len(answers)-before)
	}
	return answers[len(answers)-1].body["text"].(string)
}

func (b *botEnv) lastAudit(t *testing.T, action string) AuditEntry {
	t.Helper()
	l, err := b.store.ListAudit(AuditFilter{Action: action, Limit: 1})
	if err != nil || len(l) != 1 {
		t.Fatalf("audit %s: %v %v", action, l, err)
	}
	return l[0]
}

func (b *botEnv) commands() []common.Command {
	b.cmu.Lock()
	defer b.cmu.Unlock()
	return append([]common.Command(nil), b.cmds...)
}

func TestBotKeyboardOnlyOnFiringAlertsOfTheBotChannel(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	if len(b.data) != 3 || b.data[actAck] == "" || b.data[actSilence] == "" || b.data[actRestart] == "" {
		t.Fatalf("want ack, silence and restart buttons, got %v", b.data)
	}
	for _, d := range b.data {
		if len(d) > 64 {
			t.Fatalf("callback data %q is longer than the Telegram limit of 64 bytes", d)
		}
	}
	// another channel gets no keyboard, and neither do resolved messages
	other := Destination{ID: "x", Kind: KindTelegram, ChatID: "1"}
	if b.bot.Keyboard(other, Message{State: StateFiring, AlertKey: "k"}) != nil {
		t.Fatal("keyboard for a channel that is not the bot's")
	}
	if b.bot.Keyboard(b.dest, Message{State: StateResolved, AlertKey: "k"}) != nil {
		t.Fatal("keyboard on a resolved message")
	}
	if b.bot.Keyboard(b.dest, Message{State: StateFiring}) != nil {
		t.Fatal("keyboard without an alert key")
	}
	// off: no keyboard
	s := LoadBotSettings(b.store)
	s.Enabled = false
	if _, err := b.bot.Save(s); err != nil {
		t.Fatal(err)
	}
	if b.bot.Keyboard(b.dest, Message{State: StateFiring, AlertKey: "k", Process: "p"}) != nil {
		t.Fatal("keyboard while the bot is off")
	}
}

func TestBotAcknowledgeIsAuditedAndNotReplayable(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	if got := b.pressPoll(t, 1, tgAlice, botChat, b.data[actAck]); got != "Acknowledged." {
		t.Fatalf("answer: %q", got)
	}
	a := b.eng.Active()
	if len(a) != 1 || !a[0].Acked || !strings.Contains(a[0].AckedBy, "alice") {
		t.Fatalf("alert not acknowledged by alice: %+v", a)
	}
	au := b.lastAudit(t, "telegram.ack")
	if au.User != "alice" || !au.Success || au.IP != "telegram" || !strings.Contains(au.Detail, "1001") || au.Target != "s1 / api" {
		t.Fatalf("audit: %+v", au)
	}
	edits := b.api.byMethod("editMessageReplyMarkup")
	if len(edits) != 1 {
		t.Fatalf("want the keyboard updated once, got %d", len(edits))
	}
	rest := edits[0].body["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	if len(rest) != 2 {
		t.Fatalf("the used button must disappear, got %v", rest)
	}
	// replay of the same button
	if got := b.pressPoll(t, 2, tgAlice, botChat, b.data[actAck]); got != "Already done." {
		t.Fatalf("replay answer: %q", got)
	}
	if au := b.lastAudit(t, "telegram.ack"); au.Success || !strings.Contains(au.Detail, "replay") {
		t.Fatalf("replay audit: %+v", au)
	}
	if len(b.api.byMethod("editMessageReplyMarkup")) != 1 {
		t.Fatal("a replay must not edit the message")
	}
}

func TestBotRoleCheckPerAction(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	// viewer: nothing
	for i, act := range []string{actAck, actSilence, actRestart} {
		if got := b.pressPoll(t, int64(10+i), tgBob, botChat, b.data[act]); !strings.Contains(got, "needs the") {
			t.Fatalf("viewer %s answer: %q", act, got)
		}
	}
	if a := b.eng.Active(); a[0].Acked || len(b.commands()) != 0 {
		t.Fatal("a viewer changed something")
	}
	if len(b.store.silencesNow(b.clock)) != 0 {
		t.Fatal("a viewer created a silence")
	}
	// operator: restart needs admin
	if got := b.pressPoll(t, 20, tgAlice, botChat, b.data[actRestart]); !strings.Contains(got, "admin") {
		t.Fatalf("operator restart answer: %q", got)
	}
	if au := b.lastAudit(t, "telegram.restart"); au.Success || au.User != "alice" || !strings.Contains(au.Detail, "requires admin") {
		t.Fatalf("audit: %+v", au)
	}
	if len(b.commands()) != 0 {
		t.Fatal("an operator restarted a process")
	}
	// the denied press did not use the button: admin can still restart
	if got := b.pressPoll(t, 21, tgCarol, botChat, b.data[actRestart]); got != "Restart sent." {
		t.Fatalf("admin restart answer: %q", got)
	}
	cmds := b.commands()
	if len(cmds) != 1 || cmds[0].Action != "restart" || cmds[0].Target != "api" {
		t.Fatalf("commands: %+v", cmds)
	}
	if au := b.lastAudit(t, "telegram.restart"); !au.Success || au.User != "carol" {
		t.Fatalf("audit: %+v", au)
	}
	if got := b.pressPoll(t, 22, tgCarol, botChat, b.data[actRestart]); got != "Already done." || len(b.commands()) != 1 {
		t.Fatalf("restart replay: %q, %d commands", got, len(b.commands()))
	}
}

func TestBotFailedRestartCanBeRetried(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	b.cmu.Lock(); b.cmdE = errors.New("agent offline"); b.cmu.Unlock()
	if got := b.pressPoll(t, 1, tgCarol, botChat, b.data[actRestart]); got != "Failed: agent offline" {
		t.Fatalf("answer: %q", got)
	}
	b.cmu.Lock(); b.cmdE = nil; b.cmu.Unlock()
	if got := b.pressPoll(t, 2, tgCarol, botChat, b.data[actRestart]); got != "Restart sent." {
		t.Fatalf("retry answer: %q", got)
	}
}

func TestBotSilenceForOneHour(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	if got := b.pressPoll(t, 1, tgAlice, botChat, b.data[actSilence]); got != "Silenced for 1 hour." {
		t.Fatalf("answer: %q", got)
	}
	cur := b.eng.sil.Current(b.clock)
	if len(cur) != 1 || cur[0].Rule != "cpu" || cur[0].Server != "s1" || cur[0].Process != "api" || cur[0].CreatedBy != "alice" ||
		cur[0].TSEnd-cur[0].TSStart != time.Hour.Milliseconds() {
		t.Fatalf("silence: %+v", cur)
	}
	if !silencedBy(cur, b.clock, "cpu", "s1", "api", "critical") || silencedBy(cur, b.clock.Add(61*time.Minute), "cpu", "s1", "api", "critical") {
		t.Fatal("the silence must cover the alert for one hour only")
	}
	if au := b.lastAudit(t, "telegram.silence"); !au.Success || au.User != "alice" {
		t.Fatalf("audit: %+v", au)
	}
}

func TestBotUnknownAndDisabledUsersAreRejected(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	if got := b.pressPoll(t, 1, 424242, botChat, b.data[actAck]); !strings.Contains(got, "not linked") {
		t.Fatalf("answer: %q", got)
	}
	if au := b.lastAudit(t, "telegram.denied"); au.Success || !strings.Contains(au.Detail, "424242") {
		t.Fatalf("audit: %+v", au)
	}
	// the role is read at press time: demote, then disable
	u, _, _ := b.store.userWithHash("alice")
	viewer := roleViewer
	if _, err := b.store.UpdateUser(u.ID, &viewer, nil); err != nil {
		t.Fatal(err)
	}
	if got := b.pressPoll(t, 2, tgAlice, botChat, b.data[actAck]); !strings.Contains(got, "operator") {
		t.Fatalf("demoted answer: %q", got)
	}
	op, off := roleOperator, true
	if _, err := b.store.UpdateUser(u.ID, &op, &off); err != nil {
		t.Fatal(err)
	}
	if got := b.pressPoll(t, 3, tgAlice, botChat, b.data[actAck]); !strings.Contains(got, "disabled") {
		t.Fatalf("disabled answer: %q", got)
	}
	if b.eng.Active()[0].Acked {
		t.Fatal("a rejected user acknowledged the alert")
	}
}

func TestBotButtonsExpire(t *testing.T) {
	b := newBotEnv(t, 600)
	b.fire(t)
	b.clock = b.clock.Add(10*time.Minute + time.Second)
	if got := b.pressPoll(t, 1, tgAlice, botChat, b.data[actAck]); !strings.Contains(got, "expired") {
		t.Fatalf("answer: %q", got)
	}
	if au := b.lastAudit(t, "telegram.ack"); au.Success || !strings.Contains(au.Detail, "expired") {
		t.Fatalf("audit: %+v", au)
	}
	if len(b.bot.groups) != 0 {
		t.Fatal("the expired keyboard must be forgotten")
	}
	if a := b.eng.Active(); len(a) == 1 && a[0].Acked {
		t.Fatal("an expired button acknowledged the alert")
	}
}

func TestBotRejectsPressFromAnotherChatAndBadData(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	if got := b.pressPoll(t, 1, tgAlice, 99, b.data[actAck]); !strings.Contains(got, "another chat") && !strings.Contains(got, "this chat") {
		t.Fatalf("answer: %q", got)
	}
	for i, data := range []string{"", "nocolon", "deadbeefdeadbeef:z", "deadbeefdeadbeef:a"} {
		got := b.pressPoll(t, int64(2+i), tgAlice, botChat, data)
		if !strings.Contains(got, "Unknown") && !strings.Contains(got, "expired") {
			t.Fatalf("data %q answer: %q", data, got)
		}
	}
	if b.eng.Active()[0].Acked {
		t.Fatal("a bad press acknowledged the alert")
	}
}

func TestBotPollConfirmsUpdates(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	b.api.press(41, tgBob, botChat, b.data[actAck])
	b.poll(t)
	b.poll(t)
	polls := b.api.byMethod("getUpdates")
	if len(polls) != 2 {
		t.Fatalf("want 2 polls, got %d", len(polls))
	}
	if polls[0].body["offset"].(float64) != 0 || polls[1].body["offset"].(float64) != 42 {
		t.Fatalf("offsets: %v then %v", polls[0].body["offset"], polls[1].body["offset"])
	}
	if allowed := polls[0].body["allowed_updates"].([]any); len(allowed) != 1 || allowed[0] != "callback_query" {
		t.Fatalf("allowed_updates: %v", allowed)
	}
}

func TestBotDoesNothingWhileOff(t *testing.T) {
	b := newBotEnv(t, 0)
	s := LoadBotSettings(b.store)
	s.Enabled = false
	if _, err := b.bot.Save(s); err != nil {
		t.Fatal(err)
	}
	if n, err := b.bot.Poll(context.Background()); n != 0 || err != nil || len(b.api.byMethod("getUpdates")) != 0 {
		t.Fatalf("polled while off: %d %v", n, err)
	}
}

func TestBotRunLoopHandlesPressesAndStops(t *testing.T) {
	b := newBotEnv(t, 0)
	b.fire(t)
	b.bot.idle = 10 * time.Millisecond
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { b.bot.Run(stop); close(done) }()
	b.api.press(5, tgAlice, botChat, b.data[actAck])
	b.api.waitCalls(t, "answerCallbackQuery", 1)
	close(stop)
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the run loop did not stop")
	}
	if !b.eng.Active()[0].Acked {
		t.Fatal("the press was not handled")
	}
}

func TestBotErrorsNeverContainTheToken(t *testing.T) {
	b := newBotEnv(t, 0)
	b.api.failMethod = "getUpdates"
	_, err := b.bot.Poll(context.Background())
	if err == nil || strings.Contains(err.Error(), "TOKEN") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error: %v", err)
	}
}

func TestBotSettingsValidation(t *testing.T) {
	b := newBotEnv(t, 0)
	good := LoadBotSettings(b.store)
	cases := map[string]func(s *BotSettings){
		"unknown channel":  func(s *BotSettings) { s.DestinationID = "nope" },
		"unknown account":  func(s *BotSettings) { s.Users = append(s.Users, TelegramUser{TelegramID: 5, Username: "ghost"}) },
		"zero telegram id": func(s *BotSettings) { s.Users = []TelegramUser{{Username: "alice"}} },
		"duplicate id":     func(s *BotSettings) { s.Users = []TelegramUser{{TelegramID: 5, Username: "alice"}, {TelegramID: 5, Username: "bob"}} },
		"ttl too small":    func(s *BotSettings) { s.TTLSeconds = 5 },
		"ttl too large":    func(s *BotSettings) { s.TTLSeconds = 30 * 24 * 3600 },
	}
	for name, mod := range cases {
		s := good
		s.Users = append([]TelegramUser(nil), good.Users...)
		mod(&s)
		if _, err := b.bot.Save(s); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if got := LoadBotSettings(b.store); len(got.Users) != 3 {
		t.Fatalf("a rejected save changed the settings: %+v", got)
	}
}

func TestBotKeyboardMemoryIsBounded(t *testing.T) {
	b := newBotEnv(t, 0)
	for i := 0; i < maxGroups+50; i++ {
		b.clock = b.clock.Add(time.Millisecond)
		if b.bot.Keyboard(b.dest, Message{State: StateFiring, AlertKey: fmt.Sprint("k", i), Process: "p"}) == nil {
			t.Fatal("no keyboard")
		}
	}
	if n := len(b.bot.groups); n > maxGroups {
		t.Fatalf("%d keyboards remembered, bound is %d", n, maxGroups)
	}
}

// silencesNow lists the silences in effect, for tests.
func (s *Store) silencesNow(now time.Time) []Silence { return NewSilences(s).Current(now) }
