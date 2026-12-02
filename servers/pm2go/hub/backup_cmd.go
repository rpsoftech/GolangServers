package hub

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// secretsWarning is printed after every backup and restore.
const secretsWarning = "WARNING: the archive holds secrets (session secret, password hashes, alert channel tokens, agent key hashes). Keep it private (file mode 0600) and store it encrypted. The alert channel secrets inside are encrypted with the hub secret key, which is NOT in the archive: keep a copy of the key (secret.key or PMGO_SECRET_KEY) apart from the backups, a restore needs it."

// splitArgs separates flags and positional arguments so flags may come after
// the file name: "restore FILE --force".
func splitArgs(fs *flag.FlagSet, args []string) (pos []string, err error) {
	for len(args) > 0 {
		if err = fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return pos, nil
}

// RunBackupCommand handles "pm2go hub backup" and "pm2go hub restore". It
// returns handled=false for any other arguments.
func RunBackupCommand(args []string, out io.Writer) (handled bool, err error) {
	if len(args) == 0 || (args[0] != "backup" && args[0] != "restore") {
		return false, nil
	}
	home := Home()
	fs := flag.NewFlagSet("hub "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if args[0] == "backup" {
		dest := fs.String("out", "", "archive file (default <hub home>/backups/pm2go-hub-<time>.tar.gz)")
		noLogs := fs.Bool("no-logs", false, "leave out logs.db (stored process logs)")
		noProf := fs.Bool("no-profiles", false, "leave out profiles/")
		pos, err := splitArgs(fs, args[1:])
		if err != nil {
			return true, err
		}
		if len(pos) > 0 {
			return true, fmt.Errorf("unexpected argument %q", pos[0])
		}
		return true, cmdBackup(home, *dest, *noLogs, *noProf, out)
	}
	force := fs.Bool("force", false, "replace existing hub data (the previous data is kept)")
	pos, err := splitArgs(fs, args[1:])
	if err != nil {
		return true, err
	}
	if len(pos) != 1 {
		return true, errors.New("usage: pm2go hub restore FILE [--force]")
	}
	return true, cmdRestore(home, pos[0], *force, out)
}

func cmdBackup(home, dest string, noLogs, noProf bool, out io.Writer) error {
	start := time.Now()
	def := dest == ""
	if def {
		dest = filepath.Join(home, "backups", "pm2go-hub-"+start.UTC().Format("20060102T150405Z")+"-cli.tar.gz")
	}
	res, err := CreateBackup(home, dest, BackupOptions{NoLogs: noLogs, NoProfiles: noProf})
	if err == nil {
		_, err = ReadArchive(dest, "") // read it back: a backup that does not verify is not a backup
	}
	// Record the run in the hub database (a running hub shares it safely).
	if st, serr := OpenStore(home); serr == nil {
		r := BackupRun{StartedAt: start.UnixMilli(), FinishedAt: time.Now().UnixMilli(), Kind: "cli", Status: "ok", Bytes: res.Bytes, Files: res.Files, Path: dest, SHA256: res.SHA256}
		if err != nil {
			r.Status, r.Error, r.Path = "failed", err.Error(), ""
		}
		if def || err != nil { // custom --out paths may be anywhere: only default ones are served and pruned
			_ = st.RecordBackupRun(r)
		}
		st.Close()
	}
	if err != nil {
		os.Remove(dest)
		return err
	}
	fmt.Fprintf(out, "backup written to %s (%d bytes, %d files, sha256 %s)\n%s\n", dest, res.Bytes, res.Files, res.SHA256, secretsWarning)
	return nil
}

func cmdRestore(home, archive string, force bool, out io.Writer) error {
	res, err := RestoreBackup(archive, home, RestoreOptions{Force: force})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "restored %d files (backup made %s by pm2go %s) into %s\n", len(res.Manifest.Files), res.Manifest.CreatedAt, orDash(res.Manifest.PM2GoVersion), home)
	if res.Previous != "" {
		fmt.Fprintf(out, "previous data kept in %s\n", res.Previous)
	}
	fmt.Fprintln(out, secretsWarning)
	if strings.HasPrefix(archive, home+string(filepath.Separator)) {
		fmt.Fprintln(out, "note: the archive was inside the old data directory; it now lives under the previous data")
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "(unknown version)"
	}
	return s
}
