package hub

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testKey is the key every test hub uses unless a test changes the environment.
const testKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func TestMain(m *testing.M) {
	os.Setenv(SecretKeyEnv, testKey)
	os.Unsetenv(SecretKeyFileEnv)
	os.Exit(m.Run())
}

// noEnvKey makes the hub use the key file in the home.
func noEnvKey(t *testing.T) {
	t.Helper()
	t.Setenv(SecretKeyEnv, "")
	t.Setenv(SecretKeyFileEnv, "")
}

const probeToken = "123456:PROBE-BOT-TOKEN-xyz"

func putProbe(t *testing.T, st *Store) {
	t.Helper()
	if err := st.PutSetting(settingChannels, []Destination{{ID: "t1", Kind: "telegram", Name: "tg", Enabled: true, ChatID: "1", BotToken: probeToken}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(setBackupHeartbeat, "https://hc.example/ping/PROBE-HEARTBEAT"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(settingOps, OpsSettings{HubName: "prod", HeartbeatURL: "https://push.example/PROBE-OPS"}); err != nil {
		t.Fatal(err)
	}
}

func rawSetting(t *testing.T, st *Store, key string) string {
	t.Helper()
	var v string
	if err := st.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSecretBoxRoundTripWrongKeyAndTamper(t *testing.T) {
	k1, _ := ParseSecretKey(testKey)
	k2, _ := ParseSecretKey(strings.Repeat("ab", 32))
	b1, _ := newSecretBox(k1)
	b2, _ := newSecretBox(k2)
	s1 := b1.seal([]byte("hello"), "channels")
	s2 := b1.seal([]byte("hello"), "channels")
	if s1 == s2 {
		t.Error("two seals of the same value must differ (random nonce)")
	}
	if got, err := b1.open(s1, "channels"); err != nil || string(got) != "hello" {
		t.Fatalf("round trip: %q %v", got, err)
	}
	if _, err := b2.open(s1, "channels"); !errors.Is(err, ErrSecretKey) {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := b1.open(s1, "ops"); err == nil {
		t.Error("a value must not open under another setting name")
	}
	flipped := []byte(s1)
	flipped[len(flipped)-3] ^= 1
	if _, err := b1.open(string(flipped), "channels"); err == nil {
		t.Error("tampered value opened")
	}
	if _, err := b1.open(secretPrefix+"AAAA", "channels"); err == nil {
		t.Error("short value opened")
	}
}

func TestParseSecretKeyFormats(t *testing.T) {
	for _, ok := range []string{testKey, "ESIzRFVmd4iZqrvM3e7/ABEiM0RVZneImaq7zN3u/wA=", "ESIzRFVmd4iZqrvM3e7_ABEiM0RVZneImaq7zN3u_wA", " " + testKey + "\n"} {
		if _, err := ParseSecretKey(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "short", strings.Repeat("zz", 32), testKey + "00"} {
		if _, err := ParseSecretKey(bad); !errors.Is(err, ErrSecretKey) {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}

func TestSecretSettingsAreEncryptedAndReadBack(t *testing.T) {
	home := t.TempDir()
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	putProbe(t, st)
	for _, k := range []string{settingChannels, setBackupHeartbeat, settingOps} {
		if v := rawSetting(t, st, k); !strings.HasPrefix(v, secretPrefix) || strings.Contains(v, "PROBE") {
			t.Errorf("%s is stored as %q", k, v)
		}
	}
	var d []Destination
	if ok, err := st.GetSetting(settingChannels, &d); err != nil || !ok || d[0].BotToken != probeToken {
		t.Fatalf("read back: %v %v %+v", ok, err, d)
	}
	var hb string
	if _, err := st.GetSetting(setBackupHeartbeat, &hb); err != nil || !strings.Contains(hb, "PROBE-HEARTBEAT") {
		t.Fatalf("heartbeat: %q %v", hb, err)
	}
	// settings that hold no secret stay plain, so they can be inspected and queried
	if err := st.PutSetting("backup_schedule", "daily 03:00"); err != nil {
		t.Fatal(err)
	}
	if v := rawSetting(t, st, "backup_schedule"); v != `"daily 03:00"` {
		t.Errorf("plain setting stored as %q", v)
	}
	// the whole database file holds no plain secret
	st.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	for _, f := range []string{"hub.db", "hub.db-wal"} {
		if b, err := os.ReadFile(filepath.Join(home, f)); err == nil && bytes.Contains(b, []byte("PROBE")) {
			t.Errorf("%s contains a plain secret", f)
		}
	}
}

func TestFirstRunCreatesKeyFileAndKeepsItUsable(t *testing.T) {
	noEnvKey(t)
	home := t.TempDir()
	st, err := OpenStore(home)
	if err != nil {
		t.Fatalf("first start without any key must work: %v", err)
	}
	putProbe(t, st)
	st.Close()
	kf := filepath.Join(home, SecretKeyFileName)
	fi, err := os.Stat(kf)
	if err != nil {
		t.Fatal("no key file created:", err)
	}
	if runtimeHasUnixModes() && fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode %v, want 0600", fi.Mode().Perm())
	}
	st, err = OpenStore(home)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	var d []Destination
	if _, err := st.GetSetting(settingChannels, &d); err != nil || d[0].BotToken != probeToken {
		t.Fatalf("secrets unreadable after restart: %v", err)
	}
	st.Close()

	// key file lost: the hub must refuse with a message that says what to do
	os.Remove(kf)
	_, err = OpenStore(home)
	if !errors.Is(err, ErrSecretKey) || !strings.Contains(err.Error(), "no key was found") {
		t.Fatalf("missing key: %v", err)
	}
	// wrong key from the environment
	t.Setenv(SecretKeyEnv, strings.Repeat("cd", 32))
	_, err = OpenStore(home)
	if !errors.Is(err, ErrSecretKey) || !strings.Contains(err.Error(), "wrong key") {
		t.Fatalf("wrong key: %v", err)
	}
	// malformed key
	t.Setenv(SecretKeyEnv, "not a key")
	if _, err = OpenStore(home); !errors.Is(err, ErrSecretKey) {
		t.Fatalf("malformed key: %v", err)
	}
}

func TestKeyFromEnvFileVariable(t *testing.T) {
	noEnvKey(t)
	kf := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(kf, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(SecretKeyFileEnv, kf)
	home := t.TempDir()
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	putProbe(t, st)
	st.Close()
	if _, err := os.Stat(filepath.Join(home, SecretKeyFileName)); err == nil {
		t.Error("a key file in the home must not be created when PMGO_SECRET_KEY_FILE names one")
	}
	t.Setenv(SecretKeyFileEnv, filepath.Join(t.TempDir(), "missing"))
	if _, err := OpenStore(home); !errors.Is(err, ErrSecretKey) {
		t.Errorf("missing named key file: %v", err)
	}
}

func TestPlainSecretsAreEncryptedByTheMigration(t *testing.T) {
	home := t.TempDir()
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	// what an older hub (no encryption) left behind
	plain := `[{"id":"t1","kind":"telegram","name":"tg","enabled":true,"chat_id":"1","bot_token":"` + probeToken + `"}]`
	st.db.Exec(`UPDATE settings SET value=? WHERE key='channels'`, plain)
	if _, err := st.db.Exec(`INSERT OR REPLACE INTO settings(key,value) VALUES('channels',?),('ops','{"heartbeat_url":"https://x.example/PROBE-OPS"}')`, plain); err != nil {
		t.Fatal(err)
	}
	st.db.Exec(`DELETE FROM secret_meta`)
	st.db.Exec(`DELETE FROM schema_migrations WHERE version=15`)
	st.Close()

	st, err = OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, k := range []string{settingChannels, settingOps} {
		if v := rawSetting(t, st, k); !strings.HasPrefix(v, secretPrefix) {
			t.Errorf("%s still plain: %q", k, v)
		}
	}
	var d []Destination
	if _, err := st.GetSetting(settingChannels, &d); err != nil || d[0].BotToken != probeToken {
		t.Fatalf("migrated value unreadable: %v %+v", err, d)
	}
}

func TestRotateSecretKey(t *testing.T) {
	noEnvKey(t)
	home := t.TempDir()
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	putProbe(t, st)
	st.Close()
	kf := filepath.Join(home, SecretKeyFileName)
	oldKey, _ := os.ReadFile(kf)

	var out bytes.Buffer
	if err := cmdRotateSecretKey(home, "", &out); err != nil {
		t.Fatalf("rotate: %v\n%s", err, out.String())
	}
	newKey, _ := os.ReadFile(kf)
	if bytes.Equal(oldKey, newKey) {
		t.Fatal("key file not replaced")
	}
	if strings.Contains(out.String(), strings.TrimSpace(string(newKey))) {
		t.Error("the new key must not be printed")
	}
	prev, _ := filepath.Glob(kf + ".previous-*")
	if len(prev) != 1 {
		t.Fatalf("old key not kept: %v", prev)
	}
	st, err = OpenStore(home)
	if err != nil {
		t.Fatalf("open with the new key: %v", err)
	}
	var d []Destination
	if _, err := st.GetSetting(settingChannels, &d); err != nil || d[0].BotToken != probeToken {
		t.Fatalf("secret lost by rotation: %v", err)
	}
	st.Close()
	// the old key no longer opens the database
	t.Setenv(SecretKeyEnv, strings.TrimSpace(string(oldKey)))
	if _, err := OpenStore(home); !errors.Is(err, ErrSecretKey) {
		t.Errorf("old key still works: %v", err)
	}
	// rotating with a key that does not match refuses and changes nothing
	t.Setenv(SecretKeyEnv, strings.Repeat("ee", 32))
	if err := cmdRotateSecretKey(home, "", &out); !errors.Is(err, ErrSecretKey) {
		t.Errorf("rotate with a wrong key: %v", err)
	}
}

func TestRotateSecretKeyWhenKeyComesFromEnvironment(t *testing.T) {
	home := t.TempDir() // TestMain key in the environment
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	putProbe(t, st)
	st.Close()
	var out bytes.Buffer
	if err := cmdRotateSecretKey(home, "", &out); err != nil {
		t.Fatal(err)
	}
	nk, err := os.ReadFile(filepath.Join(home, SecretKeyFileName+".new"))
	if err != nil {
		t.Fatal("new key not written beside the home config:", err)
	}
	t.Setenv(SecretKeyEnv, strings.TrimSpace(string(nk)))
	st, err = OpenStore(home)
	if err != nil {
		t.Fatalf("open with the new key: %v", err)
	}
	st.Close()
	if !strings.Contains(out.String(), SecretKeyEnv) {
		t.Errorf("instructions missing: %s", out.String())
	}
}

func TestBackupRestoreNeedsTheKey(t *testing.T) {
	noEnvKey(t)
	home, st, _ := mkHome(t)
	putProbe(t, st)
	arch := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := CreateBackup(home, arch, BackupOptions{}); err != nil {
		t.Fatal(err)
	}
	key, _ := os.ReadFile(filepath.Join(home, SecretKeyFileName))

	// the archive holds neither the key nor a plain secret
	stage := t.TempDir()
	if _, err := ReadArchive(arch, stage); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(stage, SecretKeyFileName)); err == nil {
		t.Error("the key must not be in the archive")
	}
	if b, _ := os.ReadFile(filepath.Join(stage, "hub.db")); bytes.Contains(b, []byte("PROBE")) {
		t.Error("archive holds a plain secret")
	}

	// without the key: clear error, target untouched
	target := filepath.Join(t.TempDir(), "restored")
	_, err := RestoreBackup(arch, target, RestoreOptions{})
	if !errors.Is(err, ErrSecretKey) || !strings.Contains(err.Error(), "no key was found") {
		t.Fatalf("restore without key: %v", err)
	}
	if _, serr := os.Stat(target); serr == nil {
		t.Error("restore without the key created the target")
	}
	// with a wrong key
	t.Setenv(SecretKeyEnv, strings.Repeat("12", 32))
	if _, err := RestoreBackup(arch, target, RestoreOptions{}); !errors.Is(err, ErrSecretKey) || !strings.Contains(err.Error(), "wrong key") {
		t.Fatalf("restore with a wrong key: %v", err)
	}
	// with the key: restores, hub opens and reads the secret
	t.Setenv(SecretKeyEnv, strings.TrimSpace(string(key)))
	if _, err := RestoreBackup(arch, target, RestoreOptions{}); err != nil {
		t.Fatalf("restore with the key: %v", err)
	}
	rs, err := OpenStore(target)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var d []Destination
	if _, err := rs.GetSetting(settingChannels, &d); err != nil || d[0].BotToken != probeToken {
		t.Fatalf("restored secret unreadable: %v", err)
	}
}

func TestRestoreKeepsTheKeyFileOfTheOldHome(t *testing.T) {
	noEnvKey(t)
	home, st, lg := mkHome(t)
	putProbe(t, st)
	arch := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := CreateBackup(home, arch, BackupOptions{}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	lg.Close() // Windows cannot move an open file
	// same home, data replaced: the key file must still be there afterwards
	if _, err := RestoreBackup(arch, home, RestoreOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, SecretKeyFileName)); err != nil {
		t.Fatalf("key file lost by restore: %v", err)
	}
	rs, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	rs.Close()
}

func TestCheckConfigReportsKeyProblems(t *testing.T) {
	noEnvKey(t)
	home := t.TempDir()
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	putProbe(t, st)
	st.Close()
	if p := CheckConfig(home, CheckFlags{Listen: ":8080"}); len(p) != 0 {
		t.Fatalf("healthy hub reports %v", p)
	}
	t.Setenv(SecretKeyEnv, strings.Repeat("ab", 32))
	if p := CheckConfig(home, CheckFlags{Listen: ":8080"}); len(p) == 0 || !strings.Contains(strings.Join(p, "\n"), "wrong key") {
		t.Errorf("wrong key not reported: %v", p)
	}
	t.Setenv(SecretKeyEnv, "garbage")
	if p := CheckConfig(home, CheckFlags{Listen: ":8080"}); len(p) == 0 {
		t.Error("malformed key not reported")
	}
	t.Setenv(SecretKeyEnv, "")
	os.Remove(filepath.Join(home, SecretKeyFileName))
	if p := CheckConfig(home, CheckFlags{Listen: ":8080"}); !strings.Contains(strings.Join(p, "\n"), "no key was found") {
		t.Errorf("missing key not reported: %v", p)
	}
}

// The API never returns a stored secret, also not the new ones (heartbeat URLs).
func TestAPIOutputHoldsNoSecret(t *testing.T) {
	srv, api, _ := newAPI(t)
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "adm", roleAdmin))}
	vw := authz{cookie: mkSession(t, api, mkUser(t, api, "vwr", roleViewer))}
	secrets := []string{probeToken, "PROBE-OPS-URL", "PROBE-BACKUP-URL", "PROBE-HOOK", "PROBE-HMAC", "PROBE-SMTP"}
	for _, c := range []string{
		`{"kind":"telegram","name":"tg","enabled":true,"min_level":"info","chat_id":"1","bot_token":"` + probeToken + `"}`,
		`{"kind":"webhook","name":"wh","enabled":true,"min_level":"info","url":"https://hook.example/PROBE-HOOK","secret":"PROBE-HMAC"}`,
		`{"kind":"email","name":"em","enabled":true,"min_level":"info","smtp_host":"smtp.example","smtp_port":587,"smtp_user":"u","smtp_password":"PROBE-SMTP","from":"a@example.com","to":["b@example.com"]}`,
	} {
		if r := do(t, srv, "POST", "/api/channels", c, ad); r.StatusCode != 200 {
			t.Fatalf("create: %d %s", r.StatusCode, bodyOf(r))
		}
	}
	if r := do(t, srv, "PUT", "/api/settings/ops", `{"heartbeat_url":"https://push.example/PROBE-OPS-URL"}`, ad); r.StatusCode != 200 {
		t.Fatalf("ops: %d %s", r.StatusCode, bodyOf(r))
	}
	if r := do(t, srv, "PUT", "/api/backups/settings", `{"heartbeat_url":"https://hc.example/PROBE-BACKUP-URL"}`, ad); r.StatusCode != 200 {
		t.Fatalf("backup settings: %d %s", r.StatusCode, bodyOf(r))
	}
	for _, k := range []string{settingChannels, settingOps, setBackupHeartbeat} {
		if v := rawSetting(t, api.store, k); !strings.HasPrefix(v, secretPrefix) {
			t.Errorf("%s stored as %.40q", k, v)
		}
	}
	var all strings.Builder
	for _, p := range []string{"/api/channels", "/api/settings/ops", "/api/settings/info", "/api/backups", "/api/audit?limit=500", "/api/alerts/history", "/api/alerts/deliveries", "/api/alerts/rules", "/api/silences", "/api/users", "/api/agent-keys"} {
		for _, z := range []authz{ad, vw} {
			all.WriteString(bodyOf(do(t, srv, "GET", p, "", z)))
		}
	}
	for _, s := range secrets {
		if strings.Contains(all.String(), s) {
			t.Errorf("API output leaks %q", s)
		}
	}
}

func runtimeHasUnixModes() bool { return os.PathSeparator == '/' }
