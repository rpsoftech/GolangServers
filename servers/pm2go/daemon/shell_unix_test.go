//go:build !windows

package daemon

import (
	"os"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// shell is an app that runs script with the real sh. With PMGO_TEST_SCRIPTAPP=1
// it runs the script app instead, the helper the Windows tests use, so its
// subset of sh can be checked on a Unix machine.
func shell(t *testing.T, name, script string) common.AppConfig {
	t.Helper()
	if os.Getenv("PMGO_TEST_SCRIPTAPP") != "" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		return common.AppConfig{Name: name, Script: exe, Args: []string{"-c", script}, Cwd: t.TempDir()}
	}
	return common.AppConfig{Name: name, Script: "sh", Args: []string{"-c", script}, Cwd: t.TempDir()}
}

// prepareForTest sets up what a manager needs in a test. Nothing on Unix.
func prepareForTest(t *testing.T) {}

// stopForTest ends every app of m at the end of a test.
func stopForTest(m *Manager) { m.StopAll() }

// chatty prints 25 lines on stdout and 25 on stderr, tagged with the instance.
var chatty = func() string {
	if os.Getenv("PMGO_TEST_SCRIPTAPP") != "" {
		return `emit 25`
	}
	return `i=0; while [ $i -lt 25 ]; do echo "inst$PMGO_INSTANCE_ID line$i"; echo "oops$PMGO_INSTANCE_ID line$i" >&2; i=$((i+1)); done`
}()

// markerScript creates marker-<instance> and stays up; a second run finds the
// marker and exits with status 1.
var markerScript = func() string {
	if os.Getenv("PMGO_TEST_SCRIPTAPP") != "" {
		return `marker marker-$PMGO_INSTANCE_ID; sleep 30`
	}
	return `m="marker-$PMGO_INSTANCE_ID"; if [ -f "$m" ]; then exit 1; fi; touch "$m"; sleep 30`
}()
