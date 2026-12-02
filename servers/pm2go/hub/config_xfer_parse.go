package hub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Reading the file: JSON or YAML (JSON is checked first when the file starts with a brace),
// strict decoding, and the line of any path for error messages.

const maxConfigFile = 8 << 20

type parsedFile struct {
	doc  *ConfigDoc
	root *yaml.Node // nil when the file could not give positions
	errs []ImportError
}

var yamlLineRe = regexp.MustCompile(`line (\d+)`)

func lineOfOffset(data []byte, off int64) int {
	if off > int64(len(data)) {
		off = int64(len(data))
	}
	return bytes.Count(data[:off], []byte("\n")) + 1
}

func parseConfigFile(data []byte) *parsedFile {
	pf := &parsedFile{}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		pf.errs = append(pf.errs, ImportError{Msg: "the file is empty"})
		return pf
	}
	if len(data) > maxConfigFile {
		pf.errs = append(pf.errs, ImportError{Msg: "the file is larger than 8 MiB"})
		return pf
	}
	var jsonBytes []byte
	if t := bytes.TrimSpace(data); t[0] == '{' {
		var probe any
		if err := json.Unmarshal(data, &probe); err != nil {
			e := ImportError{Msg: "not valid JSON: " + err.Error()}
			var se *json.SyntaxError
			if errors.As(err, &se) {
				e.Line = lineOfOffset(data, se.Offset)
			}
			pf.errs = append(pf.errs, e)
			return pf
		}
		jsonBytes = data
		var n yaml.Node
		if yaml.Unmarshal(data, &n) == nil {
			pf.root = &n
		}
	} else {
		var n yaml.Node
		if err := yaml.Unmarshal(data, &n); err != nil {
			e := ImportError{Msg: "not valid YAML: " + err.Error()}
			if m := yamlLineRe.FindStringSubmatch(err.Error()); m != nil {
				e.Line, _ = strconv.Atoi(m[1])
			}
			pf.errs = append(pf.errs, e)
			return pf
		}
		pf.root = &n
		var g any
		if err := n.Decode(&g); err != nil {
			pf.errs = append(pf.errs, ImportError{Msg: "not valid YAML: " + err.Error()})
			return pf
		}
		b, err := json.Marshal(g)
		if err != nil {
			pf.errs = append(pf.errs, ImportError{Msg: "the file uses a key that is not text"})
			return pf
		}
		jsonBytes = b
	}
	var doc ConfigDoc
	if err := json.Unmarshal(jsonBytes, &doc); err != nil {
		pf.errs = append(pf.errs, pf.decodeErr("", err))
		return pf
	}
	// Unknown top-level keys are reported but do not stop the check of the rest.
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(jsonBytes, &keys)
	for k := range keys {
		if !topLevelKeys[k] {
			pf.errs = append(pf.errs, ImportError{Path: k, Line: pf.line(k), Msg: "unknown field (a typo, or the file comes from a newer pm2go)"})
		}
	}
	nonFatal := len(pf.errs)
	switch {
	case doc.Format != configFormat:
		pf.errs = append(pf.errs, ImportError{Path: "format", Line: pf.line("format"), Msg: fmt.Sprintf("must be %q: this is not a pm2go configuration file", configFormat)})
	case doc.Version == 0:
		pf.errs = append(pf.errs, ImportError{Path: "version", Line: pf.line("version"), Msg: "version is required"})
	case doc.Version > configVersion:
		pf.errs = append(pf.errs, ImportError{Path: "version", Line: pf.line("version"), Msg: fmt.Sprintf("file version %d is newer than this hub understands (%d): update this hub first", doc.Version, configVersion)})
	case doc.Version < 1:
		pf.errs = append(pf.errs, ImportError{Path: "version", Line: pf.line("version"), Msg: "unknown version"})
	}
	if len(pf.errs) == nonFatal {
		pf.doc = &doc
	}
	return pf
}

var unknownFieldRe = regexp.MustCompile(`unknown field "([^"]+)"`)

// decodeErr turns a decoder error under path into an ImportError with a line.
func (pf *parsedFile) decodeErr(path string, err error) ImportError {
	e := ImportError{Path: path, Msg: jsonErrMsg(err)}
	var te *json.UnmarshalTypeError
	switch {
	case errors.As(err, &te):
		if te.Field != "" {
			e.Path = joinPath(path, te.Field)
		}
		e.Msg = fmt.Sprintf("expected %s, found %s", te.Type, te.Value)
	case unknownFieldRe.MatchString(err.Error()):
		f := unknownFieldRe.FindStringSubmatch(err.Error())[1]
		e.Path = joinPath(path, f)
		e.Msg = "unknown field (a typo, or the file comes from a newer pm2go)"
	}
	e.Line = pf.line(e.Path)
	return e
}

func joinPath(a, b string) string {
	if a == "" {
		return b
	}
	return a + "." + b
}

func jsonErrMsg(err error) string { return strings.TrimPrefix(err.Error(), "json: ") }

// decodeItem strictly decodes one list element and records the problem when it fails.
func (pf *parsedFile) decodeItem(plan *ImportPlan, path string, raw json.RawMessage, v any) bool {
	if err := decodeStrict(raw, v); err != nil {
		plan.Errors = append(plan.Errors, pf.decodeErr(path, err))
		return false
	}
	return true
}

// itemErr records a validation error of an item. When the message starts with a
// field name of the type (the Validate messages do), the path points at that field.
func (pf *parsedFile) itemErr(plan *ImportPlan, path string, err error, t reflect.Type) {
	p := path
	msg := err.Error()
	names := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		names[strings.Split(t.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	for _, word := range strings.FieldsFunc(msg, func(r rune) bool { return !(r == '_' || r >= 'a' && r <= 'z') }) {
		if names[word] {
			p = path + "." + word
			break
		}
	}
	plan.Errors = append(plan.Errors, ImportError{Path: p, Line: pf.line(p), Msg: msg})
}

// line returns the line of the path in the file, or of its nearest parent; 0 when unknown.
// Segments are keys, indexes, or text such as "rules[3]" or "a.b".
func (pf *parsedFile) line(segs ...any) int {
	if pf == nil || pf.root == nil || len(pf.root.Content) == 0 {
		return 0
	}
	var path []any
	for _, s := range segs {
		str, ok := s.(string)
		if !ok {
			path = append(path, s)
			continue
		}
		for _, part := range strings.Split(str, ".") {
			name := part
			var idx []int
			for {
				i := strings.LastIndex(name, "[")
				if i < 0 || !strings.HasSuffix(name, "]") {
					break
				}
				n, err := strconv.Atoi(name[i+1 : len(name)-1])
				if err != nil {
					break
				}
				idx = append([]int{n}, idx...)
				name = name[:i]
			}
			if name != "" {
				path = append(path, name)
			}
			for _, n := range idx {
				path = append(path, n)
			}
		}
	}
	n := pf.root.Content[0]
	line := n.Line
	for _, seg := range path {
		var next *yaml.Node
		switch k := seg.(type) {
		case string:
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value == k {
						line = n.Content[i].Line
						next = n.Content[i+1]
						break
					}
				}
			}
		case int:
			if n.Kind == yaml.SequenceNode && k >= 0 && k < len(n.Content) {
				next = n.Content[k]
				line = next.Line
			}
		}
		if next == nil {
			break
		}
		n = next
	}
	return line
}

// Marshal writes the file as "json" (default) or "yaml".
func (d *ConfigDoc) Marshal(format string) ([]byte, error) {
	switch format {
	case "", "json":
		b, err := json.MarshalIndent(d, "", "  ")
		return append(b, '\n'), err
	case "yaml", "yml":
		b, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		var n yaml.Node
		if err := yaml.Unmarshal(b, &n); err != nil {
			return nil, err
		}
		unflow(&n)
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(&n); err != nil {
			return nil, err
		}
		return buf.Bytes(), enc.Close()
	}
	return nil, fmt.Errorf("format must be json or yaml")
}

func unflow(n *yaml.Node) {
	n.Style = 0 // block style, and the encoder quotes only the strings that need it
	for _, c := range n.Content {
		unflow(c)
	}
}

var topLevelKeys = map[string]bool{"format": true, "version": true, "exported_at": true, "hub": true, "rules": true, "channels": true, "silences": true, "labels": true, "settings": true, "sealed": true}
