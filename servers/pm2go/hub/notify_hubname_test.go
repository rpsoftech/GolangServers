package hub

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// hub_name prefixes the message in every channel format.
func TestHubNamePrefixInAllFormats(t *testing.T) {
	m := sample(StateFiring)
	m.Hub = "staging"
	for _, s := range []string{string(slackPayload(m)), string(webhookPayload(m)), emailSubject(m), telegramText(m), headline(m)} {
		if !strings.Contains(s, "staging") {
			t.Errorf("hub name missing in %q", s)
		}
	}
	if !strings.HasPrefix(headline(m), "[staging] ") || !strings.HasPrefix(emailSubject(m), "[staging] ") || !strings.HasPrefix(telegramText(m), "<b>[staging]</b> ") {
		t.Fatalf("prefix position: %q | %q | %q", headline(m), emailSubject(m), telegramText(m))
	}
	for _, st := range []string{StateResolved, StateTest} {
		x := sample(st)
		x.Hub = "staging"
		if !strings.Contains(headline(x), "[staging]") || !strings.Contains(string(slackPayload(x)), "[staging]") {
			t.Errorf("state %s lost the prefix", st)
		}
	}
	m.Hub = ""
	if strings.Contains(headline(m), "[") {
		t.Fatal("prefix without a hub name")
	}
	m.Hub = "a<b>&c"
	if strings.Contains(telegramText(m), "a<b>") {
		t.Fatal("hub name not escaped for Telegram HTML")
	}
}

func TestNotifyAndTestUseHubName(t *testing.T) {
	f := newFakeHTTP(t)
	d, _ := fastDispatcher(t)
	d.SetHubName(func() string { return "prod-eu" })
	x, err := d.Create(Destination{Kind: KindWebhook, Name: "hook", Enabled: true, MinLevel: "info", URL: f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	d.Notify(sample(StateFiring), Route{})
	waitFor(t, "notify", func() bool { return len(f.got()) == 1 })
	if !bytes.Contains(f.got()[0].body, []byte(`"hub":"prod-eu"`)) {
		t.Fatalf("webhook body %s", f.got()[0].body)
	}
	if err := d.Test(context.Background(), x.ID); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(f.got()[1].body, []byte(`"hub":"prod-eu"`)) {
		t.Fatalf("test body %s", f.got()[1].body)
	}
}

func TestTestAllAgainstFakeChannels(t *testing.T) {
	good := newFakeHTTP(t)
	bad := newFakeHTTP(t, 400)
	d, _ := fastDispatcher(t)
	d.SetHubName(func() string { return "staging" })
	g, _ := d.Create(Destination{Kind: KindSlack, Name: "good", Enabled: true, MinLevel: "critical", URL: good.srv.URL + "/s"})
	b, _ := d.Create(Destination{Kind: KindWebhook, Name: "bad", Enabled: true, MinLevel: "info", URL: bad.srv.URL + "/w", Secret: "SENTINEL_HOOK_SECRET"})
	d.Create(Destination{Kind: KindWebhook, Name: "off", Enabled: false, MinLevel: "info", URL: good.srv.URL + "/off"})

	res, err := d.TestAll(context.Background(), "warning", "")
	if err != nil || len(res) != 2 {
		t.Fatalf("results %+v err %v", res, err)
	}
	byName := map[string]TestResult{}
	for _, r := range res {
		byName[r.Name] = r
	}
	if !byName["good"].OK || byName["bad"].OK || byName["bad"].Error == "" {
		t.Fatalf("results %+v", res)
	}
	if strings.Contains(byName["bad"].Error, "SENTINEL_HOOK_SECRET") {
		t.Fatal("error leaks the secret")
	}
	if len(good.got()) != 1 || !strings.Contains(string(good.got()[0].body), "[staging]") {
		t.Fatalf("good channel got %d requests", len(good.got()))
	}
	// one channel by id; the min level of the destination does not block a test
	res, err = d.TestAll(context.Background(), "info", g.ID)
	if err != nil || len(res) != 1 || !res[0].OK {
		t.Fatalf("by id: %+v %v", res, err)
	}
	if _, err := d.TestAll(context.Background(), "loud", ""); err == nil {
		t.Fatal("bad level accepted")
	}
	if _, err := d.TestAll(context.Background(), "info", "nope"); err != errNoDestination {
		t.Fatalf("unknown id: %v", err)
	}
	_ = b
	_ = time.Second
}

func TestRunTestAlertCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PMGO_HUB_HOME", home)
	good := newFakeHTTP(t)
	bad := newFakeHTTP(t, 400)
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDispatcher(st)
	d.Create(Destination{Kind: KindWebhook, Name: "good", Enabled: true, MinLevel: "info", URL: good.srv.URL})
	badDest, _ := d.Create(Destination{Kind: KindWebhook, Name: "bad", Enabled: true, MinLevel: "info", URL: bad.srv.URL})
	saveOpsSettings(st, OpsSettings{HubName: "staging"})
	st.Close()

	var out bytes.Buffer
	err = runTestAlert([]string{"--level", "critical"}, &out)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 deliveries failed") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "ok      good") || !strings.Contains(out.String(), "FAILED  bad") {
		t.Fatalf("output:\n%s", out.String())
	}
	if len(good.got()) != 1 || !bytes.Contains(good.got()[0].body, []byte(`"hub":"staging"`)) || !bytes.Contains(good.got()[0].body, []byte(`"level":"critical"`)) {
		t.Fatalf("request %s", good.got()[0].body)
	}
	out.Reset()
	if err := runTestAlert([]string{"--channel", "nope"}, &out); err == nil {
		t.Fatal("unknown channel accepted")
	}
	_ = badDest
}
