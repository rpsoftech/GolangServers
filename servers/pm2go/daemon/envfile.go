package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// maxEnvFileBytes bounds one env file; a larger file is almost certainly a mistake.
const maxEnvFileBytes = 1 << 20

// parseEnv parses .env syntax and returns "KEY=value" entries in file order
// (a later entry for the same key wins when the environment is built).
//
//	KEY=value            plain value, ends at end of line or at " #" (a comment)
//	export KEY=value     the export prefix is ignored
//	KEY="a b\n"          double quotes: \n \r \t \" \\ \$ are escapes
//	KEY='a $b'           single quotes: literal
//	KEY=                 empty value
//	# comment            comment line; blank lines are ignored
//
// There is no variable expansion and no multi-line value. name is used in
// error messages, which carry the line number.
func parseEnv(name string, data []byte) ([]string, error) {
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	var out []string
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fail := func(format string, a ...any) ([]string, error) {
			return nil, fmt.Errorf("%s:%d: %s", name, i+1, fmt.Sprintf(format, a...))
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			line = strings.TrimSpace(rest)
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return fail("expected KEY=value")
		}
		key = strings.TrimSpace(key)
		if !validEnvKey(key) {
			return fail("invalid variable name %q", key)
		}
		v, err := parseEnvValue(strings.TrimLeft(val, " \t"))
		if err != nil {
			return fail("%s", err)
		}
		out = append(out, key+"="+v)
	}
	return out, nil
}

func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		switch {
		case r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
		case i > 0 && (r >= '0' && r <= '9' || r == '.' || r == '-'):
		default:
			return false
		}
	}
	return true
}

// parseEnvValue reads the text after "KEY=".
func parseEnvValue(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	switch s[0] {
	case '\'':
		end := strings.IndexByte(s[1:], '\'')
		if end < 0 {
			return "", fmt.Errorf("unterminated single quote")
		}
		return s[1 : 1+end], trailingOK(s[2+end:])
	case '"':
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			switch c := s[i]; c {
			case '"':
				return b.String(), trailingOK(s[i+1:])
			case '\\':
				if i+1 >= len(s) {
					return "", fmt.Errorf("unterminated double quote")
				}
				i++
				switch s[i] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '"', '\\', '$':
					b.WriteByte(s[i])
				default: // unknown escape: keep it as written
					b.WriteByte('\\')
					b.WriteByte(s[i])
				}
			default:
				b.WriteByte(c)
			}
		}
		return "", fmt.Errorf("unterminated double quote")
	}
	// Unquoted: a comment starts at whitespace followed by '#'.
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
			s = s[:i]
			break
		}
	}
	return strings.TrimRight(s, " \t"), nil
}

// trailingOK accepts blanks or a comment after a closing quote.
func trailingOK(rest string) error {
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.HasPrefix(rest, "#") {
		return nil
	}
	return fmt.Errorf("unexpected text after closing quote")
}

// loadEnvFiles reads the files in order (relative paths are relative to cwd)
// and returns their entries. A missing or unreadable file is an error. warn
// receives a message for a world-writable file, which is still loaded.
func loadEnvFiles(cwd string, paths []string, warn func(string)) ([]string, error) {
	var out []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) && cwd != "" {
			p = filepath.Join(cwd, p)
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, fmt.Errorf("env_file: %w", err)
		}
		st, err := f.Stat()
		if err == nil && runtime.GOOS != "windows" && st.Mode().Perm()&0o002 != 0 && warn != nil { // Windows reports 0666 for every file
			warn(fmt.Sprintf("env file %s is world-writable (mode %04o); anyone can change this app's environment", p, st.Mode().Perm()))
		}
		data, err := io.ReadAll(io.LimitReader(f, maxEnvFileBytes+1))
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("env_file: %w", err)
		}
		if len(data) > maxEnvFileBytes {
			return nil, fmt.Errorf("env_file: %s is larger than %d bytes", p, maxEnvFileBytes)
		}
		kv, err := parseEnv(p, data)
		if err != nil {
			return nil, fmt.Errorf("env_file: %w", err)
		}
		out = append(out, kv...)
	}
	return out, nil
}
