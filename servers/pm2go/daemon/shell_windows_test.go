//go:build windows

package daemon

import (
	"os"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// shell is an app that runs script with the script app (scriptapp_test.go):
// this test binary started again, so no sh is needed.
func shell(t *testing.T, name, script string) common.AppConfig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return common.AppConfig{Name: name, Script: exe, Args: []string{"-c", script}, Cwd: t.TempDir()}
}

// prepareForTest makes the graceful stop send Ctrl+Break through the test
// binary (see useTestCtrlBreak).
func prepareForTest(t *testing.T) { useTestCtrlBreak(t) }

// stopForTest ends every app of m and closes its log files: an open log keeps
// t.TempDir from being removed on Windows.
func stopForTest(m *Manager) {
	m.StopAll()
	_, _ = m.Delete("all")
	// A killed child lets go of its log files a moment later. Wait for that
	// here, so the removal of the test directory afterwards does not fail.
	end := time.Now().Add(30 * time.Second)
	for time.Now().Before(end) {
		if os.RemoveAll(common.LogsDir()) == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// chatty is the script app's version of the same loop: `emit 25` prints 25
// lines on stdout and 25 on stderr, tagged with the instance.
var chatty = `emit 25`

// markerScript creates marker-<instance> and stays up; a second run finds the
// marker and exits with status 1.
var markerScript = `marker marker-$PMGO_INSTANCE_ID; sleep 30`
