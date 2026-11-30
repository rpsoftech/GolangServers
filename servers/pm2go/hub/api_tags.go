package hub

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Server tags and groups (dashboard, issue 137). Free-form labels the operator
// sets on a server page: an optional group and up to maxTags tags. Stored in
// table server_labels (migration 13); the dashboard groups and filters with them.

const (
	maxTags     = 12
	maxGroupLen = 40
)

const schemaV13 = `
CREATE TABLE server_labels (
  server TEXT PRIMARY KEY, grp TEXT NOT NULL DEFAULT '', tags TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL);
`

var tagRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]{0,31}$`)

// ServerLabels is the group and tags of one server. Tags are sorted and unique.
type ServerLabels struct {
	Server string   `json:"server"`
	Group  string   `json:"group"`
	Tags   []string `json:"tags"`
}

// normalizeLabels lower-cases and checks tags and the group. It returns a message for the first problem.
func normalizeLabels(group string, tags []string) (string, []string, string) {
	group = strings.TrimSpace(group)
	if len([]rune(group)) > maxGroupLen {
		return "", nil, "group is longer than 40 characters"
	}
	for _, r := range group {
		if unicode.IsControl(r) || r == ',' {
			return "", nil, "group must not contain commas or control characters"
		}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tags {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			continue
		}
		if !tagRe.MatchString(t) {
			return "", nil, `bad tag "` + clip(t, 40) + `": use 1 to 32 characters of a-z, 0-9 . _ : / -, starting with a letter or digit`
		}
		seen[t] = true
		out = append(out, t)
	}
	if len(out) > maxTags {
		return "", nil, "at most 12 tags per server"
	}
	sort.Strings(out)
	return group, out, ""
}

// ListLabels returns the labels of every server that has some.
func (s *Store) ListLabels() ([]ServerLabels, error) {
	rows, err := s.db.Query(`SELECT server, grp, tags FROM server_labels ORDER BY server`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServerLabels{}
	for rows.Next() {
		var l ServerLabels
		var tags string
		if err := rows.Scan(&l.Server, &l.Group, &tags); err != nil {
			return nil, err
		}
		l.Tags = []string{}
		if tags != "" {
			l.Tags = strings.Split(tags, ",")
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetLabels stores the labels of a server; no group and no tags removes the row.
func (s *Store) SetLabels(server, group string, tags []string) error {
	if group == "" && len(tags) == 0 {
		_, err := s.db.Exec(`DELETE FROM server_labels WHERE server=?`, server)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO server_labels(server,grp,tags,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(server) DO UPDATE SET grp=excluded.grp, tags=excluded.tags, updated_at=excluded.updated_at`,
		server, group, strings.Join(tags, ","), time.Now().UnixMilli())
	return err
}

func (a *API) tagRoutes(mux *http.ServeMux, viewer, operator func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/tags", viewer(a.listTags))
	mux.HandleFunc("PUT /api/servers/{name}/tags", operator(a.putTags))
	mux.HandleFunc("DELETE /api/servers/{name}/tags", operator(a.deleteTags))
}

func (a *API) listTags(w http.ResponseWriter, r *http.Request) {
	out, err := a.store.ListLabels()
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, out)
}

func (a *API) putTags(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := a.reg.State(name); !ok {
		httpErr(w, 404, "unknown server")
		return
	}
	var b struct {
		Group string   `json:"group"`
		Tags  []string `json:"tags"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	group, tags, bad := normalizeLabels(b.Group, b.Tags)
	if bad != "" {
		httpErr(w, 400, bad)
		return
	}
	if err := a.store.SetLabels(name, group, tags); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "server.tags", name, "group="+group+" tags="+strings.Join(tags, ","), true)
	writeJSON(w, ServerLabels{Server: name, Group: group, Tags: tags})
}

func (a *API) deleteTags(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := a.store.SetLabels(name, "", nil); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "server.tags", name, "cleared", true)
	w.WriteHeader(204)
}
