package whatsapp_interfaces

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &out
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// A failed save used to end the process, which took every number offline.
func TestSaveToAPathThatCannotBeWrittenKeepsRunning(t *testing.T) {
	out := captureLog(t)
	sc := newTestConfig(t)
	good := sc.GetConfigPath()

	sc.SetConfigPath(filepath.Join(t.TempDir(), "missing", "server.config.json"))
	sc.SetJID("existing", "jid-after-failure")
	sc.Save()
	if !strings.Contains(out.String(), "save failed") {
		t.Errorf("log = %q, want the failed save", out.String())
	}

	// The value is still in memory, so the next save writes it.
	sc.SetConfigPath(good).Save()
	if got := readSaved(t, good)["JID"]["existing"]; got != "jid-after-failure" {
		t.Errorf("saved JID = %q, want jid-after-failure", got)
	}
}

// When the new file cannot take the place of the old one, no temporary file
// with tokens in it may stay behind.
func TestFailedSaveLeavesNoTemporaryFile(t *testing.T) {
	out := captureLog(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.config.json")
	if err := os.MkdirAll(filepath.Join(path, "not-empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	sc := newTestConfig(t)
	sc.SetConfigPath(path).Save()
	if !strings.Contains(out.String(), "save failed") {
		t.Errorf("log = %q, want the failed save", out.String())
	}
	if names := dirNames(t, dir); len(names) != 1 {
		t.Errorf("files after the save = %v, want only the config path", names)
	}
}

func TestSaveKeepsModeAndLeavesOneFile(t *testing.T) {
	sc := newTestConfig(t)
	path := filepath.Join(t.TempDir(), "server.config.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	sc.SetConfigPath(path).Save()
	readSaved(t, path)
	if names := dirNames(t, filepath.Dir(path)); len(names) != 1 {
		t.Errorf("files after the save = %v, want only the config file", names)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}

// The file holds the API tokens, so other users must not read a new one.
func TestSaveCreatesAPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file modes on Windows")
	}
	sc := newTestConfig(t)
	path := filepath.Join(t.TempDir(), "server.config.json")
	sc.SetConfigPath(path).Save()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestSaveWritesThroughALink(t *testing.T) {
	sc := newTestConfig(t)
	target := sc.GetConfigPath()
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	sc.SetJID("existing", "through-link")
	sc.SetConfigPath(link).Save()
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced (%v, %v)", info, err)
	}
	if got := readSaved(t, target)["JID"]["existing"]; got != "through-link" {
		t.Errorf("saved JID = %q, want through-link", got)
	}
}

// A service may own the config file but not its folder.
func TestSaveInAFolderWithoutWriteAccess(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("folder permissions do not apply")
	}
	sc := newTestConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.config.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	sc.SetConfigPath(path).Save()
	readSaved(t, path)
}
