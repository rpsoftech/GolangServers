package hub

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pidFreshFor is how long a hub.pid file counts as "a hub is running". The
// running hub rewrites it every pidRefresh; a clean shutdown removes it.
const (
	pidFreshFor = 90 * time.Second
	pidRefresh  = 30 * time.Second
)

// RestoreOptions control RestoreBackup.
type RestoreOptions struct {
	// Force allows replacing a home directory that already holds hub data. The
	// previous data is kept either way. Force never overrides the check for a
	// running hub.
	Force bool
	Now   func() time.Time
	// renameDir replaces os.Rename in tests.
	renameDir func(oldpath, newpath string) error
}

// RestoreResult reports what RestoreBackup did.
type RestoreResult struct {
	Manifest Manifest
	Previous string // where the previous data went, empty when there was none
}

// HubRunning returns an error when a hub appears to use home: a fresh hub.pid
// file, or a listener on the address in home/config.json.
func HubRunning(home string) error {
	if st, err := os.Stat(filepath.Join(home, "hub.pid")); err == nil && time.Since(st.ModTime()) < pidFreshFor {
		return fmt.Errorf("a hub is running on %s (hub.pid was updated %s ago): stop it first", home, time.Since(st.ModTime()).Round(time.Second))
	}
	b, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		return nil
	}
	var c struct {
		Listen string `json:"listen"`
	}
	if json.Unmarshal(b, &c) != nil || c.Listen == "" {
		return nil
	}
	addr := c.Listen
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		return fmt.Errorf("something listens on %s, the address in %s/config.json: stop the hub first", c.Listen, home)
	}
	return nil
}

// checkIntegrity runs PRAGMA integrity_check on a staged database.
func checkIntegrity(path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.Query(`PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var bad []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		if s != "ok" {
			bad = append(bad, s)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("integrity check failed: %s", strings.Join(bad, "; "))
	}
	return rows.Err()
}

// RestoreBackup restores the archive into home. Order: verify the whole
// archive into a staging directory beside home (nothing in home is touched),
// refuse when a hub runs, refuse to replace existing data without Force, then
// move the old home to <home>.before-restore-<time> and rename the staging
// directory into place. When home itself cannot be renamed (a mount point in a
// container) the old files move into <home>/before-restore-<time> instead.
func RestoreBackup(archive, home string, o RestoreOptions) (RestoreResult, error) {
	var res RestoreResult
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.renameDir == nil {
		o.renameDir = os.Rename
	}
	home = filepath.Clean(home)
	parent := filepath.Dir(home)
	_ = os.MkdirAll(parent, 0o700)
	inside := false
	stage, err := os.MkdirTemp(parent, filepath.Base(home)+".restore-")
	if err != nil { // the parent is not writable (read-only container root): stage inside home
		if err := os.MkdirAll(home, 0o700); err != nil {
			return res, err
		}
		if stage, err = os.MkdirTemp(home, ".restore-"); err != nil {
			return res, err
		}
		inside = true
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(stage)
		}
	}()
	m, err := ReadArchive(archive, stage)
	if err != nil {
		return res, err
	}
	res.Manifest = m
	for name := range m.Schemas {
		if err := checkIntegrity(filepath.Join(stage, name)); err != nil {
			return res, fmt.Errorf("%s in the backup: %w", name, err)
		}
	}
	if err := HubRunning(home); err != nil {
		return res, err
	}
	// The archive holds secrets sealed with the hub key, which is not in the archive:
	// fail now, with a clear message, instead of at the first start of the restored hub.
	if _, ok := m.Schemas["hub.db"]; ok {
		if err := CheckSecretKeyFor(home, filepath.Join(stage, "hub.db")); err != nil {
			return res, fmt.Errorf("cannot restore: %w", err)
		}
	}
	_, statErr := os.Stat(filepath.Join(home, "hub.db"))
	hasData := statErr == nil
	if hasData && !o.Force {
		return res, fmt.Errorf("%s already holds hub data: use --force to replace it (the previous data is kept in %s.before-restore-<time>)", home, home)
	}
	stamp := o.Now().UTC().Format("20060102T150405Z")
	if _, err := os.Stat(home); errors.Is(err, os.ErrNotExist) {
		if err := o.renameDir(stage, home); err != nil {
			return res, err
		}
		keep = true
		return res, nil
	}
	before := home + ".before-restore-" + stamp
	if !inside && o.renameDir(home, before) == nil {
		if err := o.renameDir(stage, home); err != nil {
			if rerr := o.renameDir(before, home); rerr != nil {
				return res, fmt.Errorf("restore failed (%v) and the old data could not be put back: it is in %s", err, before)
			}
			return res, err
		}
		keep = true
		res.Previous = before
		// Keep the archives that were made under the old home.
		if _, err := os.Stat(filepath.Join(before, "backups")); err == nil {
			if err := os.Rename(filepath.Join(before, "backups"), filepath.Join(home, "backups")); err != nil {
				return res, fmt.Errorf("restored, but could not move backups/ back: %w (it is in %s)", err, before)
			}
		}
		// The key file is not in an archive: keep the one of the old home.
		if _, err := os.Stat(filepath.Join(before, SecretKeyFileName)); err == nil {
			if _, err := os.Stat(filepath.Join(home, SecretKeyFileName)); err != nil {
				if err := os.Rename(filepath.Join(before, SecretKeyFileName), filepath.Join(home, SecretKeyFileName)); err != nil {
					return res, fmt.Errorf("restored, but could not move %s back: %w (it is in %s)", SecretKeyFileName, err, before)
				}
			}
		}
		return res, nil
	}
	// home cannot be renamed. Swap file by file, each rename atomic.
	inner := filepath.Join(home, "before-restore-"+stamp)
	if err := os.Mkdir(inner, 0o700); err != nil {
		return res, err
	}
	ents, err := os.ReadDir(home)
	if err != nil {
		return res, err
	}
	for _, e := range ents {
		if n := e.Name(); n == "backups" || n == SecretKeyFileName || n == filepath.Base(inner) || n == filepath.Base(stage) {
			continue
		}
		if err := os.Rename(filepath.Join(home, e.Name()), filepath.Join(inner, e.Name())); err != nil {
			return res, fmt.Errorf("move old data aside: %w (partly moved into %s)", err, inner)
		}
	}
	nents, err := os.ReadDir(stage)
	if err != nil {
		return res, err
	}
	for _, e := range nents {
		if err := moveOrCopy(filepath.Join(stage, e.Name()), filepath.Join(home, e.Name())); err != nil {
			return res, fmt.Errorf("put restored data in place: %w (old data is in %s)", err, inner)
		}
	}
	res.Previous = inner
	return res, nil
}

// moveOrCopy renames src to dst, copying when the rename fails (another file system).
func moveOrCopy(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(t, 0o700)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(t, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(src)
}

// holdHome marks home as used by a running hub (hub.pid, refreshed while the
// hub runs) and returns the function that removes the mark.
func holdHome(home string) func() {
	path := filepath.Join(home, "hub.pid")
	write := func() { _ = os.WriteFile(path, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600) }
	write()
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(pidRefresh)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				write()
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		os.Remove(path)
	}
}
