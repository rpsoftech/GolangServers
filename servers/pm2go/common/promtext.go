package common

import (
	"bytes"
	"math"
	"sort"
	"strconv"
	"strings"
)

// PromWriter writes the Prometheus text exposition format (version 0.0.4) by
// hand, so pm2go needs no client library. Both the hub and the daemon use it.
// It is not safe for concurrent use: one writer per scrape.
type PromWriter struct {
	buf  bytes.Buffer
	seen map[string]bool
}

// PromLabel is one name/value pair of a sample.
type PromLabel struct{ Name, Value string }

// L is a short constructor for a label.
func L(name, value string) PromLabel { return PromLabel{name, value} }

// NewPromWriter returns an empty writer.
func NewPromWriter() *PromWriter { return &PromWriter{seen: map[string]bool{}} }

// Bytes is the document written so far.
func (w *PromWriter) Bytes() []byte { return w.buf.Bytes() }

// Family writes the HELP and TYPE lines of a metric. Calling it twice for the
// same name is a no-op, so a family stays in one block.
func (w *PromWriter) Family(name, typ, help string) {
	if w.seen[name] {
		return
	}
	w.seen[name] = true
	w.buf.WriteString("# HELP " + name + " " + escapeHelp(help) + "\n")
	w.buf.WriteString("# TYPE " + name + " " + typ + "\n")
}

// Sample writes one value line.
func (w *PromWriter) Sample(name string, v float64, labels ...PromLabel) {
	w.buf.WriteString(name)
	writeLabels(&w.buf, labels)
	w.buf.WriteByte(' ')
	w.buf.WriteString(FormatPromFloat(v))
	w.buf.WriteByte('\n')
}

// Histogram writes the _bucket, _sum and _count lines of one histogram series.
// counts[i] is the number of observations at or below bounds[i] (not
// cumulative); total is the observation count, which also feeds the +Inf bucket.
func (w *PromWriter) Histogram(name string, bounds []float64, counts []int64, sum float64, total int64, labels ...PromLabel) {
	var cum int64
	for i, b := range bounds {
		cum += counts[i]
		w.Sample(name+"_bucket", float64(cum), append(append([]PromLabel{}, labels...), L("le", FormatPromFloat(b)))...)
	}
	w.Sample(name+"_bucket", float64(total), append(append([]PromLabel{}, labels...), L("le", "+Inf"))...)
	w.Sample(name+"_sum", sum, labels...)
	w.Sample(name+"_count", float64(total), labels...)
}

func writeLabels(b *bytes.Buffer, labels []PromLabel) {
	if len(labels) == 0 {
		return
	}
	b.WriteByte('{')
	for i, l := range labels {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(SanitizePromName(l.Name, false))
		b.WriteString(`="`)
		b.WriteString(EscapeLabelValue(l.Value))
		b.WriteByte('"')
	}
	b.WriteByte('}')
}

// EscapeLabelValue escapes backslash, double quote and newline, the three
// characters the format reserves inside a label value. Invalid UTF-8 is replaced.
func EscapeLabelValue(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if !strings.ContainsAny(s, "\\\"\n") {
		return s
	}
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func escapeHelp(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(strings.ToValidUTF8(s, "�"))
}

// SanitizePromName turns any string into a valid metric name (colon allowed)
// or label name: other characters become "_" and a leading digit gets a "_".
func SanitizePromName(s string, metric bool) string {
	var b strings.Builder
	for i, r := range s {
		ok := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (metric && r == ':') || (i > 0 && r >= '0' && r <= '9')
		switch {
		case ok:
			b.WriteRune(r)
		case i == 0 && r >= '0' && r <= '9':
			b.WriteByte('_')
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// FormatPromFloat renders a sample value: NaN, +Inf and -Inf by name, integers
// without exponent, everything else in the shortest round-trip form.
func FormatPromFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// SortedKeys returns the keys of m in order, for stable output.
func SortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nan() float64         { return math.NaN() }
func inf(sign int) float64 { return math.Inf(sign) }
