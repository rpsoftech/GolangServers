package common

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHealthCheckValidate(t *testing.T) {
	good := []HealthCheck{
		{Type: "http", URL: "http://127.0.0.1:8080/health"},
		{Type: "http", URL: "https://localhost/x", Host: "app.example.com", ExpectStatus: "200-299,404"},
		{Type: "http", URL: "http://[::1]:80/"},
		{Type: "http", URL: "http://db.internal/", AllowRemote: true},
		{Type: "tcp", Address: "127.0.0.1:5432", Action: "restart"},
		{Type: "command", Command: "pg_isready -h 127.0.0.1", Action: "none"},
	}
	for i, h := range good {
		if err := h.Validate(); err != nil {
			t.Errorf("good %d: %v", i, err)
		}
	}
	bad := map[string]HealthCheck{
		"remote host":      {Type: "http", URL: "http://example.com/"},
		"remote tcp":       {Type: "tcp", Address: "10.0.0.5:22"},
		"scheme":           {Type: "http", URL: "file:///etc/passwd"},
		"ftp":              {Type: "http", URL: "ftp://127.0.0.1/"},
		"no url":           {Type: "http"},
		"tcp no port":      {Type: "tcp", Address: "127.0.0.1"},
		"empty command":    {Type: "command", Command: "  "},
		"no type":          {},
		"bad type":         {Type: "icmp"},
		"bad action":       {Type: "tcp", Address: "127.0.0.1:1", Action: "reboot"},
		"bad status":       {Type: "http", URL: "http://127.0.0.1/", ExpectStatus: "ok"},
		"backwards range":  {Type: "http", URL: "http://127.0.0.1/", ExpectStatus: "300-200"},
		"negative timeout": {Type: "tcp", Address: "127.0.0.1:1", TimeoutMs: -1},
	}
	for name, h := range bad {
		if err := h.Validate(); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestStatusRanges(t *testing.T) {
	h := HealthCheck{ExpectStatus: "200-299, 404"}
	for code, want := range map[int]bool{200: true, 299: true, 300: false, 404: true, 500: false} {
		if h.StatusOK(code) != want {
			t.Errorf("status %d: got %v", code, !want)
		}
	}
	if !(HealthCheck{}).StatusOK(302) || (HealthCheck{}).StatusOK(404) {
		t.Error("default range is 200-399")
	}
}

func TestDependencyJSONForms(t *testing.T) {
	var apps []AppConfig
	in := `[{"name":"web","script":"x","depends_on":["db",{"name":"cache","condition":"healthy","timeout":5000,"on_timeout":"start_anyway"}]}]`
	if err := json.Unmarshal([]byte(in), &apps); err != nil {
		t.Fatal(err)
	}
	d := apps[0].DependsOn
	if len(d) != 2 || d[0].Name != "db" || d[0].ConditionOrDefault() != DepOnline || d[0].Timeout() != DefaultDependTimeoutMs {
		t.Fatalf("string form: %+v", d)
	}
	if d[1].Name != "cache" || d[1].Condition != DepHealthy || d[1].Timeout() != 5000 || d[1].OnTimeoutOrDefault() != OnTimeoutStartAnyway {
		t.Fatalf("object form: %+v", d[1])
	}
	if err := json.Unmarshal([]byte(`[{"name":"w","script":"x","depends_on":[5]}]`), &apps); err == nil {
		t.Fatal("a number is not a dependency")
	}
}

func TestValidateDependencies(t *testing.T) {
	bad := map[string][]Dependency{
		"self":       {{Name: "web"}},
		"empty":      {{}},
		"twice":      {{Name: "a"}, {Name: "a"}},
		"condition":  {{Name: "a", Condition: "alive"}},
		"on_timeout": {{Name: "a", OnTimeout: "ignore"}},
		"timeout":    {{Name: "a", TimeoutMs: -5}},
	}
	for name, d := range bad {
		if ValidateDependencies("web", d) == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if err := ValidateDependencies("web", []Dependency{{Name: "a"}, {Name: "b", Condition: "ready"}}); err != nil {
		t.Fatal(err)
	}
}

func app(name string, deps ...string) AppConfig {
	a := AppConfig{Name: name, Script: "x"}
	for _, d := range deps {
		a.DependsOn = append(a.DependsOn, Dependency{Name: d})
	}
	return a
}

func names(apps []AppConfig) string {
	var out []string
	for _, a := range apps {
		out = append(out, a.Name)
	}
	return strings.Join(out, ",")
}

func TestStartOrder(t *testing.T) {
	got, err := StartOrder([]AppConfig{app("web", "api", "cache"), app("api", "db"), app("cache"), app("db"), app("job")})
	if err != nil {
		t.Fatal(err)
	}
	if n := names(got); n != "db,api,cache,web,job" {
		t.Fatalf("order = %s", n)
	}
	// dependencies outside the list are ignored, order of independent apps is kept
	got, err = StartOrder([]AppConfig{app("b", "running"), app("a")})
	if err != nil || names(got) != "b,a" {
		t.Fatalf("got %s, %v", names(got), err)
	}
}

func TestStartOrderCycleNamesTheCycle(t *testing.T) {
	_, err := StartOrder([]AppConfig{app("x"), app("a", "b"), app("b", "c"), app("c", "a")})
	if err == nil || !strings.Contains(err.Error(), "dependency cycle: a -> b -> c -> a") {
		t.Fatalf("err = %v", err)
	}
	_, err = StartOrder([]AppConfig{app("a", "a")})
	if err == nil || !strings.Contains(err.Error(), "a -> a") {
		t.Fatalf("self cycle: %v", err)
	}
}

func TestEcosystemLoadRejectsCycleAndWarnsUnknown(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := write("cycle.json", `{"apps":[{"name":"a","script":"x","depends_on":["b"]},{"name":"b","script":"x","depends_on":["a"]}]}`)
	if _, err := LoadEcosystem(p, ""); err == nil || !strings.Contains(err.Error(), "dependency cycle: a -> b -> a") {
		t.Fatalf("err = %v", err)
	}
	p = write("ok.yaml", "apps:\n  - name: web\n    script: x\n    depends_on:\n      - db\n      - name: cache\n        condition: healthy\n    health_check:\n      type: http\n      url: http://127.0.0.1:1/h\n      action: restart\n  - name: db\n    script: y\n")
	apps, warns, err := LoadEcosystemWarn(p, "")
	if err != nil || len(apps) != 2 || apps[0].HealthCheck == nil || apps[0].HealthCheck.Action != "restart" {
		t.Fatalf("apps %+v err %v", apps, err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], `"cache"`) {
		t.Fatalf("warnings = %v", warns)
	}
	p = write("bad.json", `{"apps":[{"name":"a","script":"x","health_check":{"type":"http","url":"http://example.com"}}]}`)
	if _, err := LoadEcosystem(p, ""); err == nil || !strings.Contains(err.Error(), "allow_remote") {
		t.Fatalf("err = %v", err)
	}
}
