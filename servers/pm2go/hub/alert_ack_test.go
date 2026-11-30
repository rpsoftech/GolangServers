package hub

import (
	"encoding/json"
	"io"
	"mime/quotedprintable"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// ackRule is a critical memory rule with a 10 minute reminder, firing from the first pass.
func ackRule(t *testing.T, e *env, mod func(*Rule)) AlertState {
	t.Helper()
	r := Rule{Name: "mem", Enabled: true, Level: "critical", Type: TypeSystemMemory, Threshold: 50, RepeatS: 600, Chats: []string{"2"},
		NotifyResolved: true, RunbookURL: "https://wiki.example/runbooks/mem", Description: "memory over half"}
	if mod != nil {
		mod(&r)
	}
	if _, err := e.eng.AddRule(r); err != nil {
		t.Fatal(err)
	}
	e.setMem("s1", 90)
	e.eng.Evaluate()
	e.advance(time.Second)
	e.tg.waitLong(t, 1)
	a := e.eng.Active()
	if len(a) != 1 || a[0].State != "firing" {
		t.Fatalf("want one firing alert, got %+v", a)
	}
	return a[0]
}

func (e *env) setMem(server string, pct float64) {
	e.reg.mu.Lock()
	defer e.reg.mu.Unlock()
	e.reg.servers[server] = &ServerState{Name: server, Online: true, LastSeen: time.Now().UnixMilli(),
		Snapshot: &common.Snapshot{System: common.SystemSample{MemPercent: pct, MemTotal: 8 << 30, CPUCount: 4}}}
}

func TestAckStopsRemindersAndSurvivesUntilResolve(t *testing.T) {
	e := setup(t)
	a := ackRule(t, e, nil)
	st, err := e.eng.Ack(a.Key, "alice", "looking", 0)
	if err != nil || !st.Acked || st.AckedBy != "alice" || st.AckNote != "looking" {
		t.Fatalf("ack: %+v %v", st, err)
	}
	msgs := e.tg.waitLong(t, 2) // the single "acknowledged" message
	if txt := msgs[1]["text"].(string); !strings.Contains(txt, "ACKNOWLEDGED") || !strings.Contains(txt, "alice") || !strings.Contains(txt, "looking") {
		t.Fatalf("ack message: %s", txt)
	}
	for i := 0; i < 5; i++ { // many reminder intervals pass: nothing more is sent
		e.advance(10 * time.Minute)
	}
	e.idle(t)
	if e.tg.count() != 2 {
		t.Fatalf("reminders were sent while acknowledged: %d messages", e.tg.count())
	}
	if a := e.eng.Active(); len(a) != 1 || !a[0].Acked || a[0].State != "firing" {
		t.Fatalf("ack must survive and the alert must stay firing: %+v", a)
	}
	// resolves normally and the ack goes with it
	e.setMem("s1", 10)
	e.advance(time.Second)
	e.advance(11 * time.Second)
	if len(e.eng.Active()) != 0 {
		t.Fatal("alert should be resolved")
	}
	msgs = e.tg.waitLong(t, 3)
	if !strings.Contains(msgs[2]["text"].(string), "RESOLVED") {
		t.Fatalf("no resolved message: %v", msgs[2]["text"])
	}
	e.setMem("s1", 90) // fires again: a new alert, not acknowledged
	e.advance(time.Second)
	e.advance(time.Second)
	if a := e.eng.Active(); len(a) != 1 || a[0].Acked {
		t.Fatalf("a new alert must not inherit the ack: %+v", a)
	}
}

func TestAckExpiryReturnsReminders(t *testing.T) {
	e := setup(t)
	a := ackRule(t, e, nil)
	if _, err := e.eng.Ack(a.Key, "alice", "", 1500); err != nil {
		t.Fatal(err)
	}
	e.tg.waitLong(t, 2)
	e.advance(20 * time.Minute) // reminder is due but the ack holds it
	e.idle(t)
	if e.tg.count() != 2 {
		t.Fatalf("reminder during ack: %d", e.tg.count())
	}
	e.advance(6 * time.Minute) // 26 minutes: ack (25 min) is over
	msgs := e.tg.waitLong(t, 3)
	if !strings.Contains(msgs[2]["text"].(string), "still firing") {
		t.Fatalf("reminder expected after expiry: %v", msgs[2]["text"])
	}
	if a := e.eng.Active(); a[0].Acked {
		t.Fatal("expired ack still shown")
	}
}

func TestUnackReturnsReminders(t *testing.T) {
	e := setup(t)
	a := ackRule(t, e, nil)
	if _, err := e.eng.Unack(a.Key, "bob"); err != errNotAcked {
		t.Fatalf("unack of a plain alert: %v", err)
	}
	e.eng.Ack(a.Key, "alice", "n", 0)
	e.tg.waitLong(t, 2)
	e.advance(11 * time.Minute)
	e.idle(t)
	if e.tg.count() != 2 {
		t.Fatal("reminder while acked")
	}
	if _, err := e.eng.Unack(a.Key, "bob"); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Second)
	msgs := e.tg.waitLong(t, 3)
	if !strings.Contains(msgs[2]["text"].(string), "still firing") {
		t.Fatalf("reminder expected after un-ack: %v", msgs[2]["text"])
	}
}

func TestAckErrorsAndSettingOff(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.Ack("nope", "a", "", 0); err != errAlertNotFound {
		t.Fatal(err)
	}
	e.eng.AddRule(Rule{Name: "slow", Enabled: true, Level: "warning", Type: TypeSystemMemory, Threshold: 50, DurationS: 600})
	e.setMem("s1", 90)
	e.eng.Evaluate()
	a := e.eng.Active()
	if _, err := e.eng.Ack(a[0].Key, "a", "", 0); err != errNotFiring {
		t.Fatalf("pending alert: %v", err)
	}
	e.advance(601 * time.Second)
	if _, err := e.eng.Ack(a[0].Key, "a", strings.Repeat("x", 501), 0); err == nil {
		t.Fatal("long note accepted")
	}
	if _, err := e.eng.Ack(a[0].Key, "a", "", -1); err == nil {
		t.Fatal("negative ack_for accepted")
	}
	e.tg.waitLong(t, 1)
	if err := e.eng.SetAckNotify(false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.eng.Ack(a[0].Key, "a", "", 0); err != nil {
		t.Fatal(err)
	}
	e.idle(t)
	if e.tg.count() != 1 {
		t.Fatalf("ack message sent although the setting is off: %d", e.tg.count())
	}
	// history keeps the trail
	h, _ := e.eng.History(10)
	found := false
	for _, r := range h {
		if r["state"] == "acked" {
			found = true
		}
	}
	if !found {
		t.Fatal("no acked history row")
	}
}

func TestAckMessageRespectsSilence(t *testing.T) {
	e := setup(t)
	a := ackRule(t, e, nil)
	e.eng.sil.Create(Silence{TSEnd: e.clock.Add(time.Hour).UnixMilli()}, e.clock)
	e.eng.Ack(a.Key, "alice", "", 0)
	e.idle(t)
	if e.tg.count() != 1 {
		t.Fatalf("ack message sent through a silence: %d", e.tg.count())
	}
}

func TestRunbookValidation(t *testing.T) {
	ok := []string{"", "https://wiki.example/a?b=1#c", "http://10.0.0.1:8080/x", "HTTPS://Wiki.Example/x"}
	bad := []string{"javascript:alert(1)", "data:text/html,x", "file:///etc/passwd", "ftp://h/x", "//h/x", "/relative", "https://", "https://u:p@h/x",
		"https://h/a b", "https://h/\n", "JaVaScRiPt:alert(1)", "https://h/" + strings.Repeat("a", 2001), "mailto:a@b.c", "ssh://h", "https://h/<script>", `https://h/"x`, "https://h/'x"}
	for _, u := range ok {
		if err := validRunbook(u); err != nil {
			t.Errorf("%q rejected: %v", u, err)
		}
	}
	for _, u := range bad {
		if validRunbook(u) == nil {
			t.Errorf("%q accepted", u)
		}
		r := Rule{Name: "x", Level: "info", Type: TypeServerOffl, RunbookURL: u}
		if strings.TrimSpace(u) == u && r.Validate() == nil { // a rule trims surrounding whitespace first
			t.Errorf("rule with %q validated", u)
		}
		if safeRunbook(u) != "" {
			t.Errorf("safeRunbook let %q through", u)
		}
	}
}

func TestRunbookAndDescriptionFormatting(t *testing.T) {
	m := Message{State: StateFiring, Level: "critical", Rule: "r<b>", Server: "s", Detail: "d", Time: time.Unix(0, 0),
		Runbook: `https://h/x?a=1&b=2`, Description: `watch <i>this</i> & that`}
	tg := telegramText(m)
	for _, want := range []string{`<a href="https://h/x?a=1&amp;b=2">Runbook</a>`, "watch &lt;i&gt;this&lt;/i&gt; &amp; that", "r&lt;b&gt;"} {
		if !strings.Contains(tg, want) {
			t.Errorf("telegram text lacks %q:\n%s", want, tg)
		}
	}
	if strings.Contains(tg, "<script>") || strings.Contains(tg, "<i>") {
		t.Errorf("telegram text has unescaped markup:\n%s", tg)
	}
	sl := string(slackPayload(Message{State: StateFiring, Level: "info", Rule: "r", Server: "s", Runbook: "https://h/x|y?a=1&c", Description: "a <b>"}))
	if !strings.Contains(sl, `|Runbook\u003e`) || strings.Contains(sl, "x|y") || !strings.Contains(sl, "a \\u0026lt;b\\u0026gt;") {
		t.Errorf("slack payload: %s", sl)
	}
	decode := func(b []byte) string {
		d, _ := io.ReadAll(quotedprintable.NewReader(strings.NewReader(string(b))))
		return string(d)
	}
	em := decode(emailBody(Destination{From: "a@b.c", To: []string{"d@e.f"}}, m, "BND"))
	if !strings.Contains(em, "Runbook: https://h/x") || !strings.Contains(em, `<a href="https://h/x?a=1&amp;b=2">`) || strings.Contains(em, "<script>") {
		t.Errorf("email body:\n%s", em)
	}
	// a stored link that fails validation never reaches a message
	bad := Message{State: StateFiring, Level: "info", Rule: "r", Server: "s", Runbook: "javascript:alert(1)"}
	if strings.Contains(telegramText(bad), "javascript") || strings.Contains(string(slackPayload(bad)), "javascript") ||
		strings.Contains(decode(emailBody(Destination{From: "a@b.c", To: []string{"d@e.f"}}, bad, "B")), "javascript") ||
		strings.Contains(string(webhookPayload(bad)), "javascript") {
		t.Error("an invalid runbook link was formatted")
	}
	if p := string(webhookPayload(m)); !strings.Contains(p, `"runbook_url"`) || !strings.Contains(p, `"description"`) {
		t.Errorf("webhook payload: %s", p)
	}
	if p := string(webhookPayload(Message{State: StateFiring})); strings.Contains(p, "runbook") || strings.Contains(p, "description") {
		t.Errorf("webhook payload changed for rules without the fields: %s", p)
	}
}

func TestRuleWorkflowFieldsStayCompatible(t *testing.T) {
	var r Rule
	if err := json.Unmarshal([]byte(`{"name":"old","level":"info","type":"server_offline","enabled":true}`), &r); err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if !r.flapEnabled() || r.flapN() != 4 || r.flapWindow() != 30*time.Minute || !r.flapCritical() {
		t.Fatalf("defaults wrong: %+v", r)
	}
	b, _ := json.Marshal(r)
	for _, k := range []string{"runbook_url", "flap_count", "flap_window_s", "flap_notify_critical", "description"} {
		if strings.Contains(string(b), k) {
			t.Errorf("unset field %s is stored", k)
		}
	}
	for _, bad := range []Rule{{FlapCount: -2}, {FlapWindowS: -1}, {FlapWindowS: maxFlapWindowS + 1}, {Description: strings.Repeat("x", 501)}} {
		bad.Name, bad.Level, bad.Type = "x", "info", TypeServerOffl
		if bad.Validate() == nil {
			t.Errorf("%+v validated", bad)
		}
	}
}

// ---- API ----

func apiDo(t *testing.T, srv *httptest.Server, method, path, body string, z authz) (int, string) {
	t.Helper()
	r := do(t, srv, method, path, body, z)
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return r.StatusCode, string(b)
}

func TestAckAPIRolesAuditAndErrors(t *testing.T) {
	srv, api, _ := newAPI(t)
	e := &env{store: api.store, reg: api.reg, notif: api.notif, eng: api.engine, clock: time.Now()}
	e.eng.now = func() time.Time { return e.clock }
	e.eng.AddRule(Rule{Name: "mem", Enabled: true, Level: "warning", Type: TypeSystemMemory, Threshold: 50, RepeatS: 600, Chats: []string{"none"}})
	e.setMem("s1", 90)
	e.eng.Evaluate()
	e.advance(time.Second)
	act := e.eng.Active()
	if len(act) != 1 {
		t.Fatalf("active: %+v", act)
	}
	path := "/api/alerts/" + url.PathEscape(act[0].Key) + "/ack"
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "o", roleOperator))}
	if code, _ := apiDo(t, srv, "POST", path, `{"note":"x"}`, viewer); code != 403 {
		t.Fatalf("viewer ack = %d", code)
	}
	if code, _ := apiDo(t, srv, "POST", "/api/alerts/"+url.PathEscape("1|nope|")+"/ack", `{}`, op); code != 404 {
		t.Fatalf("unknown alert = %d", code)
	}
	code, body := apiDo(t, srv, "POST", path, `{"note":"on it","ack_for_s":3600}`, op)
	if code != 200 {
		t.Fatalf("ack = %d %s", code, body)
	}
	var st AlertState
	json.Unmarshal([]byte(body), &st)
	if !st.Acked || st.AckedBy != "o" || st.AckNote != "on it" || st.AckUntil == 0 {
		t.Fatalf("ack response: %s", body)
	}
	if _, body := apiDo(t, srv, "GET", "/api/alerts/active", "", viewer); !strings.Contains(body, `"acked":true`) || !strings.Contains(body, `"acked_by":"o"`) || !strings.Contains(body, `"key"`) {
		t.Fatalf("active list lacks ack fields: %s", body)
	}
	if code, _ := apiDo(t, srv, "POST", path[:len(path)-3]+"unack", ``, viewer); code != 403 {
		t.Fatalf("viewer unack = %d", code)
	}
	if code, _ := apiDo(t, srv, "POST", path[:len(path)-3]+"unack", ``, op); code != 200 {
		t.Fatalf("unack = %d", code)
	}
	if code, _ := apiDo(t, srv, "POST", path[:len(path)-3]+"unack", ``, op); code != 409 {
		t.Fatalf("second unack = %d", code)
	}
	if code, _ := apiDo(t, srv, "POST", path, `{"ack_for_s":-5}`, op); code != 400 {
		t.Fatalf("bad ack_for = %d", code)
	}
	if code, _ := apiDo(t, srv, "PUT", "/api/alerts/workflow", `{"ack_notify":false}`, op); code != 403 {
		t.Fatalf("operator workflow setting = %d", code)
	}
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "a", roleAdmin))}
	if code, _ := apiDo(t, srv, "PUT", "/api/alerts/workflow", `{"ack_notify":false}`, ad); code != 200 {
		t.Fatalf("admin workflow setting = %d", code)
	}
	if _, body := apiDo(t, srv, "GET", "/api/alerts/workflow", "", viewer); !strings.Contains(body, `"ack_notify":false`) {
		t.Fatalf("workflow: %s", body)
	}
	rows, _ := api.store.ListAudit(AuditFilter{Limit: 50})
	seen := map[string]int{}
	for _, r := range rows {
		seen[r.Action]++
	}
	if seen["alert.ack"] < 2 || seen["alert.unack"] < 2 || seen["alert.workflow.update"] != 1 {
		t.Fatalf("audit rows: %v", seen)
	}
	// rule edits stay admin only, with the new fields validated
	if code, _ := apiDo(t, srv, "POST", "/api/alerts/rules", `{"name":"x","level":"info","type":"server_offline","runbook_url":"javascript:1"}`, ad); code != 400 {
		t.Fatalf("bad runbook accepted: %d", code)
	}
	if code, _ := apiDo(t, srv, "POST", "/api/alerts/rules", `{"name":"x","level":"info","type":"server_offline","runbook_url":"https://h/x"}`, op); code != 403 {
		t.Fatalf("operator rule edit = %d", code)
	}
}
