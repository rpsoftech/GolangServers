package hub

import (
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// The JavaScript unit tests live in hub/uitest (node --test) and must never
// ship in the binary or be served.
func TestUITestFilesAreNotEmbeddedOrServed(t *testing.T) {
	_ = fs.WalkDir(uiFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.Contains(p, ".test.") || strings.Contains(p, "uitest")) {
			t.Errorf("%s is embedded in the binary", p)
		}
		return nil
	})
	srv, _, _ := newAPI(t)
	for _, p := range []string{"/uitest/env.js", "/uitest/core.test.js", "/core.test.js", "/ui/core.js"} {
		r, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, r.StatusCode)
		}
	}
}

// Every embedded script must parse. Skipped where Node is not installed; CI installs it.
func TestUIScriptsParse(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: the scripts are syntax checked by `node --check` when it is")
	}
	files, err := fs.Glob(uiFS, "ui/*.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("no embedded scripts (%v)", err)
	}
	dir := t.TempDir()
	for _, f := range files {
		b, err := fs.ReadFile(uiFS, f)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, path.Base(f))
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", p).CombinedOutput(); err != nil {
			t.Errorf("%s does not parse: %v\n%s", f, err, out)
		}
	}
}
