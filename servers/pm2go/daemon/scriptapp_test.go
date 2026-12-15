package daemon

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The script app is the shared helper application of the supervisor tests on
// Windows (no sh, sleep or ping.exe there). The test binary is started again
// as `<test binary> -c <script>` with the daemon's PMGO_NAME in the
// environment, and runs a tiny subset of sh:
//
//	emit N | want NAME VALUE | marker FILE | exit N | true | sleep SECONDS | exec CMD | echo TEXT [>&2] | printf 'A\nB\n'
//	seq A B | trap '' TERM | while true; do ...; done
//
// $NAME and ${NAME} expand from the environment. A script that uses anything
// else exits with status 99 and says so on stderr, so a missing feature fails
// a test loudly instead of hanging it. Unix runs use the real sh.

// runScriptApp runs the script app when this process was started as one and
// reports that it did. Both TestMain functions call it first.
func runScriptApp() bool {
	if len(os.Args) != 3 || os.Args[1] != "-c" || os.Getenv("PMGO_NAME") == "" {
		return false
	}
	os.Exit(runScript(os.Args[2]))
	return true
}

func runScript(script string) int {
	stmts := splitStatements(script)
	if code, ok := runStatements(stmts); ok {
		return code
	}
	return 0
}

// splitStatements splits on ';' outside single and double quotes.
func splitStatements(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
			cur.WriteRune(r)
		case r == ';' || r == '\n':
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	out = append(out, strings.TrimSpace(cur.String()))
	return out
}

// runStatements returns (exit code, true) when the script must stop.
func runStatements(stmts []string) (int, bool) {
	for i := 0; i < len(stmts); i++ {
		st := stmts[i]
		switch {
		case st == "" || st == "true" || st == ":":
		case strings.HasPrefix(st, "while "):
			// while true; do BODY...; done (no nesting)
			j := i + 1
			if j >= len(stmts) || !strings.HasPrefix(stmts[j], "do") {
				return scriptFail("bad while: " + st)
			}
			body := []string{strings.TrimSpace(strings.TrimPrefix(stmts[j], "do"))}
			j++
			for j < len(stmts) && stmts[j] != "done" {
				body = append(body, stmts[j])
				j++
			}
			if cond := strings.TrimSpace(strings.TrimPrefix(st, "while ")); cond != "true" && cond != ":" {
				return scriptFail("only while true is supported: " + st)
			}
			for {
				if code, stop := runStatements(body); stop {
					return code, true
				}
			}
		default:
			if code, stop := runOne(st); stop {
				return code, true
			}
		}
	}
	return 0, false
}

func scriptFail(msg string) (int, bool) {
	fmt.Fprintln(os.Stderr, "script app: unsupported:", msg)
	return 99, true
}

func runOne(st string) (int, bool) {
	st = strings.TrimPrefix(st, "exec ")
	word, rest, _ := strings.Cut(st, " ")
	rest = strings.TrimSpace(rest)
	switch word {
	case "exit":
		n, _ := strconv.Atoi(expandVars(rest))
		return n, true
	case "sleep":
		f, err := strconv.ParseFloat(expandVars(rest), 64)
		if err != nil {
			return scriptFail(st)
		}
		time.Sleep(time.Duration(f * float64(time.Second)))
	case "echo", "printf":
		out := os.Stdout
		if strings.HasSuffix(rest, ">&2") {
			out, rest = os.Stderr, strings.TrimSpace(strings.TrimSuffix(rest, ">&2"))
		}
		text := unquote(rest)
		if word == "printf" {
			text = strings.NewReplacer(`\n`, "\n", `\t`, "\t").Replace(text)
		} else {
			text += "\n"
		}
		fmt.Fprint(out, expandVars(text))
	case "seq":
		var a, b int
		if _, err := fmt.Sscanf(rest, "%d %d", &a, &b); err != nil {
			return scriptFail(st)
		}
		w := make([]byte, 0, 64*1024)
		for n := a; n <= b; n++ {
			w = strconv.AppendInt(w, int64(n), 10)
			w = append(w, '\n')
		}
		_, _ = os.Stdout.Write(w)
	case "want": // want NAME VALUE: fails unless the environment variable has the value
		f := strings.Fields(rest)
		if len(f) != 2 || os.Getenv(f[0]) != f[1] {
			return 1, true
		}
	case "marker": // marker FILE: creates the file, or fails when it exists already
		p := expandVars(unquote(rest))
		if _, err := os.Stat(p); err == nil {
			return 1, true
		}
		_ = os.WriteFile(p, nil, 0o644)
	case "emit": // emit N: "instI lineK" on stdout and "oopsI lineK" on stderr, K from 0 to N-1
		n, _ := strconv.Atoi(rest)
		id := os.Getenv("PMGO_INSTANCE_ID")
		for k := 0; k < n; k++ {
			fmt.Fprintf(os.Stdout, "inst%s line%d\n", id, k)
			fmt.Fprintf(os.Stderr, "oops%s line%d\n", id, k)
		}
	case "trap":
		if rest != "'' TERM" {
			return scriptFail(st)
		}
		ch := make(chan os.Signal, 8)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM) // Ctrl+Break on Windows
		go func() {
			for range ch {
			}
		}()
	default:
		return scriptFail(st)
	}
	return 0, false
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

func expandVars(s string) string {
	return os.Expand(s, os.Getenv)
}
