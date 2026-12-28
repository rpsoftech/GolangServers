package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"runtime"
	"strconv"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// credential is the resolved identity a child runs as (uid and gid options).
type credential struct {
	uid, gid uint32
	groups   []uint32 // supplementary groups
	user     string   // user name when known; "" when only the gid is set or the uid has no entry
	home     string
	label    string // shown on the dashboard, for example "deploy:staff"

	// run_as on Windows (runas.go): the account, and the environment names the
	// app sets itself, which the account's own values must not replace.
	winAccount string
	session    string // user_session (session.go): the logged-in user, or "*"
	explicit   map[string]bool
}

// Seams of the credential layer. Tests replace them with fakes; the Linux
// build applies the credential with syscall.Credential (cred_linux.go) and
// other platforms refuse (cred_other.go).
// credSupported is false where a child cannot start as another user; tests
// override it to exercise the logic with a fake credential layer.
var credSupported = credPlatform

var (
	credEuid      = os.Geteuid
	credLookup    = user.Lookup
	credLookupID  = user.LookupId
	credGroup     = user.LookupGroup
	credGroupID   = user.LookupGroupId
	credGroupList = func(u *user.User) ([]string, error) { return u.GroupIds() }
	chownPath     = os.Chown
)

func isNumber(s string) (uint32, bool) {
	n, err := strconv.ParseUint(s, 10, 32)
	return uint32(n), err == nil
}

// resolveCred turns the uid and gid options into a credential. It returns nil
// when neither is set. Every failure is an error for the caller: running as
// another user is never silently ignored.
func resolveCred(cfg common.AppConfig) (*credential, error) {
	if cfg.RunAs != "" {
		return resolveRunAs(cfg)
	}
	if cfg.UserSession != "" {
		return resolveUserSession(cfg)
	}
	uidS, gidS := string(cfg.UID), string(cfg.GID)
	if uidS == "" && gidS == "" {
		return nil, nil
	}
	if !credSupported {
		return nil, errors.New("uid and gid are only supported on Linux")
	}
	if credEuid() != 0 {
		return nil, errors.New("uid and gid need a daemon running as root")
	}
	c := &credential{}
	var u *user.User
	switch {
	case uidS == "":
		c.uid = uint32(credEuid())
	default:
		if n, ok := isNumber(uidS); ok {
			c.uid = n
			if lu, err := credLookupID(uidS); err == nil {
				u = lu // may be missing from the user database: a numeric uid still works
			}
		} else {
			lu, err := credLookup(uidS)
			if err != nil {
				return nil, fmt.Errorf("uid %q: %w", uidS, err)
			}
			n, err := strconv.ParseUint(lu.Uid, 10, 32)
			if err != nil {
				return nil, fmt.Errorf("uid %q: unusable user id %q", uidS, lu.Uid)
			}
			c.uid, u = uint32(n), lu
		}
	}
	gidName := ""
	switch {
	case gidS != "":
		if n, ok := isNumber(gidS); ok {
			c.gid = n
			if g, err := credGroupID(gidS); err == nil {
				gidName = g.Name
			}
		} else {
			g, err := credGroup(gidS)
			if err != nil {
				return nil, fmt.Errorf("gid %q: %w", gidS, err)
			}
			n, err := strconv.ParseUint(g.Gid, 10, 32)
			if err != nil {
				return nil, fmt.Errorf("gid %q: unusable group id %q", gidS, g.Gid)
			}
			c.gid, gidName = uint32(n), g.Name
		}
	case u != nil:
		n, err := strconv.ParseUint(u.Gid, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("uid %q: unusable primary group %q", uidS, u.Gid)
		}
		c.gid = uint32(n)
	default: // numeric uid without a user entry and no gid: use the same number
		c.gid = c.uid
	}
	if u != nil {
		c.user, c.home = u.Username, u.HomeDir
		if ids, err := credGroupList(u); err == nil {
			for _, s := range ids {
				if n, ok := isNumber(s); ok {
					c.groups = append(c.groups, n)
				}
			}
		}
	}
	if gidS != "" || len(c.groups) == 0 {
		c.groups = appendUnique(c.groups, c.gid)
	}
	name := c.user
	if name == "" {
		if uidS != "" {
			name = strconv.FormatUint(uint64(c.uid), 10)
		} else {
			name = "(daemon user)"
		}
	}
	c.label = name
	if gidS != "" {
		if gidName == "" {
			gidName = strconv.FormatUint(uint64(c.gid), 10)
		}
		c.label += ":" + gidName
	}
	return c, nil
}

func appendUnique(l []uint32, v uint32) []uint32 {
	for _, x := range l {
		if x == v {
			return l
		}
	}
	return append(l, v)
}

// windows reports a run_as or user_session credential.
func (c *credential) windows() bool { return c != nil && (c.winAccount != "" || c.session != "") }

// env returns the HOME, USER and LOGNAME of the user for keys not in set.
func (c *credential) env(set map[string]bool) []string {
	if c.windows() { // the account's variables are merged when the token is applied
		for k := range set {
			c.explicit[k] = true
		}
		return nil
	}
	if c == nil || c.user == "" {
		return nil
	}
	var out []string
	for _, kv := range [][2]string{{"HOME", c.home}, {"USER", c.user}, {"LOGNAME", c.user}} {
		if kv[1] != "" && !set[kv[0]] {
			out = append(out, kv[0]+"="+kv[1])
		}
	}
	return out
}

// chown gives the files the daemon created for the child to its user and group.
func (c *credential) chown(paths ...string) error {
	if c == nil || c.windows() { // a Windows child writes through the handles it inherits
		return nil
	}
	for _, p := range paths {
		if err := chownPath(p, int(c.uid), int(c.gid)); err != nil {
			return fmt.Errorf("give %s to %s: %w", p, c.label, err)
		}
	}
	return nil
}

// runAsGOOS is the system run_as is resolved for; tests change it.
var runAsGOOS = runtime.GOOS

// resolveRunAs turns run_as into a credential. The password is not read here:
// it is opened when the child starts (applyCred).
func resolveRunAs(cfg common.AppConfig) (*credential, error) {
	if runAsGOOS != "windows" {
		return nil, errRunAsPlatform
	}
	a, err := parseRunAs(cfg.RunAs)
	if err != nil {
		return nil, err
	}
	c := &credential{winAccount: a.String(), label: a.String(), explicit: map[string]bool{}}
	for k := range cfg.Env {
		c.explicit[k] = true
	}
	return c, nil
}
