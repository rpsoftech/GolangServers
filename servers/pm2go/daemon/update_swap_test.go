package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The swap by rename is what a Windows host uses (a running exe cannot be
// overwritten). It uses only rename and remove, so every OS runs these tests.

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func content(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestNewBinaryPathEndsInExeOnWindows(t *testing.T) {
	if got := newBinaryPath(`C:\p\pm2go.exe`, true); got != `C:\p\pm2go.exe.new.exe` {
		t.Fatalf("windows: %s", got)
	}
	if got := newBinaryPath("/u/pm2go", false); got != "/u/pm2go.new" {
		t.Fatalf("other: %s", got)
	}
}

func TestSwapByRenameKeepsPreviousAndInstallsNew(t *testing.T) {
	d := t.TempDir()
	exe, next, prev := filepath.Join(d, "pm2go.exe"), filepath.Join(d, "pm2go.exe.new.exe"), filepath.Join(d, "pm2go.exe.prev")
	writeFiles(t, d, map[string]string{"pm2go.exe": "old", "pm2go.exe.new.exe": "new", "pm2go.exe.prev": "older", "pm2go.exe.old": "stale"})
	if err := swapByRename(exe, next, prev); err != nil {
		t.Fatal(err)
	}
	if content(t, exe) != "new" || content(t, prev) != "old" {
		t.Fatalf("exe=%q prev=%q", content(t, exe), content(t, prev))
	}
	if exists(next) || exists(staleOldPath(exe)) {
		t.Fatal("staged or stale file left behind")
	}
}

func TestSwapByRenamePutsTheOldBinaryBackOnFailure(t *testing.T) {
	d := t.TempDir()
	exe, prev := filepath.Join(d, "pm2go.exe"), filepath.Join(d, "pm2go.exe.prev")
	writeFiles(t, d, map[string]string{"pm2go.exe": "old"})
	err := swapByRename(exe, filepath.Join(d, "missing"), prev) // the staged file is gone
	if err == nil || !strings.Contains(err.Error(), "install the new binary") {
		t.Fatalf("err = %v", err)
	}
	if content(t, exe) != "old" || exists(prev) {
		t.Fatalf("old binary not restored: exe=%q prev exists=%v", content(t, exe), exists(prev))
	}
	// Nothing to move: the error says the old binary could not be kept.
	if err := swapByRename(filepath.Join(d, "none.exe"), exe, prev); err == nil || !strings.Contains(err.Error(), "keep the old binary") {
		t.Fatalf("err = %v", err)
	}
	if content(t, exe) != "old" {
		t.Fatal("staged file was touched")
	}
}

func TestRestoreByRenameReplacesTheCurrentBinary(t *testing.T) {
	d := t.TempDir()
	exe, prev := filepath.Join(d, "pm2go.exe"), filepath.Join(d, "pm2go.exe.prev")
	writeFiles(t, d, map[string]string{"pm2go.exe": "bad", "pm2go.exe.prev": "good"})
	if err := restoreByRename(exe, prev); err != nil {
		t.Fatal(err)
	}
	if content(t, exe) != "good" || exists(prev) {
		t.Fatalf("exe=%q prev exists=%v", content(t, exe), exists(prev))
	}
	// Without a previous binary the current one stays.
	writeFiles(t, d, map[string]string{"pm2go.exe": "keep"})
	if err := restoreByRename(exe, prev); err == nil {
		t.Fatal("restored from nothing")
	}
	if content(t, exe) != "keep" {
		t.Fatalf("current binary lost: %q", content(t, exe))
	}
}
