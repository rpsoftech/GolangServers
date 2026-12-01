package hub

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	tokA   = "123456:SECRET-BOT-TOKEN-AAAA"
	smtpPw = "smtp-pass-ZZZ-9"
	hook   = "https://hooks.example.com/services/T000/B000/XXXSECRETXXX"
	sign   = "hmac-signing-secret-QQQ"
)

// seedSource fills a store with one of everything the file format carries.
func seedSource(t *testing.T) (*Store, *Dispatcher, *Engine) {
	t.Helper()
	e := setup(t)
	for _, d := range e.notif.List() { // start from known channels
		_ = e.notif.Delete(d.ID)
	}
	mk := func(d Destination) Destination {
		d, err := e.notif.Create(d)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	tg := mk(Destination{Kind: KindTelegram, Name: "oncall", Enabled: true, ChatID: "42", MinLevel: "warning", BotToken: tokA})
	mk(Destination{Kind: KindSlack, Name: "slack", Enabled: true, MinLevel: "info", URL: hook})
	mk(Destination{Kind: KindWebhook, Name: "hook", Enabled: true, MinLevel: "info", URL: "https://x.example.com/in", Secret: sign})
	mk(Destination{Kind: KindEmail, Name: "mail", Enabled: true, MinLevel: "critical", SMTPHost: "smtp.example.com", SMTPUser: "u", SMTPPassword: smtpPw, From: "a@example.com", To: []string{"b@example.com"}})
	rules := []Rule{
		{Name: "cpu", Enabled: true, Level: "warning", Type: TypeProcCPU, Threshold: 80, DurationS: 60, Destinations: []string{tg.ID}, RunbookURL: "https://wiki.example.com/cpu"},
		{Name: "metric", Enabled: true, Level: "critical", Type: TypeCustomMetric, Metric: "queue", Comparison: ">", Threshold: 5, Server: "web-*"},
		{Name: "oom", Enabled: true, Level: "critical", Type: TypeLogPattern, Pattern: "out of memory", MatchMode: MatchContains, Count: 1, WindowS: 60, Destinations: []string{tg.ID}},
		{Name: "offline", Enabled: false, Level: "critical", Type: TypeServerOffl, DurationS: 30, NotifyResolved: true},
	}
	for _, r := range rules {
		if _, err := e.eng.AddRule(r); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if _, err := NewSilences(e.store).Create(Silence{TSStart: now.UnixMilli(), TSEnd: now.Add(2 * time.Hour).UnixMilli(), Server: "web1", Comment: "deploy"}, now); err != nil {
		t.Fatal(err)
	}
	if err := e.store.SetLabels("web1", "prod", []string{"eu", "web"}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]any{"host_metrics": HostMetricsSettings{IntervalS: 30}, logRetentionKey: logRetention{Days: 9, MaxMB: 50},
		settingStatusPage: StatusPageSettings{Enabled: true, Title: "Status", Items: []StatusItemConfig{{Kind: statusKindProcess, Server: "web1", Name: "api", Label: "API"}}},
		setBackupSchedule: "daily 03:00", setBackupKeepHours: 48, settingOIDC: OIDCSettings{Enabled: true, Issuer: "https://idp.example.com", ClientID: "cid", ClientSecret: "oidc-client-secret-!!", DefaultRole: "viewer", Scopes: "openid"},
		settingOps: OpsSettings{HubName: "SOURCE-HUB", HeartbeatURL: "https://hb.example.com/SECRETPING", HeartbeatInterval: 120}} {
		if err := e.store.PutSetting(k, v); err != nil {
			t.Fatal(err)
		}
	}
	return e.store, e.notif, e.eng
}

func stateOf(t *testing.T, x *configXfer) map[string]any {
	t.Helper()
	doc, err := x.Export(ExportOptions{Passphrase: "a long passphrase"}) // sealed: compares secrets as well
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(doc)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	delete(m, "exported_at")
	delete(m, "sealed") // random salt and nonce
	delete(m, "hub")
	return m
}

func allSecretsOf(t *testing.T, x *configXfer) map[string]string {
	t.Helper()
	out := map[string]string{}
	dests, _ := x.readChannels()
	for _, d := range dests {
		for _, f := range destSecretFields {
			if v := *f.ptr(&d); v != "" {
				out[secretKey("channels", d.ID, f.name)] = v
			}
		}
	}
	var o OIDCSettings
	_, _ = x.store.GetSetting(settingOIDC, &o)
	if o.ClientSecret != "" {
		out["oidc"] = o.ClientSecret
	}
	return out
}

func TestRoundTripJSONYAMLAndSealedSecrets(t *testing.T) {
	src, sn, se := seedSource(t)
	sx := newConfigXfer(src, se, sn, nil)
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			doc, err := sx.Export(ExportOptions{Passphrase: "correct horse battery"})
			if err != nil {
				t.Fatal(err)
			}
			file, err := doc.Marshal(format)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{tokA, smtpPw, hook, sign, "oidc-client-secret-!!", "SECRETPING"} {
				if strings.Contains(string(file), secret) {
					t.Fatalf("export holds %q in clear:\n%s", secret, file)
				}
			}
			dst := newTestStore(t)
			dx := newConfigXfer(dst, nil, nil, nil)
			// A wrong passphrase fails and changes nothing.
			bad := dx.Import(file, ImportOptions{Passphrase: "not the passphrase"})
			if len(bad.Errors) == 0 || bad.Applied {
				t.Fatalf("wrong passphrase accepted: %+v", bad)
			}
			plan := dx.Import(file, ImportOptions{Passphrase: "correct horse battery", DryRun: true})
			if len(plan.Errors) != 0 || plan.Applied {
				t.Fatalf("dry run: %+v", plan)
			}
			if rs, _ := dx.readRules(); len(rs) != 0 { // a dry run adds nothing
				t.Fatalf("dry run changed rules: %d", len(rs))
			}
			plan = dx.Import(file, ImportOptions{Passphrase: "correct horse battery"})
			if len(plan.Errors) != 0 || !plan.Applied {
				t.Fatalf("apply: %+v", plan)
			}
			if !reflect.DeepEqual(allSecretsOf(t, sx), allSecretsOf(t, dx)) {
				t.Fatalf("secrets differ after the round trip")
			}
			// Importing again is a no-op.
			again := dx.Import(file, ImportOptions{Passphrase: "correct horse battery", DryRun: true})
			if len(again.Changes) != 0 {
				t.Fatalf("second import is not a no-op: %+v", again.Changes)
			}
			// Local settings of the target stay: hub name and heartbeat are not exported.
			var o OpsSettings
			_, _ = dst.GetSetting(settingOps, &o)
			if o.HubName != "" || o.HeartbeatURL != "" || o.HeartbeatInterval != 120 {
				t.Fatalf("ops after import: %+v", o)
			}
		})
	}
	// Whole state, rules compared by content (ids differ).
	dst := newTestStore(t)
	dx := newConfigXfer(dst, nil, nil, nil)
	doc, _ := sx.Export(ExportOptions{Passphrase: "correct horse battery"})
	file, _ := doc.Marshal("json")
	if p := dx.Import(file, ImportOptions{Passphrase: "correct horse battery", Mode: modeReplace}); len(p.Errors) != 0 {
		t.Fatal(p.Errors)
	}
	if a, b := stateOf(t, sx), stateOf(t, dx); !reflect.DeepEqual(a, b) {
		ja, _ := json.MarshalIndent(a, "", " ")
		jb, _ := json.MarshalIndent(b, "", " ")
		t.Fatalf("state differs\nsource: %s\ntarget: %s", ja, jb)
	}
}

func TestPlaceholdersNeedSecretsAndCanBeGiven(t *testing.T) {
	src, sn, se := seedSource(t)
	doc, _ := newConfigXfer(src, se, sn, nil).Export(ExportOptions{})
	if doc.Sealed != nil {
		t.Fatal("sealed block without a passphrase")
	}
	file, _ := doc.Marshal("json")
	dst := newTestStore(t)
	dx := newConfigXfer(dst, nil, nil, nil)
	p := dx.Import(file, ImportOptions{})
	if p.Applied || len(p.Missing) < 4 {
		t.Fatalf("missing secrets not reported: %+v", p)
	}
	given := map[string]string{}
	for _, k := range p.Missing {
		given[k] = "https://given.example.com/" + strings.ReplaceAll(k, "/", "-")
	}
	if p = dx.Import(file, ImportOptions{Secrets: given}); !p.Applied {
		t.Fatalf("with secrets: %+v", p.Errors)
	}
	for k, v := range allSecretsOf(t, dx) {
		if k != "oidc" && !strings.Contains(v, "given.example.com") {
			t.Fatalf("%s = %q", k, v)
		}
	}
	// A second import keeps the stored secrets (the placeholder means "unchanged").
	if p = dx.Import(file, ImportOptions{}); !p.Applied || len(p.Changes) != 0 {
		t.Fatalf("re-import: %+v", p)
	}
}

func TestHandEditedFileReportsEveryErrorWithPathAndLine(t *testing.T) {
	src, sn, se := seedSource(t)
	doc, _ := newConfigXfer(src, se, sn, nil).Export(ExportOptions{})
	good, _ := doc.Marshal("yaml")
	dst := newTestStore(t)
	dx := newConfigXfer(dst, nil, nil, nil)
	before := stateOf(t, dx)
	s := string(good)
	s = strings.Replace(s, " level: critical", " level: loud", -1)   // bad level
	s = strings.Replace(s, "type: server_offline", "type: nope", 1)  // unknown type
	s = strings.Replace(s, "threshold: 80", "treshold: 80", 1)       // typo
	s = strings.Replace(s, "version: 1", "version: 1\nextra: 1", 1)  // unknown top level key
	s = strings.Replace(s, "interval_s: 30", "interval_s: \"x\"", 1) // wrong type in a setting
	p := dx.Import([]byte(s), ImportOptions{Secrets: map[string]string{}})
	if p.Applied {
		t.Fatal("applied a bad file")
	}
	lines := strings.Split(s, "\n")
	for _, e := range p.Errors {
		t.Logf("%s", e)
	}
	want := map[string]string{ // path -> text expected on that line
		"extra":                            "extra:",
		"rules[0].treshold":                "treshold",
		"settings.host_metrics.interval_s": "interval_s",
	}
	for path, text := range want {
		found := false
		for _, e := range p.Errors {
			if e.Path == path {
				found = true
				if e.Line == 0 || !strings.Contains(lines[e.Line-1], text) {
					t.Errorf("%s: line %d is %q", path, e.Line, lines[max(e.Line-1, 0)])
				}
			}
		}
		if !found {
			t.Errorf("no error for %s", path)
		}
	}
	var levelErr bool
	for _, e := range p.Errors {
		levelErr = levelErr || (strings.HasSuffix(e.Path, ".level") && e.Line > 0)

	}
	if !levelErr {
		t.Errorf("level or type error missing")
	}
	if len(p.Errors) < 5 {
		t.Errorf("only %d errors, want all of them: %+v", len(p.Errors), p.Errors)
	}
	if !reflect.DeepEqual(before, stateOf(t, dx)) {
		t.Fatal("a bad file changed the hub")
	}
}

func TestJSONSyntaxErrorHasLine(t *testing.T) {
	dx := newConfigXfer(newTestStore(t), nil, nil, nil)
	p := dx.Import([]byte("{\n  \"format\": \"pm2go-config\",\n  \"version\": 1,\n  \"rules\": [ {\"name\": } ]\n}\n"), ImportOptions{})
	if len(p.Errors) != 1 || p.Errors[0].Line != 4 {
		t.Fatalf("%+v", p.Errors)
	}
}

func TestVersionAndFormatChecks(t *testing.T) {
	dx := newConfigXfer(newTestStore(t), nil, nil, nil)
	for name, in := range map[string]string{
		"newer":   `{"format":"pm2go-config","version":2}`,
		"missing": `{"format":"pm2go-config"}`,
		"format":  `{"format":"other","version":1}`,
		"empty":   ``,
		"mode":    ``,
	} {
		p := dx.Import([]byte(in), ImportOptions{})
		if len(p.Errors) == 0 || p.Applied {
			t.Errorf("%s accepted: %+v", name, p)
		}
	}
	if p := dx.Import([]byte(`{"format":"pm2go-config","version":1}`), ImportOptions{Mode: "wipe"}); len(p.Errors) == 0 {
		t.Error("bad mode accepted")
	}
	if p := dx.Import([]byte(`{"format":"pm2go-config","version":1}`), ImportOptions{}); len(p.Errors) != 0 || len(p.Changes) != 0 {
		t.Errorf("empty config: %+v", p)
	}
}

func TestReplaceRemovesAndMergeKeeps(t *testing.T) {
	src, sn, se := seedSource(t)
	doc, _ := newConfigXfer(src, se, sn, nil).Export(ExportOptions{Passphrase: "passphrase-1"})
	// target: same plus an extra rule, channel-less
	dst := newTestStore(t)
	dx := newConfigXfer(dst, nil, nil, nil)
	file, _ := doc.Marshal("json")
	if p := dx.Import(file, ImportOptions{Passphrase: "passphrase-1", Mode: modeReplace}); len(p.Errors) != 0 {
		t.Fatal(p.Errors)
	}
	extra := `{"format":"pm2go-config","version":1,"rules":[{"name":"cpu","enabled":true,"level":"warning","type":"proc_cpu","threshold":80}]}`
	p := dx.Import([]byte(extra), ImportOptions{DryRun: true})
	for _, c := range p.Changes {
		if c.Action == "remove" {
			t.Fatalf("merge removes: %+v", c)
		}
	}
	p = dx.Import([]byte(extra), ImportOptions{DryRun: true, Mode: modeReplace})
	removes := 0
	for _, c := range p.Changes {
		if c.Section == "rules" && c.Action == "remove" {
			removes++
		}
	}
	if removes != 3 { // metric, oom and offline; the other sections are absent from this file and untouched
		t.Fatalf("replace plan: %+v", p.Changes)
	}
	for _, c := range p.Changes {
		if c.Section != "rules" {
			t.Fatalf("absent section touched: %+v", c)
		}
	}
}

func TestRuleDestinationMustExist(t *testing.T) {
	dx := newConfigXfer(newTestStore(t), nil, nil, nil)
	p := dx.Import([]byte(`{"format":"pm2go-config","version":1,"rules":[{"name":"a","enabled":true,"level":"info","type":"server_offline","destinations":["telegram-nope"]}]}`), ImportOptions{})
	if p.Applied || len(p.Errors) != 1 || p.Errors[0].Path != "rules[0].destinations[0]" {
		t.Fatalf("%+v", p)
	}
}

func TestAPIAdminOnlyAuditAndNoSecretsInAnswers(t *testing.T) {
	srv, api, _ := newAPI(t)
	for _, d := range api.notif.List() {
		_ = api.notif.Delete(d.ID)
	}
	if _, err := api.notif.Create(Destination{Kind: KindSlack, Name: "s", Enabled: true, MinLevel: "info", URL: hook}); err != nil {
		t.Fatal(err)
	}
	admin := authz{cookie: mkSession(t, api, mkUser(t, api, "adm", roleAdmin))}
	if _, err := api.engine.AddRule(Rule{Name: "w", Enabled: true, Level: "warning", Type: TypeServerOffl}); err != nil {
		t.Fatal(err)
	}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "vw", roleViewer))}
	for _, z := range []authz{op, viewer, {}} {
		for _, p := range []string{"/api/config/export", "/api/config/import"} {
			if code, _ := apiDo(t, srv, "POST", p, `{}`, z); code != 403 && code != 401 {
				t.Fatalf("%s as non admin = %d", p, code)
			}
		}
	}
	code, body := apiDo(t, srv, "POST", "/api/config/export", `{"format":"yaml"}`, admin)
	if code != 200 || strings.Contains(body, "XXXSECRETXXX") || !strings.Contains(body, "<secret>") {
		t.Fatalf("export = %d\n%s", code, body)
	}
	req, _ := json.Marshal(map[string]any{"data": body, "dry_run": true})
	code, ans := apiDo(t, srv, "POST", "/api/config/import", string(req), admin)
	if code != 200 || !strings.Contains(ans, `"applied":false`) || strings.Contains(ans, "XXXSECRETXXX") {
		t.Fatalf("dry run = %d\n%s", code, ans)
	}
	// A hand-edited file with errors: 200 with the list, nothing applied.
	bad := strings.Replace(body, " level: warning", " level: loud", 1)
	req, _ = json.Marshal(map[string]any{"data": bad})
	_, ans = apiDo(t, srv, "POST", "/api/config/import", string(req), admin)
	if !strings.Contains(ans, `"errors":[{"path":"rules[`) {
		t.Fatalf("errors not listed: %s", ans)
	}
	if code, _ = apiDo(t, srv, "POST", "/api/config/import", `{"data":"x","mode":"merge"}`, admin); code != 200 {
		t.Fatal(code)
	}
	// Real import into the running hub refreshes the engine and the channel list.
	good := `{"format":"pm2go-config","version":1,"rules":[{"name":"fresh","enabled":true,"level":"info","type":"server_offline","duration_s":5}]}`
	req, _ = json.Marshal(map[string]any{"data": good})
	if code, ans = apiDo(t, srv, "POST", "/api/config/import", string(req), admin); code != 200 || !strings.Contains(ans, `"applied":true`) {
		t.Fatalf("import = %d %s", code, ans)
	}
	found := false
	for _, r := range api.engine.Rules() {
		found = found || r.Name == "fresh"
	}
	if !found {
		t.Fatal("running engine did not pick the rule up")
	}
	entries, _ := api.store.ListAudit(AuditFilter{Action: "config.*", Limit: 50})
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Action] = true
		if e.User != "adm" {
			t.Errorf("audit user %q", e.User)
		}
		if strings.Contains(e.Detail, "XXXSECRETXXX") {
			t.Error("secret in the audit log")
		}
	}
	for _, a := range []string{"config.export", "config.import", "config.import.preview"} {
		if !seen[a] {
			t.Errorf("no audit entry %s", a)
		}
	}
	_ = httptest.NewRecorder
}

func TestCLIExportImportOffline(t *testing.T) {
	srcHome, dstHome := t.TempDir(), t.TempDir()
	st, err := OpenStore(srcHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(settingChannels, []Destination{{ID: "slack-1", Kind: KindSlack, Name: "s", Enabled: true, MinLevel: "info", URL: hook}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLabels("web1", "prod", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	dir := t.TempDir()
	file, pass := filepath.Join(dir, "cfg.yaml"), filepath.Join(dir, "pass")
	_ = os.WriteFile(pass, []byte("a good passphrase\n"), 0o600)
	var out bytes.Buffer
	if err := cmdConfigExport(srcHome, file, "", true, pass, &out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(file)
	if strings.Contains(string(b), "XXXSECRETXXX") || !strings.Contains(string(b), "sealed:") {
		t.Fatalf("file: %s", b)
	}
	out.Reset()
	if err := cmdConfigImport(dstHome, file, configImportArgs{mode: modeMerge, dry: true}, nil, &out); err == nil || !strings.Contains(out.String(), "slack-1/url") {
		t.Fatalf("dry run without the passphrase: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := cmdConfigImport(dstHome, file, configImportArgs{mode: modeMerge, passFile: pass}, nil, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	st, _ = OpenStore(dstHome)
	defer st.Close()
	var l []Destination
	_, _ = st.GetSetting(settingChannels, &l)
	if len(l) != 1 || l[0].URL != hook {
		t.Fatalf("channels: %+v", l)
	}
	if e, _ := st.ListAudit(AuditFilter{Action: "config.import"}); len(e) != 1 || e[0].User != "cli" {
		t.Fatalf("audit: %+v", e)
	}
	// --ask reads the missing secret from the input.
	out.Reset()
	plain := filepath.Join(dir, "plain.json")
	if err := cmdConfigExport(srcHome, plain, "json", false, "", &out); err != nil {
		t.Fatal(err)
	}
	third := t.TempDir()
	out.Reset()
	if err := cmdConfigImport(third, plain, configImportArgs{mode: modeMerge, ask: true}, strings.NewReader("https://typed.example.com/x\n"), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	st3, _ := OpenStore(third)
	defer st3.Close()
	_, _ = st3.GetSetting(settingChannels, &l)
	if l[0].URL != "https://typed.example.com/x" {
		t.Fatalf("%+v", l)
	}
}

func TestSealRoundTripAndTamper(t *testing.T) {
	blk, err := sealSecrets(map[string]string{"a": "b"}, "passphrase-x")
	if err != nil {
		t.Fatal(err)
	}
	if m, err := openSecrets(blk, "passphrase-x"); err != nil || m["a"] != "b" {
		t.Fatalf("%v %v", m, err)
	}
	if _, err := openSecrets(blk, "passphrase-y"); err == nil {
		t.Fatal("wrong passphrase opened")
	}
	blk.Iter = pbkdfMaxIter + 1
	if _, err := openSecrets(blk, "passphrase-x"); err == nil {
		t.Fatal("absurd iteration count accepted")
	}
	if _, err := newConfigXfer(newTestStore(t), nil, nil, nil).Export(ExportOptions{Passphrase: "short"}); err == nil {
		t.Fatal("short passphrase accepted")
	}
}
