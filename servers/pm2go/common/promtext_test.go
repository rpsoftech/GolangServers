package common

import (
	"strings"
	"testing"
)

func TestPromWriterRoundTrip(t *testing.T) {
	w := NewPromWriter()
	w.Family("pm2go_x", "gauge", "help with \\ and\nnewline")
	nasty := "a\"b\\c\nd"
	w.Sample("pm2go_x", 1.5, L("name", nasty), L("server", "s1"))
	w.Sample("pm2go_x", 2, L("name", "ok"))
	w.Family("pm2go_h", "histogram", "h")
	w.Histogram("pm2go_h", []float64{0.1, 1}, []int64{2, 1}, 1.7, 4, L("route", "/x"))
	d, err := ParseProm(string(w.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := d.Find("pm2go_x", map[string]string{"name": nasty}); !ok || s.Value != 1.5 || s.Labels["server"] != "s1" {
		t.Fatalf("escaped label lost: %+v %v", s, ok)
	}
	if s, _ := d.Find("pm2go_h_bucket", map[string]string{"le": "1"}); s.Value != 3 {
		t.Fatalf("cumulative bucket = %v", s.Value)
	}
	if s, _ := d.Find("pm2go_h_bucket", map[string]string{"le": "+Inf"}); s.Value != 4 {
		t.Fatalf("+Inf bucket = %v", s.Value)
	}
	if strings.Count(string(w.Bytes()), "\n# HELP pm2go_x")+strings.Count(string(w.Bytes()), "# HELP pm2go_x") != 1 {
		t.Fatal("HELP written twice")
	}
}

func TestParsePromRejects(t *testing.T) {
	for name, doc := range map[string]string{
		"no type":    "a 1\n",
		"bad escape": "# TYPE a gauge\na{x=\"\\q\"} 1\n",
		"dup series": "# TYPE a gauge\na 1\na 2\n",
		"bad name":   "# TYPE a gauge\n1a 1\n",
		"raw nl":     "# TYPE a gauge\na{x=\"b\n",
		"bad value":  "# TYPE a gauge\na x\n",
	} {
		if _, err := ParseProm(doc); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSanitizeAndFloat(t *testing.T) {
	for in, want := range map[string]string{"cpu.load-1": "cpu_load_1", "1abc": "_1abc", "": "_", "ok_name": "ok_name"} {
		if got := SanitizePromName(in, true); got != want {
			t.Errorf("%q -> %q want %q", in, got, want)
		}
	}
	if SanitizePromName("a:b", true) != "a:b" || SanitizePromName("a:b", false) != "a_b" {
		t.Error("colon handling")
	}
	for v, want := range map[float64]string{0: "0", 1: "1", 0.25: "0.25", 1e21: "1e+21"} {
		if FormatPromFloat(v) != want {
			t.Errorf("%v -> %s", v, FormatPromFloat(v))
		}
	}
}
