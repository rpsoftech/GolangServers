package daemon

import (
	"errors"
	"fmt"
	"os"
)

// Binary swap by rename. A running pm2go.exe cannot be overwritten or deleted,
// but it can be renamed, so the swap moves the running file out of the way
// first. The functions use only os.Rename and os.Remove, so every OS can run
// (and test) them; Windows is the one that needs them.

// ErrServiceRestart is returned by execSelf when the process runs as a Windows
// service: the daemon has shut down cleanly (applications keep running) and
// ends with an error exit code, so that the Service Control Manager starts the
// binary at the install path again after its restart delay.
var ErrServiceRestart = errors.New("restart requested: exit so the service manager starts the new binary")

// newBinaryPath is where a downloaded binary is staged. On Windows the staged
// file must end in .exe: that is what the self-test runs.
func newBinaryPath(exe string, windows bool) string {
	if windows {
		return exe + ".new.exe"
	}
	return exe + ".new"
}

// staleOldPath holds the file that was running before a swap on Windows. It
// can only be deleted once that process is gone.
func staleOldPath(exe string) string { return exe + ".old" }

// swapByRename keeps the current binary as prev and puts next in its place.
// Every step that fails puts the earlier ones back, so a failure leaves exe in
// place and runnable.
func swapByRename(exe, next, prev string) error {
	_ = os.Remove(staleOldPath(exe)) // left by an earlier swap, its process is gone by now
	_ = os.Remove(prev)
	if err := os.Rename(exe, prev); err != nil {
		return fmt.Errorf("keep the old binary: %w", err)
	}
	if err := os.Rename(next, exe); err != nil {
		if rerr := os.Rename(prev, exe); rerr != nil {
			return fmt.Errorf("install the new binary: %w (and the old one could not be put back: %v)", err, rerr)
		}
		return fmt.Errorf("install the new binary: %w", err)
	}
	return nil
}

// restoreByRename moves prev over exe. exe, if it is the running file, is
// renamed aside (it cannot be replaced), then prev takes its name.
func restoreByRename(exe, prev string) error {
	old := staleOldPath(exe)
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(prev, exe); err != nil {
		if rerr := os.Rename(old, exe); rerr != nil && !os.IsNotExist(rerr) {
			return fmt.Errorf("%w (and the current binary could not be put back: %v)", err, rerr)
		}
		return err
	}
	_ = os.Remove(old) // fails while the old image still runs; the next swap removes it
	return nil
}
