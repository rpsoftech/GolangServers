package common

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// commandOnPath puts a runnable file called name first in PATH and returns its
// directory. The file is a copy of the test binary, so the test needs no
// external tool (sh and sleep are missing on Windows without Git Bash).
func commandOnPath(t *testing.T, name string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Skipf("no test binary to copy: %v", err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Skipf("cannot read test binary: %v", err)
	}
	dir := t.TempDir()
	file := name
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, file), data, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}
