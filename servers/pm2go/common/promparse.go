package common

import (
	"fmt"
	"strconv"
	"strings"
)

// PromSample is one parsed sample line.
type PromSample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// PromDoc is a parsed exposition document.
type PromDoc struct {
	Help    map[string]string
	Type    map[string]string
	Samples []PromSample
}

// ParseProm is a strict reader of the text format that the writer produces. The
// tests of the hub and the daemon use it as the reference parser: it rejects a
// sample without a TYPE line, a bad escape, a duplicate series and bad names.
func ParseProm(text string) (*PromDoc, error) {
	d := &PromDoc{Help: map[string]string{}, Type: map[string]string{}}
	seen := map[string]bool{}
	for n, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		fail := func(msg string, a ...any) (*PromDoc, error) {
			return nil, fmt.Errorf("line %d: %s: %q", n+1, fmt.Sprintf(msg, a...), line)
		}
		if strings.HasPrefix(line, "# HELP ") || strings.HasPrefix(line, "# TYPE ") {
			f := strings.SplitN(line[7:], " ", 2)
			if len(f) != 2 || !validMetricName(f[0]) {
				return fail("bad comment line")
			}
			if line[2] == 'H' {
				d.Help[f[0]] = f[1]
			} else {
				switch f[1] {
				case "counter", "gauge", "histogram", "summary", "untyped":
				default:
					return fail("unknown type")
				}
				if _, dup := d.Type[f[0]]; dup {
					return fail("duplicate TYPE")
				}
				d.Type[f[0]] = f[1]
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		s, err := parseSampleLine(line)
		if err != nil {
			return fail("%v", err)
		}
		fam := s.Name
		for _, suf := range []string{"_bucket", "_sum", "_count"} {
			if b := strings.TrimSuffix(s.Name, suf); b != s.Name && d.Type[b] == "histogram" {
				fam = b
			}
		}
		if _, ok := d.Type[fam]; !ok {
			return fail("sample of %s without TYPE", fam)
		}
		key := s.Name + "{" + labelKey(s.Labels) + "}"
		if seen[key] {
			return fail("duplicate series")
		}
		seen[key] = true
		d.Samples = append(d.Samples, s)
	}
	return d, nil
}

// Find returns the first sample of name whose labels include all of want.
func (d *PromDoc) Find(name string, want map[string]string) (PromSample, bool) {
	for _, s := range d.Samples {
		if s.Name != name {
			continue
		}
		ok := true
		for k, v := range want {
			if s.Labels[k] != v {
				ok = false
			}
		}
		if ok {
			return s, true
		}
	}
	return PromSample{}, false
}

// Count returns how many samples carry name.
func (d *PromDoc) Count(name string) int {
	n := 0
	for _, s := range d.Samples {
		if s.Name == name {
			n++
		}
	}
	return n
}

func labelKey(m map[string]string) string {
	keys := SortedKeys(m)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + strconv.Quote(m[k]) + ",")
	}
	return b.String()
}

func validMetricName(s string) bool { return s != "" && SanitizePromName(s, true) == s }

func parseSampleLine(line string) (PromSample, error) {
	s := PromSample{Labels: map[string]string{}}
	i := strings.IndexAny(line, "{ ")
	if i <= 0 {
		return s, fmt.Errorf("no value")
	}
	s.Name = line[:i]
	if !validMetricName(s.Name) {
		return s, fmt.Errorf("bad metric name")
	}
	rest := line[i:]
	if rest[0] == '{' {
		j := 1
		for {
			if j >= len(rest) {
				return s, fmt.Errorf("unterminated labels")
			}
			if rest[j] == '}' {
				j++
				break
			}
			eq := strings.Index(rest[j:], `="`)
			if eq < 0 {
				return s, fmt.Errorf("bad label")
			}
			name := rest[j : j+eq]
			if name == "" || SanitizePromName(name, false) != name {
				return s, fmt.Errorf("bad label name %q", name)
			}
			j += eq + 2
			var v strings.Builder
			for {
				if j >= len(rest) {
					return s, fmt.Errorf("unterminated label value")
				}
				c := rest[j]
				if c == '"' {
					j++
					break
				}
				if c == '\n' {
					return s, fmt.Errorf("raw newline in label value")
				}
				if c == '\\' {
					if j+1 >= len(rest) {
						return s, fmt.Errorf("bad escape")
					}
					switch rest[j+1] {
					case '\\':
						v.WriteByte('\\')
					case '"':
						v.WriteByte('"')
					case 'n':
						v.WriteByte('\n')
					default:
						return s, fmt.Errorf("bad escape \\%c", rest[j+1])
					}
					j += 2
					continue
				}
				v.WriteByte(c)
				j++
			}
			if _, dup := s.Labels[name]; dup {
				return s, fmt.Errorf("duplicate label %s", name)
			}
			s.Labels[name] = v.String()
			if j < len(rest) && rest[j] == ',' {
				j++
			}
		}
		rest = rest[j:]
	}
	if !strings.HasPrefix(rest, " ") {
		return s, fmt.Errorf("no value")
	}
	val := strings.TrimSpace(rest)
	switch val {
	case "NaN":
		s.Value = nan()
	case "+Inf":
		s.Value = inf(1)
	case "-Inf":
		s.Value = inf(-1)
	default:
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return s, fmt.Errorf("bad value")
		}
		s.Value = f
	}
	return s, nil
}
