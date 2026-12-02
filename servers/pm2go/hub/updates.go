package hub

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/utility/updater"
)

// Over-the-air updates, hub side: the update status of every host and the
// newest version per channel. The hub never serves a binary and never sends a
// URL; see docs/knowledge-base/pm2go-ota.md.

const latestRefreshEvery = 15 * time.Minute

// Version is the version of the hub binary, set by the CLI (the hub shows it
// on the Updates page; it does not update itself).
var Version = "dev"

// latestInfo is the newest release the hub saw for one channel and platform.
type latestInfo struct {
	Channel   string `json:"channel"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Version   int    `json:"version"`
	FirstSeen int64  `json:"first_seen"` // when the hub first saw this version (unix ms)
	CheckedAt int64  `json:"checked_at"`
	Error     string `json:"error,omitempty"`
}

// updateHub is the latest-version cache. The zero value is usable.
type updateHub struct {
	mu     sync.Mutex
	latest map[string]*latestInfo
	// fetch asks the release source; tests replace it. It returns the verified
	// newest version, or an error.
	fetch func(ctx context.Context, channel, osName, arch string) (int, error)
	now   func() time.Time
}

func latestKey(channel, osName, arch string) string { return channel + "|" + osName + "|" + arch }

func (h *updateHub) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// defaultFetch reads the release source with signature verification. The
// address comes from the hub's own environment, never from an agent or a
// request.
func defaultFetch(ctx context.Context, channel, osName, arch string) (int, error) {
	cfg := updater.Config{Component: updater.PM2GoProjectName, Env: channel, RequireHTTPS: true, KVBaseURL: os.Getenv("PMGO_UPDATE_KV_URL")}
	if ca := os.Getenv("PMGO_UPDATE_CA_FILE"); ca != "" { // private mirror, like ca_file in a host's update.json
		pool, err := common.CAPool(ca)
		if err != nil {
			return 0, err
		}
		cfg.HTTPClient = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	}
	rel, _, err := updater.LatestFor(ctx, cfg, osName, arch, 0)
	if err != nil {
		return 0, err
	}
	return rel.Version, nil
}

// hostPlatform returns the channel, os and arch a host's releases come from.
func hostPlatform(s ServerState) (channel, osName, arch string, ok bool) {
	if s.Update == nil || !s.Update.Published || !common.ValidChannel(s.Update.Channel) {
		return "", "", "", false
	}
	osName, arch = s.Hello.OS, s.Hello.Arch
	if arch == "" {
		arch = s.Update.Arch
	}
	if osName == "" || arch == "" {
		return "", "", "", false
	}
	return s.Update.Channel, osName, arch, true
}

// RefreshLatest asks the release source about every channel and platform the
// known hosts use. It returns how many lookups it made.
func (r *Registry) RefreshLatest(ctx context.Context) int {
	h := &r.upd
	seen := map[string]bool{}
	var todo [][3]string
	for _, s := range r.States() {
		if ch, o, a, ok := hostPlatform(s); ok && !seen[latestKey(ch, o, a)] {
			seen[latestKey(ch, o, a)] = true
			todo = append(todo, [3]string{ch, o, a})
		}
	}
	fetch := h.fetch
	if fetch == nil {
		fetch = defaultFetch
	}
	for _, t := range todo {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		v, err := fetch(cctx, t[0], t[1], t[2])
		cancel()
		h.record(t[0], t[1], t[2], v, err)
	}
	return len(todo)
}

func (h *updateHub) record(channel, osName, arch string, v int, err error) {
	now := h.clock().UnixMilli()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.latest == nil {
		h.latest = map[string]*latestInfo{}
	}
	k := latestKey(channel, osName, arch)
	li := h.latest[k]
	if li == nil {
		li = &latestInfo{Channel: channel, OS: osName, Arch: arch}
		h.latest[k] = li
	}
	li.CheckedAt = now
	if err != nil {
		li.Error = scrubUpdateText(err.Error())
		return
	}
	li.Error = ""
	if v != li.Version {
		li.Version, li.FirstSeen = v, now
	}
}

// Latest returns what the hub knows about the newest release for a host.
func (r *Registry) latestFor(s ServerState) (latestInfo, bool) {
	ch, o, a, ok := hostPlatform(s)
	if !ok {
		return latestInfo{}, false
	}
	r.upd.mu.Lock()
	defer r.upd.mu.Unlock()
	li := r.upd.latest[latestKey(ch, o, a)]
	if li == nil || li.Version == 0 {
		return latestInfo{}, false
	}
	return *li, true
}

// LatestAll lists the cache for the dashboard.
func (r *Registry) LatestAll() []latestInfo {
	r.upd.mu.Lock()
	defer r.upd.mu.Unlock()
	out := make([]latestInfo, 0, len(r.upd.latest))
	for _, l := range r.upd.latest {
		out = append(out, *l)
	}
	return out
}

// RunLatestRefresh refreshes the cache now and every latestRefreshEvery.
func (r *Registry) RunLatestRefresh(stop <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-stop; cancel() }()
	t := time.NewTimer(30 * time.Second) // let the agents connect first
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.RefreshLatest(ctx)
			t.Reset(latestRefreshEvery)
		}
	}
}

var secretURLRE = regexp.MustCompile(`https?://\S+`)

// scrubUpdateText makes text that came from an agent or a network error safe
// to store, show and audit: URLs are replaced, whitespace collapsed, length
// capped.
func scrubUpdateText(s string) string {
	s = secretURLRE.ReplaceAllString(s, "<url>")
	s = strings.Join(strings.Fields(s), " ")
	return clip(s, 300)
}

// sanitizeUpdateStatus bounds everything an agent says about its updates.
func sanitizeUpdateStatus(st common.UpdateStatus) common.UpdateStatus {
	st.Version, st.Channel, st.OS, st.Arch = clip(st.Version, 40), clip(st.Channel, 20), clip(st.OS, 20), clip(st.Arch, 20)
	st.Commit, st.Mode, st.Window, st.MinInterval, st.From = clip(st.Commit, 12), clip(st.Mode, 10), clip(st.Window, 20), clip(st.MinInterval, 20), clip(st.From, 40)
	st.State = clip(st.State, 20)
	st.Error, st.CheckError = scrubUpdateText(st.Error), scrubUpdateText(st.CheckError)
	if len(st.History) > 10 {
		st.History = st.History[len(st.History)-10:]
	}
	for i := range st.History {
		h := &st.History[i]
		h.Action, h.From, h.To, h.Error = clip(h.Action, 20), clip(h.From, 40), clip(h.To, 40), scrubUpdateText(h.Error)
	}
	return st
}

// OnUpdateStatus stores the update status an agent sent.
func (r *Registry) OnUpdateStatus(server string, st common.UpdateStatus) {
	st = sanitizeUpdateStatus(st)
	now := r.upd.clock().UnixMilli()
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.servers[server]
	if s == nil {
		return
	}
	failed := func(u *common.UpdateStatus) bool {
		return u != nil && (u.State == common.UpdateFailed || u.State == common.UpdateRolledBack)
	}
	if failed(&st) && (!failed(s.Update) || s.Update.FinishedAt != st.FinishedAt || s.Update.Error != st.Error) {
		s.updateFailedAt = now
	}
	s.Update, s.UpdateAt = &st, now
}

// updateView is one row of the fleet table.
type updateView struct {
	Name      string `json:"name"`
	Online    bool   `json:"online"`
	Version   string `json:"version"`
	Channel   string `json:"channel"`
	Published bool   `json:"published"`
	Mode      string `json:"mode"`
	Window    string `json:"window"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	Pending   bool   `json:"pending"`
	// Latest is the newest version the hub knows for this host (0 = unknown).
	Latest      int    `json:"latest"`
	Available   bool   `json:"available"`
	CheckedAt   int64  `json:"checked_at,omitempty"`
	CanRollback bool   `json:"can_rollback"`
	Writable    bool   `json:"writable"`
	Known       bool   `json:"known"` // the agent reported an update status (agents from before this feature do not)
	OS          string `json:"os"`
	Arch        string `json:"arch"`
}

func (r *Registry) updateViewOf(s ServerState) updateView {
	v := updateView{Name: s.Name, Online: s.Online, Version: s.Hello.Version, OS: s.Hello.OS, Arch: s.Hello.Arch}
	if s.Update == nil {
		return v
	}
	u := s.Update
	v.Known, v.Version, v.Channel, v.Published, v.Mode, v.Window = true, u.Version, u.Channel, u.Published, u.Mode, u.Window
	v.State, v.Error, v.Pending, v.CheckedAt, v.CanRollback, v.Writable = u.State, u.Error, u.Pending, u.CheckedAt, u.CanRollback, u.Writable
	if v.Arch == "" {
		v.Arch = u.Arch
	}
	v.Latest = u.Latest
	if li, ok := r.latestFor(s); ok && li.Version > v.Latest {
		v.Latest = li.Version
	}
	v.Available = u.Published && v.Latest > u.VersionNum && v.Latest != u.Blocked
	return v
}

// Updates is the fleet table.
func (r *Registry) Updates() []updateView {
	states := r.States()
	out := make([]updateView, 0, len(states))
	for _, s := range states {
		out = append(out, r.updateViewOf(s))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func atoiSafe(s string) int { n, _ := strconv.Atoi(s); return n }

// observeUpdates feeds the agent_outdated and update_failed rules.
func (e *Engine) observeUpdates(r *Rule, sv ServerState, now time.Time) []observation {
	if sv.Update == nil {
		return nil
	}
	u := sv.Update
	switch r.Type {
	case TypeAgentOutdated:
		li, ok := e.reg.latestFor(sv)
		if !ok || !u.Published {
			return nil
		}
		behind := li.Version > u.VersionNum && li.Version != u.Blocked
		known := now.Sub(time.UnixMilli(li.FirstSeen))
		hit := behind && known >= time.Duration(r.Threshold*24*float64(time.Hour))
		return []observation{{server: sv.Name, hit: hit, value: known.Hours() / 24,
			detail: fmt.Sprintf("pm2go v%d is behind v%d, which has been out for %.1f days (threshold %.0f)", u.VersionNum, li.Version, known.Hours()/24, r.Threshold)}}
	default: // TypeUpdateFailed
		window := time.Duration(r.WindowS) * time.Second
		if window == 0 {
			window = 24 * time.Hour
		}
		failed := u.State == common.UpdateFailed || u.State == common.UpdateRolledBack
		hit := failed && sv.updateFailedAt > 0 && now.Sub(time.UnixMilli(sv.updateFailedAt)) <= window
		return []observation{{server: sv.Name, hit: hit, value: 1,
			detail: fmt.Sprintf("update %s on v%s: %s", u.State, u.Version, u.Error)}}
	}
}
