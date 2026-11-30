package common

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseByteSize(t *testing.T) {
	for in, want := range map[string]int64{
		"512M": 512 << 20, "512m": 512 << 20, "2G": 2 << 30, "1.5G": 3 << 29, "512MB": 512 << 20, "512MiB": 512 << 20,
		"100k": 100 << 10, "1T": 1 << 40, "1048576": 1 << 20, "4096B": 4096, " 64M ": 64 << 20,
	} {
		got, err := ParseByteSize(in)
		if err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "M", "abc", "-5M", "0", "12X", "1e999G", "NaN"} {
		if _, err := ParseByteSize(in); err == nil {
			t.Errorf("ParseByteSize(%q) must fail", in)
		}
	}
}

func TestLimitFieldsJSONAndValidate(t *testing.T) {
	var c AppConfig
	if err := json.Unmarshal([]byte(`{"name":"a","script":"x","memory_limit":"512M","cpu_limit":1.5,"pids_limit":200}`), &c); err != nil {
		t.Fatal(err)
	}
	if b, _ := c.MemoryLimitBytes(); b != 512<<20 || c.CPULimit != 1.5 || c.PidsLimit != 200 || !c.HasLimits() {
		t.Fatalf("%+v", c)
	}
	var n AppConfig
	if err := json.Unmarshal([]byte(`{"name":"a","script":"x","memory_limit":1048576}`), &n); err != nil {
		t.Fatal(err)
	}
	if b, _ := n.MemoryLimitBytes(); b != 1<<20 {
		t.Fatalf("number form = %q", n.MemoryLimit)
	}
	if (AppConfig{}).HasLimits() {
		t.Fatal("no limits expected")
	}
	for name, cfg := range map[string]AppConfig{
		"bad memory":   {MemoryLimit: "lots"},
		"negative cpu": {CPULimit: -1},
		"tiny cpu":     {CPULimit: 0.001},
		"negative pid": {PidsLimit: -3},
	} {
		if err := cfg.ValidateLimits(); err == nil {
			t.Errorf("%s must fail", name)
		}
	}
	if err := (AppConfig{MemoryLimit: "1G", CPULimit: 0.5, PidsLimit: 1}).ValidateLimits(); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(AppConfig{Name: "a", Script: "x"})
	if strings.Contains(string(out), "limit") {
		t.Fatalf("unset limits must not be written: %s", out)
	}
}
