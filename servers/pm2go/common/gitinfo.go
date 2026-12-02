package common

import (
	"net/url"
	"strings"
)

// GitInfo describes the git checkout a process runs from. The daemon fills it
// by running the git binary in the app's working directory; every field is
// empty or false when the directory is not a repository.
type GitInfo struct {
	Revision    string `json:"revision"`
	Branch      string `json:"branch,omitempty"` // "HEAD" when detached
	Subject     string `json:"subject,omitempty"`
	Author      string `json:"author,omitempty"`
	CommittedAt int64  `json:"committed_at,omitempty"` // unix ms
	Remote      string `json:"remote,omitempty"`       // origin url without credentials
	Dirty       bool   `json:"dirty,omitempty"`        // tracked files have uncommitted changes
}

// SanitizeRemote removes credentials from a git remote url: user info (the
// user name can be a token), query and fragment. scp-style remotes
// (git@host:path) are kept, but a "user:password@" prefix is dropped. A value
// that does not parse as a url is cut after its last "@", so it can never leak.
func SanitizeRemote(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) > 300 {
		raw = raw[:300]
	}
	if scheme, rest, ok := strings.Cut(raw, "://"); ok {
		u, err := url.Parse(raw)
		if err == nil && u.Host != "" {
			u.User, u.RawQuery, u.Fragment = nil, "", ""
			return u.String()
		}
		if i := strings.LastIndex(rest, "@"); i >= 0 {
			rest = rest[i+1:]
		}
		if i := strings.IndexAny(rest, "?#"); i >= 0 {
			rest = rest[:i]
		}
		return scheme + "://" + rest
	}
	if at := strings.Index(raw, "@"); at >= 0 && strings.Contains(raw[:at], ":") {
		raw = raw[at+1:]
	}
	return raw
}

// Clean limits the lengths of the free-text fields and sanitizes the remote.
// The hub calls it on everything an agent sends.
func (g GitInfo) Clean() GitInfo {
	cut := func(s string, n int) string {
		if len(s) > n {
			return s[:n]
		}
		return s
	}
	g.Revision, g.Branch = cut(g.Revision, 64), cut(g.Branch, 200)
	g.Subject, g.Author = cut(g.Subject, 300), cut(g.Author, 200)
	g.Remote = SanitizeRemote(g.Remote)
	return g
}
