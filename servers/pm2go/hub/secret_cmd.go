package hub

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// RunSecretCommand handles "pm2go hub rotate-secret-key". It returns
// handled=false for any other arguments.
func RunSecretCommand(args []string, out io.Writer) (handled bool, err error) {
	if len(args) == 0 || args[0] != "rotate-secret-key" {
		return false, nil
	}
	fs := flag.NewFlagSet("hub rotate-secret-key", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	newFile := fs.String("new-key-file", "", "write the new key to this file (default: replace the key file in use, or <hub home>/secret.key.new when the key comes from "+SecretKeyEnv+")")
	if err := fs.Parse(args[1:]); err != nil {
		return true, err
	}
	if fs.NArg() > 0 {
		return true, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return true, cmdRotateSecretKey(Home(), *newFile, out)
}

// cmdRotateSecretKey re-encrypts the stored secrets with a new random key.
// Order, so a crash never loses the secrets: write the new key to a side file,
// re-encrypt in one transaction, then move the side file into place.
func cmdRotateSecretKey(home, newFile string, out io.Writer) error {
	if err := HubRunning(home); err != nil {
		return fmt.Errorf("stop the hub first: %w", err)
	}
	old, found, err := findSecretKey(home)
	if err != nil {
		return err
	}
	if !found {
		return errNoKey(home)
	}
	st, err := OpenStore(home) // fails with a clear error when the key is wrong
	if err != nil {
		return err
	}
	defer st.Close()

	final := newFile
	replace := false
	switch {
	case final != "":
	case old.file != "":
		final, replace = old.file, true
	default:
		final = filepath.Join(home, SecretKeyFileName+".new")
	}
	side := final
	if replace {
		side = final + ".new"
	}
	key := GenerateSecretKey()
	nk, _ := ParseSecretKey(key)
	f, err := os.OpenFile(side, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("cannot write the new key to %s: %w", side, err)
	}
	_, werr := f.WriteString(key + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(side)
		return werr
	}
	n, err := RotateSecretKey(st.db, old.key, nk)
	if err != nil {
		os.Remove(side)
		return err
	}
	prev := ""
	if replace {
		prev = final + ".previous-" + time.Now().UTC().Format("20060102T150405Z")
		if err := os.Rename(final, prev); err != nil {
			return fmt.Errorf("secrets are encrypted with the new key, which is in %s: move it over %s yourself (%v)", side, final, err)
		}
		if err := os.Rename(side, final); err != nil {
			return fmt.Errorf("secrets are encrypted with the new key, which is in %s: move it over %s yourself (%v)", side, final, err)
		}
	}
	st.Audit(AuditEntry{User: "cli", IP: "local", Action: "secrets.rotate", Detail: fmt.Sprintf("%d settings re-encrypted", n), Success: true})
	fmt.Fprintf(out, "re-encrypted %d stored settings with a new key\nnew key: %s\n", n, final)
	switch {
	case prev != "":
		fmt.Fprintf(out, "old key kept in %s: it still opens backups made before the rotation. Delete it when you no longer need those.\n", prev)
	case old.from == SecretKeyEnv:
		fmt.Fprintf(out, "Set %s to the content of %s and start the hub. Backups made before the rotation need the old key.\n", SecretKeyEnv, final)
	default:
		fmt.Fprintf(out, "Point %s at %s (or replace the old key file with it) and start the hub. Backups made before the rotation need the old key.\n", SecretKeyFileEnv, final)
	}
	return nil
}
