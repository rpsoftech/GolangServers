package cli

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

// pm2go credential: the passwords of the accounts that apps run as (run_as,
// Windows). The password is typed at a prompt that does not echo, or read
// from standard input; there is no flag or variable that carries it, so it is
// never in a process list, a shell history or a config file.
// See docs/knowledge-base/pm2go-run-as.md.

const credentialUsage = `usage:
  pm2go credential set <account> [--password-stdin]   store the password of the account (elevated shell)
  pm2go credential list                               list the accounts that have a stored password
  pm2go credential verify <account>                   log the account on with its stored password
  pm2go credential rm <account>                       delete the stored password
An account is DOMAIN\user, .\user, user@domain or a local user name, as written in run_as.`

// credEnv is what the credential command touches, so tests can replace it.
type credEnv struct {
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	isTTY    func() bool
	readPass func() ([]byte, error) // reads one password at the terminal without echo

	store  func(account string, password []byte) error
	list   func() ([]string, error)
	verify func(account string) error
	remove func(account string) (bool, error)
}

func realCredEnv() credEnv {
	fd := int(os.Stdin.Fd())
	return credEnv{
		stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr,
		isTTY:    func() bool { return term.IsTerminal(fd) },
		readPass: func() ([]byte, error) { return term.ReadPassword(fd) },
		store:    daemon.StoreCredential, list: daemon.ListCredentials,
		verify: daemon.VerifyCredential, remove: daemon.DeleteCredential,
	}
}

func cmdCredential(args []string) error { return runCredential(args, realCredEnv()) }

func runCredential(args []string, e credEnv) error {
	if len(args) == 0 {
		return errors.New(credentialUsage)
	}
	verb, rest := args[0], args[1:]
	fs := flag.NewFlagSet("credential "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stdin := fs.Bool("password-stdin", false, "read the password from standard input")
	pos, _, err := parseInterspersed(fs, rest)
	if err != nil {
		return err
	}
	needAccount := func() (string, error) {
		if len(pos) != 1 {
			return "", errors.New(credentialUsage)
		}
		return pos[0], nil
	}
	switch verb {
	case "set":
		account, err := needAccount()
		if err != nil {
			return err
		}
		pw, err := readNewPassword(e, account, *stdin)
		if err != nil {
			return err
		}
		defer wipe(pw)
		if err := e.store(account, pw); err != nil {
			return elevateHint(err)
		}
		fmt.Fprintf(e.stdout, "stored the password of %s on this host\n", account)
	case "list":
		if len(pos) != 0 {
			return errors.New(credentialUsage)
		}
		names, err := e.list()
		if err != nil {
			return elevateHint(err)
		}
		if len(names) == 0 {
			fmt.Fprintln(e.stdout, "no stored credentials")
		}
		for _, n := range names {
			fmt.Fprintln(e.stdout, n)
		}
	case "verify":
		account, err := needAccount()
		if err != nil {
			return err
		}
		if err := e.verify(account); err != nil {
			return elevateHint(err)
		}
		fmt.Fprintf(e.stdout, "%s can log on with the stored password\n", account)
	case "rm", "remove", "delete":
		account, err := needAccount()
		if err != nil {
			return err
		}
		had, err := e.remove(account)
		if err != nil {
			return elevateHint(err)
		}
		if !had {
			fmt.Fprintf(e.stdout, "no stored credential for %s\n", account)
			return nil
		}
		fmt.Fprintf(e.stdout, "deleted the stored password of %s\n", account)
	default:
		return fmt.Errorf("unknown credential command %q\n%s", verb, credentialUsage)
	}
	return nil
}

// readNewPassword reads the password to store: from standard input with
// --password-stdin (one line), else twice at the terminal without echo.
func readNewPassword(e credEnv, account string, fromStdin bool) ([]byte, error) {
	if fromStdin {
		line, err := bufio.NewReader(io.LimitReader(e.stdin, 1<<12)).ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		pw := bytes.TrimRight(line, "\r\n")
		if len(pw) == 0 {
			return nil, errors.New("the password on standard input is empty")
		}
		return pw, nil
	}
	if !e.isTTY() {
		return nil, errors.New("no terminal to ask for the password: run this in a terminal, or pipe the password with --password-stdin")
	}
	fmt.Fprintf(e.stderr, "Password of %s: ", account)
	a, err := e.readPass()
	fmt.Fprintln(e.stderr)
	if err != nil {
		return nil, err
	}
	fmt.Fprint(e.stderr, "Again: ")
	b, err := e.readPass()
	fmt.Fprintln(e.stderr)
	if err != nil {
		wipe(a)
		return nil, err
	}
	defer wipe(b)
	if !bytes.Equal(a, b) {
		wipe(a)
		return nil, errors.New("the two passwords differ, nothing stored")
	}
	if len(a) == 0 {
		return nil, errors.New("the password is empty")
	}
	return a, nil
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// elevateHint adds the usual cause of a refused write to the credential directory.
func elevateHint(err error) error {
	if errors.Is(err, os.ErrPermission) || strings.Contains(strings.ToLower(err.Error()), "access is denied") {
		return fmt.Errorf("%w (the credential store is limited to administrators: use an elevated shell)", err)
	}
	return err
}
