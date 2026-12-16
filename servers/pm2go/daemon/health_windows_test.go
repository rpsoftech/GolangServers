//go:build windows

package daemon

import "testing"

// checkProcessesGone has nothing to look for on Windows: there is no pgrep. The
// test still proves that Stop and StopAll do not block behind a hanging check.
func checkProcessesGone(t *testing.T) { t.Helper() }
