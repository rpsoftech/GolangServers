package hub

import (
	"bytes"
	"errors"
	"fmt"
	"sort"

	"github.com/google/pprof/profile"
)

// Server-side conversion of a pprof profile into what the dashboard draws:
// a compact flamegraph tree and a top table. See pm2go-profiling.md.

const (
	maxTreeDepth = 200  // deeper stacks are cut (runaway recursion)
	topRows      = 100  // rows of the top table
	minNodeShare = 5000 // frames under 1/5000 of the total are folded into their parent
)

// FlameNode is one frame of the flamegraph. Names are function names; Value is
// the sum of the samples that pass through the frame.
type FlameNode struct {
	Name     string       `json:"n"`
	Value    int64        `json:"v"`
	Children []*FlameNode `json:"c,omitempty"`
}

// TopRow is one function of the top table.
type TopRow struct {
	Name string `json:"name"`
	File string `json:"file,omitempty"`
	Line int64  `json:"line,omitempty"`
	Flat int64  `json:"flat"`
	Cum  int64  `json:"cum"`
}

// ProfileView is the answer of GET /api/profiles/{id}.
type ProfileView struct {
	Meta    ProfileMeta `json:"meta"`
	Sample  string      `json:"sample"`  // sample type shown, e.g. cpu
	Unit    string      `json:"unit"`    // nanoseconds, bytes, count
	Samples []string    `json:"samples"` // every sample type of the profile
	Total   int64       `json:"total"`
	// DurationNanos is the capture duration recorded in the profile (cpu).
	DurationNanos int64      `json:"duration_ns,omitempty"`
	Flame         *FlameNode `json:"flame"`
	Top           []TopRow   `json:"top"`
}

// defaultSample picks the sample type of a kind, falling back to the last
// one (pprof's own default).
func defaultSample(kind string, types []*profile.ValueType) int {
	want := map[string][]string{
		"cpu":       {"cpu"},
		"heap":      {"inuse_space"},
		"goroutine": {"goroutine", "goroutines"},
		"mutex":     {"delay"},
		"block":     {"delay"},
	}[kind]
	for _, w := range want {
		for i, t := range types {
			if t.Type == w {
				return i
			}
		}
	}
	return len(types) - 1
}

// BuildProfileView parses gz or raw pprof bytes. sample picks a sample type by
// name ("" = the default of kind).
func BuildProfileView(data []byte, meta ProfileMeta, sample string) (*ProfileView, error) {
	p, err := profile.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if len(p.SampleType) == 0 {
		return nil, errors.New("profile has no sample types")
	}
	idx := defaultSample(meta.Kind, p.SampleType)
	v := &ProfileView{Meta: meta, DurationNanos: p.DurationNanos}
	for i, t := range p.SampleType {
		v.Samples = append(v.Samples, t.Type)
		if sample != "" && t.Type == sample {
			idx = i
		}
	}
	if sample != "" && p.SampleType[idx].Type != sample {
		return nil, fmt.Errorf("profile has no sample type %q", sample)
	}
	v.Sample, v.Unit = p.SampleType[idx].Type, p.SampleType[idx].Unit

	root := &FlameNode{Name: "root"}
	type acc struct {
		row  TopRow
		seen int // sample index that last counted this function in cum
	}
	funcs := map[string]*acc{}
	for si, s := range p.Sample {
		if idx >= len(s.Value) || s.Value[idx] <= 0 {
			continue
		}
		val := s.Value[idx]
		root.Value += val
		// frames from the root to the leaf; inlined calls of one location are
		// listed callee first, so walk them backwards too
		var frames []*profile.Line
		for i := len(s.Location) - 1; i >= 0; i-- {
			ls := s.Location[i].Line
			for j := len(ls) - 1; j >= 0; j-- {
				frames = append(frames, &ls[j])
			}
		}
		if len(frames) == 0 {
			continue
		}
		n := root
		for d, f := range frames {
			if d >= maxTreeDepth {
				break
			}
			name := funcName(f)
			var next *FlameNode
			for _, c := range n.Children {
				if c.Name == name {
					next = c
					break
				}
			}
			if next == nil {
				next = &FlameNode{Name: name}
				n.Children = append(n.Children, next)
			}
			next.Value += val
			n = next
		}
		for i, f := range frames {
			name := funcName(f)
			a := funcs[name]
			if a == nil {
				a = &acc{row: TopRow{Name: name}, seen: -1}
				if f.Function != nil {
					a.row.File = f.Function.Filename
				}
				a.row.Line = f.Line
				funcs[name] = a
			}
			if a.seen != si {
				a.row.Cum += val
				a.seen = si
			}
			if i == len(frames)-1 {
				a.row.Flat += val
			}
		}
	}
	v.Total = root.Value
	v.Flame = root
	prune(root, root.Value/minNodeShare)
	sortTree(root)
	for _, a := range funcs {
		v.Top = append(v.Top, a.row)
	}
	sort.Slice(v.Top, func(i, j int) bool {
		a, b := v.Top[i], v.Top[j]
		if a.Flat != b.Flat {
			return a.Flat > b.Flat
		}
		if a.Cum != b.Cum {
			return a.Cum > b.Cum
		}
		return a.Name < b.Name
	})
	if len(v.Top) > topRows {
		v.Top = v.Top[:topRows]
	}
	return v, nil
}

func funcName(l *profile.Line) string {
	if l.Function == nil || l.Function.Name == "" {
		return "(unknown)"
	}
	return l.Function.Name
}

// prune drops frames below min (their value stays in the parent, which is how
// a flamegraph shows self time).
func prune(n *FlameNode, min int64) {
	kept := n.Children[:0]
	for _, c := range n.Children {
		if c.Value >= min {
			prune(c, min)
			kept = append(kept, c)
		}
	}
	n.Children = kept
}

func sortTree(n *FlameNode) {
	sort.Slice(n.Children, func(i, j int) bool {
		if n.Children[i].Value != n.Children[j].Value {
			return n.Children[i].Value > n.Children[j].Value
		}
		return n.Children[i].Name < n.Children[j].Name
	})
	for _, c := range n.Children {
		sortTree(c)
	}
}
