package daemon

import (
	"errors"
	"fmt"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Run an app on the desktop of a logged-in Windows user (user_session). The
// pm2go service runs in session 0, which has no desktop, so a script that
// drives a desktop program (MetaTrader 5, Excel, a browser) cannot reach it
// from there. The Win32 side is in session_windows.go. See
// docs/knowledge-base/pm2go-user-session.md.

// errNoUserSession means that the user is not logged in now. It is not a
// failure of the app: the supervise loop waits for the login.
var errNoUserSession = errors.New("not logged in")

var errSessionPlatform = errors.New("user_session is only supported on Windows")

// sessionPoll is how often a waiting app looks for the login. Tests shorten it.
var sessionPoll = 5 * time.Second

// sessionRestartDelay is the least wait before a restart of an app with
// user_session. A log-off ends the app some seconds before the session is
// gone; restarts without a delay would use up max_restarts in that time.
const sessionRestartDelay = 3 * time.Second

// resolveUserSession turns user_session into a credential. The session is
// looked up when the child starts (applyCred).
func resolveUserSession(cfg common.AppConfig) (*credential, error) {
	if runAsGOOS != "windows" {
		return nil, errSessionPlatform
	}
	if cfg.UserSession != common.AnyUserSession {
		if _, err := common.ParseAccount(cfg.UserSession); err != nil {
			return nil, fmt.Errorf("user_session %q: %w", cfg.UserSession, err)
		}
	}
	c := &credential{session: cfg.UserSession, label: sessionLabel(cfg.UserSession), explicit: map[string]bool{}}
	for k := range cfg.Env {
		c.explicit[k] = true
	}
	return c, nil
}

// sessionLabel is the user shown in describe and on the dashboard.
func sessionLabel(s string) string {
	if s == common.AnyUserSession {
		return "logged-in user (desktop session)"
	}
	return s + " (desktop session)"
}

// userSession is one logon session of the host. Lower rank is preferred:
// 0 in use, 1 disconnected (RDP window closed, programs still run).
type userSession struct {
	id   uint32
	rank int
}

// pickSession returns the best session that belongs to the wanted user: one in
// use before a disconnected one, then the lowest id. Session 0 is never used.
func pickSession(all []userSession, wanted func(id uint32) bool) (uint32, bool) {
	best, found := userSession{}, false
	for _, s := range all {
		if s.id == 0 || found && (s.rank > best.rank || s.rank == best.rank && s.id > best.id) {
			continue
		}
		if wanted(s.id) {
			best, found = s, true
		}
	}
	return best.id, found
}

// userSessionPreflight is the start-time check of user_session.
func userSessionPreflight(cfg common.AppConfig) error {
	if cfg.UserSession != "" && !cfg.IsMonitor() && runAsGOOS != "windows" {
		return fmt.Errorf("%q: %w", cfg.Name, errSessionPlatform)
	}
	return nil
}
