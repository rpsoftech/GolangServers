package hub

import (
	"strings"
	"testing"
	"time"
)

// cycle drives one fire and resolve of the memory rule (no duration, recovery after 10 s).
func (e *env) cycle() {
	e.setMem("s1", 90)
	e.advance(time.Second) // pending -> firing
	e.advance(time.Second) // notification pass
	e.setMem("s1", 10)
	e.advance(time.Second)      // recovery timer starts
	e.advance(11 * time.Second) // resolved
}

func (e *env) texts() []string {
	var out []string
	for _, m := range e.tg.all() {
		out = append(out, m["text"].(string))
	}
	return out
}

func flapRule(mod func(*Rule)) Rule {
	r := Rule{Name: "mem", Enabled: true, Level: "warning", Type: TypeSystemMemory, Threshold: 50, NotifyResolved: true, Chats: []string{"1"}}
	if mod != nil {
		mod(&r)
	}
	return r
}

func TestFlappingThresholdAndHeldMessages(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(flapRule(nil))
	for i := 0; i < 4; i++ { // 4 cycles are not "more than 4": firing and resolved messages for each
		e.cycle()
	}
	e.idle(t)
	if n := e.tg.count(); n != 8 {
		t.Fatalf("first four cycles must send firing and resolved each: %d messages: %v", n, e.texts())
	}
	if len(e.eng.Flapping()) != 0 {
		t.Fatal("flapping after 4 cycles")
	}
	// fifth cycle: its firing message is sent, the resolve tips it: one flapping message instead of the resolved one
	e.cycle()
	e.idle(t)
	txt := e.texts()
	if len(txt) != 10 || !strings.Contains(txt[9], "FLAPPING") || strings.Contains(txt[9], "RESOLVED") {
		t.Fatalf("want 9 sent then one flapping message, got %d: %v", len(txt), txt)
	}
	if f := e.eng.Flapping(); len(f) != 1 || f[0].Changes != 5 {
		t.Fatalf("flapping list: %+v", f)
	}
	// while flapping: more cycles send nothing, the alert is visible and flagged
	e.setMem("s1", 90)
	e.advance(time.Second)
	e.advance(time.Second)
	a := e.eng.Active()
	if len(a) != 1 || a[0].State != "firing" || !a[0].Flapping {
		t.Fatalf("flapping alert must stay visible and flagged: %+v", a)
	}
	e.setMem("s1", 10)
	e.advance(time.Second)
	e.advance(11 * time.Second)
	e.cycle()
	e.idle(t)
	if e.tg.count() != 10 {
		t.Fatalf("messages while flapping: %v", e.texts())
	}
}

func TestFlappingQuietExitSendsStillFiringAlert(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(flapRule(func(r *Rule) { r.FlapCount = 2; r.FlapWindowS = 600 }))
	for i := 0; i < 3; i++ {
		e.cycle()
	}
	e.idle(t)
	before := e.tg.count()
	if len(e.eng.Flapping()) != 1 {
		t.Fatal("not flapping")
	}
	e.setMem("s1", 90) // fires and stays up: a real outage
	e.advance(time.Second)
	e.advance(time.Second)
	e.advance(5 * time.Minute)
	e.idle(t)
	if e.tg.count() != before {
		t.Fatal("firing message sent during flapping")
	}
	e.advance(6 * time.Minute) // stable for the whole 10 minute window
	msgs := e.tg.waitLong(t, before+1)
	last := msgs[before]["text"].(string)
	if !strings.Contains(last, "no longer flapping, still firing") {
		t.Fatalf("exit message: %s", last)
	}
	if len(e.eng.Flapping()) != 0 {
		t.Fatal("still flapping after being stable")
	}
	if a := e.eng.Active(); len(a) != 1 || a[0].Flapping {
		t.Fatalf("active: %+v", a)
	}
	// resolved messages work again
	e.setMem("s1", 10)
	e.advance(time.Second)
	e.advance(11 * time.Second)
	if m := e.tg.waitLong(t, before+2); !strings.Contains(m[before+1]["text"].(string), "RESOLVED") {
		t.Fatalf("resolved after exit: %v", e.texts())
	}
}

func TestFlappingCyclesOutsideWindowDoNotCount(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(flapRule(func(r *Rule) { r.FlapCount = 2; r.FlapWindowS = 300 }))
	for i := 0; i < 6; i++ {
		e.cycle()
		e.advance(10 * time.Minute) // each cycle is alone in its window
	}
	if len(e.eng.Flapping()) != 0 {
		t.Fatal("slow cycles flagged as flapping")
	}
	e.idle(t)
	if e.tg.count() != 12 {
		t.Fatalf("every message of a stable alert must be sent: %d", e.tg.count())
	}
}

func TestFlappingDetectionCanBeOff(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(flapRule(func(r *Rule) { r.FlapCount = -1 }))
	for i := 0; i < 8; i++ {
		e.cycle()
	}
	e.idle(t)
	if len(e.eng.Flapping()) != 0 || e.tg.count() != 16 {
		t.Fatalf("detection off: %d messages, flapping %v", e.tg.count(), e.eng.Flapping())
	}
}

func TestFlappingCriticalHourlyReminder(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(flapRule(func(r *Rule) {
		r.Level = "critical"
		r.Chats = []string{"2"}
		r.FlapCount = 1
		r.FlapWindowS = 6 * 3600
	}))
	e.cycle()
	e.cycle() // second resolve tips it
	e.idle(t)
	n := e.tg.count()
	if !strings.Contains(e.texts()[n-1], "FLAPPING") {
		t.Fatalf("no flapping message: %v", e.texts())
	}
	e.setMem("s1", 90)
	e.advance(time.Second)
	e.advance(30 * time.Minute)
	e.idle(t)
	if e.tg.count() != n {
		t.Fatal("reminder before an hour")
	}
	e.advance(31 * time.Minute)
	msgs := e.tg.waitLong(t, n+1)
	if txt := msgs[n]["text"].(string); !strings.Contains(txt, "still flapping") {
		t.Fatalf("hourly reminder: %s", txt)
	}
	e.advance(10 * time.Minute)
	e.idle(t)
	if e.tg.count() != n+1 {
		t.Fatal("second reminder too early")
	}
	e.advance(51 * time.Minute)
	e.tg.waitLong(t, n+2)
}

func TestFlappingCriticalReminderCanBeOffAndAckStopsIt(t *testing.T) {
	for _, mode := range []string{"off", "ack"} {
		e := setup(t)
		e.eng.AddRule(flapRule(func(r *Rule) {
			r.Level = "critical"
			r.Chats = []string{"2"}
			r.FlapCount = 1
			r.FlapWindowS = 6 * 3600
			if mode == "off" {
				f := false
				r.FlapNotifyCritical = &f
			}
		}))
		e.cycle()
		e.cycle()
		e.setMem("s1", 90)
		e.advance(time.Second)
		e.advance(time.Second)
		e.idle(t)
		n := e.tg.count()
		if mode == "ack" {
			a := e.eng.Active()
			if _, err := e.eng.Ack(a[0].Key, "alice", "", 0); err != nil {
				t.Fatal(err)
			}
		}
		e.advance(3 * time.Hour)
		e.idle(t)
		if e.tg.count() != n {
			t.Fatalf("%s: reminder sent: %v", mode, e.texts()[n:])
		}
	}
}

func TestFlappingRespectsSilenceAndRuleEditResets(t *testing.T) {
	e := setup(t)
	r, _ := e.eng.AddRule(flapRule(func(r *Rule) { r.FlapCount = 1 }))
	e.cycle()
	e.idle(t)
	n := e.tg.count()
	e.eng.sil.Create(Silence{TSEnd: e.clock.Add(24 * time.Hour).UnixMilli()}, e.clock)
	e.cycle() // second resolve flaps, but a silence holds the message
	e.idle(t)
	if e.tg.count() != n {
		t.Fatalf("flapping message sent through a silence: %v", e.texts())
	}
	if len(e.eng.Flapping()) != 1 {
		t.Fatal("not flapping")
	}
	if _, err := e.eng.UpdateRule(r.ID, r); err != nil {
		t.Fatal(err)
	}
	if len(e.eng.Flapping()) != 0 {
		t.Fatal("rule edit must reset flapping")
	}
}

func (f *fakeTelegram) all() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any{}, f.msgs...)
}

// waitLong waits for n messages with a generous deadline (CI runners are slow).
func (f *fakeTelegram) waitLong(t *testing.T, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if m := f.all(); len(m) >= n {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %d telegram messages, want %d: %v", f.count(), n, f.all())
	return nil
}
