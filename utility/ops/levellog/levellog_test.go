package levellog

import (
	"bytes"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const childEnv = "LEVELLOG_TEST_CHILD"

// TestMain writes one line of each kind when the test starts itself again, so
// the real stdout and stderr of a process can be checked.
func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "" {
		os.Exit(m.Run())
	}
	Setup()
	Debugf("line %d", 1)
	Infof("line %d", 2)
	log.Printf("line %d", 3)
	Warnf("line %d", 4)
	Errorf("line %d", 5)
	Fatalf("line %d", 6)
}

func TestOnlyErrorsGoToStderr(t *testing.T) {
	cases := []struct {
		level, stdout, stderr string
	}{
		{"", "INFO 2,INFO 3,WARN 4", "ERROR 5,ERROR 6"},
		{"debug", "DEBUG 1,INFO 2,INFO 3,WARN 4", "ERROR 5,ERROR 6"},
		{"WARN", "WARN 4", "ERROR 5,ERROR 6"},
		{"error", "", "ERROR 5,ERROR 6"},
	}
	for _, tc := range cases {
		t.Run("level "+tc.level, func(t *testing.T) {
			stdout, stderr := runChild(t, tc.level)
			if got := lines(stdout); got != tc.stdout {
				t.Errorf("stdout has %q, want %q", got, tc.stdout)
			}
			if got := lines(stderr); got != tc.stderr {
				t.Errorf("stderr has %q, want %q", got, tc.stderr)
			}
		})
	}
}

func TestWrongLevelIsReportedAndCountsAsInfo(t *testing.T) {
	stdout, _ := runChild(t, "loud")
	if !strings.Contains(stdout, "level=WARN") || !strings.Contains(stdout, LevelEnv+" must be") {
		t.Errorf("no warning about the level:\n%s", stdout)
	}
	if strings.Contains(stdout, "DEBUG") || !strings.Contains(stdout, `msg="line 2"`) {
		t.Errorf("the level is not info:\n%s", stdout)
	}
}

func runChild(t *testing.T, level string) (stdout, stderr string) {
	t.Helper()
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), childEnv+"=1", LevelEnv+"="+level)
	var out, errOut bytes.Buffer
	child.Stdout, child.Stderr = &out, &errOut
	if err := child.Run(); child.ProcessState == nil || child.ProcessState.ExitCode() != 1 {
		t.Fatalf("the child ended with %v, want exit code 1", err)
	}
	return out.String(), errOut.String()
}

// lines turns the output into "LEVEL number" entries.
func lines(output string) string {
	var found []string
	for line := range strings.Lines(output) {
		_, rest, _ := strings.Cut(line, "level=")
		level, message, _ := strings.Cut(rest, " ")
		found = append(found, level+" "+strings.Trim(strings.TrimPrefix(message, `msg="line `), "\"\r\n"))
	}
	return strings.Join(found, ",")
}

// A line break in a value from outside must not start a new log line.
func TestLineBreakStaysInOneLine(t *testing.T) {
	var out bytes.Buffer
	New(&out, &out, slog.LevelInfo).Info("a\nlevel=ERROR b")
	if strings.Count(out.String(), "\n") != 1 {
		t.Errorf("got more than one line:\n%s", out.String())
	}
}

func TestAttributesKeepTheSplit(t *testing.T) {
	var out, errOut bytes.Buffer
	logger := New(&out, &errOut, slog.LevelInfo).With("a", 1).WithGroup("g")
	logger.Info("one", "b", 2)
	logger.Error("two", "b", 2)
	if !strings.Contains(out.String(), "a=1 g.b=2") || strings.Contains(out.String(), "two") {
		t.Errorf("stdout: %s", out.String())
	}
	if !strings.Contains(errOut.String(), "a=1 g.b=2") || strings.Contains(errOut.String(), "one") {
		t.Errorf("stderr: %s", errOut.String())
	}
}
