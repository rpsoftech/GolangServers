package hub

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Backup archive format, see docs/knowledge-base/pm2go-backup.md.
//
// A backup is one .tar.gz. The first entry is MANIFEST.json, followed by the
// files it lists: consistent snapshots of hub.db and logs.db (VACUUM INTO, never
// a copy of a live WAL database), config.json, profiles/ and acme/.

const (
	backupFormatVersion = 1
	manifestName        = "MANIFEST.json"
	maxManifestBytes    = 8 << 20
)

// BackupFile is one file of an archive.
type BackupFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest describes an archive. Restore checks it before it touches anything.
type Manifest struct {
	FormatVersion int            `json:"format_version"`
	CreatedAt     string         `json:"created_at"`
	PM2GoVersion  string         `json:"pm2go_version"`
	Schemas       map[string]int `json:"schemas"` // database file -> highest applied migration version
	Files         []BackupFile   `json:"files"`
}

// BackupOptions selects what goes into an archive.
type BackupOptions struct {
	NoLogs     bool
	NoProfiles bool
	Now        func() time.Time
}

// BackupResult is what CreateBackup reports.
type BackupResult struct {
	Path     string
	Bytes    int64
	Files    int
	SHA256   string // of the archive file
	Manifest Manifest
}

// sqliteFiles are the databases that get a VACUUM INTO snapshot.
var sqliteFiles = []string{"hub.db", "logs.db"}

func sqlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// snapshotDB writes a consistent copy of the SQLite database src to dst with
// VACUUM INTO and returns the highest applied migration version. It works
// while another process writes (WAL readers do not block the writer).
func snapshotDB(src, dst string) (int, error) {
	db, err := sql.Open("sqlite", "file:"+src+"?_pragma=busy_timeout(60000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var ver sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&ver); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	if _, err := db.Exec(`VACUUM INTO ` + sqlQuote(dst)); err != nil {
		return 0, fmt.Errorf("snapshot: %w", err)
	}
	return int(ver.Int64), nil
}

type srcFile struct {
	name string // path inside the archive
	path string // path on disk
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}

// walkRegular lists regular files below dir as archive paths (prefix/rel).
// Symbolic links and other special files are skipped.
func walkRegular(dir, prefix string) ([]srcFile, error) {
	var out []srcFile
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out = append(out, srcFile{name: prefix + "/" + filepath.ToSlash(rel), path: p})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, err
}

// CreateBackup writes an archive of the hub data in home to dest (mode 0600,
// written to a temporary name and renamed). The hub may be running and
// writing. Temporary snapshots live next to dest, not in /tmp, because the
// hardened container has a tiny /tmp.
func CreateBackup(home, dest string, o BackupOptions) (BackupResult, error) {
	var res BackupResult
	if o.Now == nil {
		o.Now = time.Now
	}
	if _, err := os.Stat(filepath.Join(home, "hub.db")); err != nil {
		return res, fmt.Errorf("no hub data in %s: %w", home, err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return res, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".backup-tmp-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)

	m := Manifest{FormatVersion: backupFormatVersion, CreatedAt: o.Now().UTC().Format(time.RFC3339), PM2GoVersion: Version, Schemas: map[string]int{}}
	var srcs []srcFile
	for _, name := range sqliteFiles {
		if name == "logs.db" && o.NoLogs {
			continue
		}
		src := filepath.Join(home, name)
		if _, err := os.Stat(src); err != nil {
			if name == "hub.db" {
				return res, err
			}
			continue
		}
		snap := filepath.Join(tmp, name)
		v, err := snapshotDB(src, snap)
		if err != nil {
			return res, fmt.Errorf("%s: %w", name, err)
		}
		m.Schemas[name] = v
		srcs = append(srcs, srcFile{name: name, path: snap})
	}
	cfg := filepath.Join(home, "config.json")
	if _, err := os.Stat(cfg); err != nil {
		return res, fmt.Errorf("config.json: %w", err)
	}
	srcs = append(srcs, srcFile{name: "config.json", path: cfg})
	if !o.NoProfiles {
		ps, err := walkRegular(filepath.Join(home, "profiles"), "profiles")
		if err != nil {
			return res, err
		}
		srcs = append(srcs, ps...)
	}
	as, err := walkRegular(filepath.Join(home, "acme"), "acme")
	if err != nil {
		return res, err
	}
	srcs = append(srcs, as...)

	// Pass 1: hash. A file that vanished meanwhile (a pruned profile) is left out.
	var kept []srcFile
	for _, s := range srcs {
		n, sum, err := hashFile(s.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return res, err
		}
		m.Files = append(m.Files, BackupFile{Path: s.name, Size: n, SHA256: sum})
		kept = append(kept, s)
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return res, err
	}

	part := dest + ".part"
	out, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return res, err
	}
	ok := false
	defer func() {
		if !ok {
			out.Close()
			os.Remove(part)
		}
	}()
	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(out, h)}
	gz := gzip.NewWriter(cw)
	tw := tar.NewWriter(gz)
	mod := o.Now()
	put := func(name string, size int64, r io.Reader) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, ModTime: mod, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := io.Copy(tw, r)
		return err
	}
	if err := put(manifestName, int64(len(mb)), strings.NewReader(string(mb))); err != nil {
		return res, err
	}
	// Pass 2: copy, checking each file still has the hashed content.
	for i, s := range kept {
		f, err := os.Open(s.path)
		if err != nil {
			return res, err
		}
		fh := sha256.New()
		err = put(s.name, m.Files[i].Size, io.TeeReader(io.LimitReader(f, m.Files[i].Size), fh))
		f.Close()
		if err != nil {
			return res, fmt.Errorf("%s: %w", s.name, err)
		}
		if hex.EncodeToString(fh.Sum(nil)) != m.Files[i].SHA256 {
			return res, fmt.Errorf("%s changed while it was copied", s.name)
		}
	}
	if err := tw.Close(); err != nil {
		return res, err
	}
	if err := gz.Close(); err != nil {
		return res, err
	}
	if err := out.Sync(); err != nil {
		return res, err
	}
	if err := out.Close(); err != nil {
		return res, err
	}
	if err := os.Rename(part, dest); err != nil {
		return res, err
	}
	ok = true
	return BackupResult{Path: dest, Bytes: cw.n, Files: len(m.Files), SHA256: hex.EncodeToString(h.Sum(nil)), Manifest: m}, nil
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// allowedArchivePath reports whether name may appear in an archive. Only the
// known top-level names are accepted, so a crafted archive cannot write
// anywhere else.
func allowedArchivePath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "\x00") {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	switch name {
	case "hub.db", "logs.db", "config.json":
		return true
	}
	return strings.HasPrefix(name, "profiles/") || strings.HasPrefix(name, "acme/")
}

// maxSchema is the newest migration version this binary knows for a database.
func maxSchema(list []migration) int {
	v := 0
	for _, m := range list {
		v = max(v, m.version)
	}
	return v
}

// CheckManifest validates a parsed manifest without reading any file.
func CheckManifest(m Manifest) error {
	if m.FormatVersion != backupFormatVersion {
		return fmt.Errorf("unsupported backup format version %d (this binary reads version %d)", m.FormatVersion, backupFormatVersion)
	}
	seen := map[string]bool{}
	for _, f := range m.Files {
		if !allowedArchivePath(f.Path) {
			return fmt.Errorf("manifest lists an unexpected path %q", f.Path)
		}
		if seen[f.Path] {
			return fmt.Errorf("manifest lists %q twice", f.Path)
		}
		if f.Size < 0 || len(f.SHA256) != 64 {
			return fmt.Errorf("manifest entry for %q is malformed", f.Path)
		}
		seen[f.Path] = true
	}
	for _, need := range []string{"hub.db", "config.json"} {
		if !seen[need] {
			return fmt.Errorf("manifest does not list %s", need)
		}
	}
	limits := map[string]int{"hub.db": maxSchema(migrations), "logs.db": maxSchema(logMigrations)}
	for name, v := range m.Schemas {
		lim, known := limits[name]
		if !known {
			return fmt.Errorf("manifest has a schema version for unknown database %q", name)
		}
		if v > lim {
			return fmt.Errorf("%s in the backup has schema version %d, newer than this binary supports (%d): use a newer pm2go", name, v, lim)
		}
	}
	return nil
}

// ReadArchive reads and fully verifies an archive: manifest first, format and
// schema versions, every listed file present with the listed size and sha256,
// nothing extra, and a valid gzip checksum. When stage is not empty the files
// are written below it (directories 0700, files 0600). Nothing outside stage
// is touched.
func ReadArchive(path, stage string) (Manifest, error) {
	var m Manifest
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return m, fmt.Errorf("not a gzip archive: %w", err)
	}
	tr := tar.NewReader(gz)
	hd, err := tr.Next()
	if err != nil {
		return m, fmt.Errorf("read archive: %w", err)
	}
	if hd.Name != manifestName {
		return m, fmt.Errorf("first entry is %q, want %s", hd.Name, manifestName)
	}
	if hd.Size > maxManifestBytes {
		return m, errors.New("manifest is too large")
	}
	mb, err := io.ReadAll(io.LimitReader(tr, maxManifestBytes))
	if err != nil {
		return m, fmt.Errorf("read manifest: %w", err)
	}
	if err := json.Unmarshal(mb, &m); err != nil {
		return m, fmt.Errorf("manifest: %w", err)
	}
	if err := CheckManifest(m); err != nil {
		return m, err
	}
	want := map[string]BackupFile{}
	for _, bf := range m.Files {
		want[bf.Path] = bf
	}
	got := map[string]bool{}
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return m, fmt.Errorf("read archive: %w", err)
		}
		bf, ok := want[hd.Name]
		if !ok || hd.Typeflag != tar.TypeReg {
			return m, fmt.Errorf("archive has an entry that is not in the manifest: %q", hd.Name)
		}
		if got[hd.Name] {
			return m, fmt.Errorf("archive has %q twice", hd.Name)
		}
		got[hd.Name] = true
		if hd.Size != bf.Size {
			return m, fmt.Errorf("%s: size %d differs from the manifest (%d)", hd.Name, hd.Size, bf.Size)
		}
		var w io.Writer = io.Discard
		var dst *os.File
		if stage != "" {
			p := filepath.Join(stage, filepath.FromSlash(hd.Name))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return m, err
			}
			if dst, err = os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
				return m, err
			}
			w = dst
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(w, h), io.LimitReader(tr, bf.Size))
		if dst != nil {
			if cerr := dst.Close(); err == nil {
				err = cerr
			}
		}
		if err != nil {
			return m, fmt.Errorf("%s: %w", hd.Name, err)
		}
		if hex.EncodeToString(h.Sum(nil)) != bf.SHA256 {
			return m, fmt.Errorf("%s: checksum does not match the manifest (the archive is damaged or was changed)", hd.Name)
		}
	}
	// Reading to the end also checks the gzip CRC.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return m, fmt.Errorf("archive is damaged: %w", err)
	}
	for _, bf := range m.Files {
		if !got[bf.Path] {
			return m, fmt.Errorf("file %s is listed in the manifest but missing from the archive", bf.Path)
		}
	}
	return m, nil
}
