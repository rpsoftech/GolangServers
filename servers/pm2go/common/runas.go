package common

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// MaxRunAs is the longest run_as accepted.
const MaxRunAs = 256

// maxAccountUser is the longest user part: 104 is the Windows limit for a
// domain account (20 for a local one, which the system itself enforces).
const maxAccountUser = 104

// Account is the Windows account named by run_as. A password is never part of
// it: passwords live in the credential store of the host (daemon/runas.go).
type Account struct {
	Domain string // "." for the local machine, a domain name, or "" for a user principal name
	User   string // the user name, or the whole name@domain for a user principal name
}

// ParseAccount reads a run_as value: `DOMAIN\user`, `.\user`, `user@domain`
// or a bare `user` (a local account). It checks the shape only; whether the
// account exists is for the logon to say.
func ParseAccount(s string) (Account, error) {
	switch {
	case s == "" || strings.TrimSpace(s) == "":
		return Account{}, errors.New("must not be blank")
	case strings.TrimSpace(s) != s:
		return Account{}, errors.New("must not start or end with a blank")
	case len(s) > MaxRunAs:
		return Account{}, fmt.Errorf("is longer than %d characters", MaxRunAs)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return Account{}, errors.New("must not contain control characters")
		}
	}
	hint := func(r string) error {
		return fmt.Errorf("%s (run_as is an account name only; the password is stored with `pm2go credential set`)", r)
	}
	if strings.Contains(s, ":") {
		return Account{}, hint(`must not contain ":"`)
	}
	var a Account
	switch {
	case strings.Contains(s, `\`):
		d, u, _ := strings.Cut(s, `\`)
		if strings.Contains(u, `\`) {
			return Account{}, errors.New(`has more than one "\"`)
		}
		a = Account{Domain: d, User: u}
		if d == "" || u == "" {
			return Account{}, errors.New(`must be DOMAIN\user, .\user, user@domain or a local user name`)
		}
		switch strings.ToUpper(d) {
		case "NT AUTHORITY", "NT SERVICE":
			return Account{}, errors.New("cannot be a built-in service account: it has no password")
		}
		if strings.ContainsAny(d, `/[]|=,+*?<>"@ `) {
			return Account{}, fmt.Errorf("has an invalid domain %q", d)
		}
	case strings.Contains(s, "@"):
		u, d, _ := strings.Cut(s, "@")
		if u == "" || d == "" || strings.Contains(d, "@") || strings.ContainsAny(s, `/[]|=,+*?<>" `) {
			return Account{}, errors.New(`must be DOMAIN\user, .\user, user@domain or a local user name`)
		}
		return Account{User: s}, nil
	default:
		a = Account{Domain: ".", User: s}
	}
	if len(a.User) > maxAccountUser {
		return Account{}, fmt.Errorf("has a user name longer than %d characters", maxAccountUser)
	}
	if strings.ContainsAny(a.User, `/\[]|=,+*?<>"@`) || strings.HasSuffix(a.User, ".") {
		return Account{}, fmt.Errorf("has an invalid user name %q", a.User)
	}
	return a, nil
}

// String is the account as written in run_as.
func (a Account) String() string {
	if a.Domain == "" {
		return a.User
	}
	return a.Domain + `\` + a.User
}

// Key is the lower case form the credential store files an account under.
func (a Account) Key() string { return strings.ToLower(a.String()) }

// checkRunAs validates run_as on every OS: the hub validates configs for
// agents on any system. Where the daemon runs decides if it can be used.
var checkRunAs = eachApp(func(a AppConfig) []Problem {
	if a.RunAs == "" {
		return nil
	}
	if _, err := ParseAccount(a.RunAs); err != nil {
		return bad("run_as", "%v", err)
	}
	switch {
	case a.UID != "" || a.GID != "":
		return bad("run_as", "cannot be combined with uid or gid (uid and gid are Linux, run_as is Windows)")
	case a.IsMonitor():
		return bad("run_as", "is not used with monitor_only or monitor_service (pm2go never starts that process)")
	}
	return nil
})

func init() { RegisterValidator(checkRunAs) }
