package common

import "strings"

// AnyUserSession is the user_session value that accepts whoever is logged in.
const AnyUserSession = "*"

// checkUserSession validates user_session on every OS, like checkRunAs: the
// hub validates configs for agents on any system.
var checkUserSession = eachApp(func(a AppConfig) []Problem {
	if a.UserSession == "" {
		return nil
	}
	if strings.Contains(a.UserSession, ":") {
		return bad("user_session", `must not contain ":" (it is an account name only, no password is needed)`)
	}
	if a.UserSession != AnyUserSession {
		if _, err := ParseAccount(a.UserSession); err != nil {
			return bad("user_session", `%v (or "*" for any logged-in user)`, err)
		}
	}
	switch {
	case a.RunAs != "":
		return bad("user_session", "cannot be combined with run_as (the app runs as the logged-in user)")
	case a.UID != "" || a.GID != "":
		return bad("user_session", "cannot be combined with uid or gid (uid and gid are Linux, user_session is Windows)")
	case a.IsMonitor():
		return bad("user_session", "is not used with monitor_only or monitor_service (pm2go never starts that process)")
	}
	return nil
})

func init() { RegisterValidator(checkUserSession) }
