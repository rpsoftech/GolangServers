package hub

// Export and import of the hub configuration (issue #196, docs/knowledge-base/pm2go-config-xfer.md).
//
// One file (JSON or YAML) holds alert rules, alert channels, silences, server
// tags and groups, and a fixed list of settings. Import parses and validates the
// whole file first and collects every problem with its path and line, builds a
// plan (the dry run), and applies it in one transaction.
//
// Rules are carried as the Rule struct itself, so a rule type or field that is
// added later is exported and imported without a change here: there is no list
// of rule types in this file. Secrets are never written in clear; see config_xfer_secrets.go.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	configFormat  = "pm2go-config"
	configVersion = 1

	// Modes of import. merge adds and updates, replace also removes what the file does not list.
	modeMerge   = "merge"
	modeReplace = "replace"
)

// ConfigDoc is the file. A section that is absent is left alone by an import;
// a present but empty section removes everything in it when the mode is replace.
type ConfigDoc struct {
	Format     string                     `json:"format"`
	Version    int                        `json:"version"`
	ExportedAt string                     `json:"exported_at,omitempty"`
	Hub        string                     `json:"hub,omitempty"`
	Rules      []json.RawMessage          `json:"rules,omitempty"`
	Channels   []json.RawMessage          `json:"channels,omitempty"`
	Silences   []json.RawMessage          `json:"silences,omitempty"`
	Labels     []json.RawMessage          `json:"labels,omitempty"`
	Settings   map[string]json.RawMessage `json:"settings,omitempty"`
	Sealed     *sealedBlock               `json:"sealed,omitempty"`
}

// ImportError is one problem found in the file. Line is 0 when it is unknown.
type ImportError struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Msg  string `json:"message"`
}

func (e ImportError) String() string {
	s := e.Path
	if s == "" {
		s = "file"
	}
	if e.Line > 0 {
		s += " (line " + strconv.Itoa(e.Line) + ")"
	}
	return s + ": " + e.Msg
}

// Change is one line of the diff. Fields names the fields that differ (never values, so secrets cannot leak).
type Change struct {
	Section string   `json:"section"`
	Action  string   `json:"action"` // add, update, remove
	Key     string   `json:"key"`
	Fields  []string `json:"fields,omitempty"`
}

// ImportPlan is the answer of a dry run and of an apply.
type ImportPlan struct {
	Version  int                       `json:"version"`
	Mode     string                    `json:"mode"`
	Changes  []Change                  `json:"changes"`
	Counts   map[string]map[string]int `json:"counts"` // section -> add, update, remove, same
	Errors   []ImportError             `json:"errors"`
	Warnings []ImportError             `json:"warnings"`
	Missing  []string                  `json:"missing_secrets"` // secret keys still needed, see secretKey
	Applied  bool                      `json:"applied"`
}

// ImportOptions control one import.
type ImportOptions struct {
	Mode       string
	Passphrase string            // opens the sealed block of the file
	Secrets    map[string]string // secret key -> value, for placeholders the file cannot fill
	DryRun     bool
}

// ExportOptions control one export.
type ExportOptions struct {
	Passphrase string // when set, the secrets go into the file sealed with it
}

// configXferMu serialises imports (one at a time per process).
var configXferMu sync.Mutex

// configXfer does the work. engine, notif and logdb are nil for the offline CLI.
type configXfer struct {
	store  *Store
	engine *Engine
	notif  *Dispatcher
	logdb  *LogStore
	now    func() time.Time
}

func newConfigXfer(store *Store, e *Engine, n *Dispatcher, l *LogStore) *configXfer {
	return &configXfer{store: store, engine: e, notif: n, logdb: l, now: time.Now}
}

// settingSpec describes one setting that travels in the file.
type settingSpec struct {
	key     string
	zero    func() any // strict decode target
	secrets []string   // object fields that are secrets
	local   []string   // object fields that belong to this hub: never exported, kept on import
	check   func(any) error
}

func decodeStrict(raw []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one value")
	}
	return nil
}

// settingSpecs is the allowlist. Anything else in the settings table (agent
// keys switch, heartbeat URLs, hub name, backup bookkeeping) stays out.
var settingSpecs = []settingSpec{
	{key: "host_metrics", zero: func() any { return &HostMetricsSettings{} }},
	{key: logRetentionKey, zero: func() any { return &logRetention{} }, check: func(v any) error {
		if r := v.(*logRetention); r.Days < 0 || r.MaxMB < 0 {
			return errors.New("days and max_mb must not be negative")
		}
		return nil
	}},
	{key: settingFlow, zero: func() any { return &WorkflowSettings{} }},
	{key: settingTelegramBot, zero: func() any { return &BotSettings{} }},
	{key: settingOps, zero: func() any { return &OpsSettings{} }, local: []string{"hub_name", "heartbeat_url"}},
	{key: settingStatusPage, zero: func() any { return &StatusPageSettings{} }},
	{key: settingOIDC, zero: func() any { return &OIDCSettings{} }, secrets: []string{"client_secret"}},
	{key: setBackupSchedule, zero: func() any { return new(string) }, check: func(v any) error {
		if s := *v.(*string); s != "" {
			_, err := parseSchedule(s)
			return err
		}
		return nil
	}},
	{key: setBackupKeepHours, zero: func() any { return new(int) }, check: func(v any) error {
		if n := *v.(*int); n < 1 || n > 24*365 {
			return errors.New("must be between 1 and 8760")
		}
		return nil
	}},
	{key: setBackupMaxAge, zero: func() any { return new(string) }, check: func(v any) error {
		if s := *v.(*string); s != "" {
			if _, err := time.ParseDuration(s); err != nil {
				return errors.New("must be a duration such as 36h")
			}
		}
		return nil
	}},
}

func findSpec(key string) *settingSpec {
	for i := range settingSpecs {
		if settingSpecs[i].key == key {
			return &settingSpecs[i]
		}
	}
	return nil
}

// ---- reading the current state ----

func (x *configXfer) readRules() ([]Rule, error) {
	rows, err := x.store.db.Query(`SELECT id, body FROM alert_rules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var id int64
		var body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		var r Rule
		if json.Unmarshal([]byte(body), &r) != nil {
			continue
		}
		r.ID = id
		out = append(out, r)
	}
	return out, rows.Err()
}

func (x *configXfer) readChannels() ([]Destination, error) {
	var l []Destination
	if _, err := x.store.GetSetting(settingChannels, &l); err != nil {
		return nil, err
	}
	return l, nil
}

func (x *configXfer) readSilences() ([]Silence, error) {
	return NewSilences(x.store).List(x.now(), false)
}

// jsonMap turns a value into a generic object so two values can be compared field by field.
func jsonMap(v any) map[string]any {
	b, _ := json.Marshal(v)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	return m
}

// diffFields lists the keys whose values differ, sorted.
func diffFields(a, b map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	for k, v := range a {
		seen[k] = true
		if !reflect.DeepEqual(v, b[k]) {
			out = append(out, k)
		}
	}
	for k := range b {
		if !seen[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func ruleMap(r Rule) map[string]any {
	m := jsonMap(r)
	delete(m, "id")
	return m
}

// ---- export ----

// Export builds the file content from the current state.
func (x *configXfer) Export(o ExportOptions) (*ConfigDoc, error) {
	if o.Passphrase != "" && len(o.Passphrase) < minPassphrase {
		return nil, fmt.Errorf("the passphrase needs at least %d characters", minPassphrase)
	}
	doc := &ConfigDoc{Format: configFormat, Version: configVersion, ExportedAt: x.now().UTC().Format(time.RFC3339),
		Rules: []json.RawMessage{}, Channels: []json.RawMessage{}, Silences: []json.RawMessage{}, Labels: []json.RawMessage{},
		Settings: map[string]json.RawMessage{}}
	var ops OpsSettings
	_, _ = x.store.GetSetting(settingOps, &ops)
	doc.Hub = ops.HubName
	sealed := map[string]string{}

	rules, err := x.readRules()
	if err != nil {
		return nil, err
	}
	for _, r := range rules {
		b, _ := json.Marshal(exportRule(r)) // map output is key-sorted: stable files
		doc.Rules = append(doc.Rules, b)
	}
	dests, err := x.readChannels()
	if err != nil {
		return nil, err
	}
	for _, d := range dests {
		m := jsonMap(d)
		for _, f := range destSecretFields {
			if v, _ := m[f.name].(string); v != "" {
				sealed[secretKey("channels", d.ID, f.name)] = v
				m[f.name] = secretPlaceholder
			}
		}
		b, _ := json.Marshal(m)
		doc.Channels = append(doc.Channels, b)
	}
	sil, err := x.readSilences()
	if err != nil {
		return nil, err
	}
	for _, s := range sil {
		m := jsonMap(s)
		for _, k := range []string{"id", "created_by", "created_at"} {
			delete(m, k)
		}
		b, _ := json.Marshal(m)
		doc.Silences = append(doc.Silences, b)
	}
	labels, err := x.store.ListLabels()
	if err != nil {
		return nil, err
	}
	for _, l := range labels {
		b, _ := json.Marshal(l)
		doc.Labels = append(doc.Labels, b)
	}
	for _, sp := range settingSpecs {
		var raw any
		ok, err := x.store.GetSetting(sp.key, &raw)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if m, isObj := raw.(map[string]any); isObj {
			for _, f := range sp.local {
				delete(m, f)
			}
			for _, f := range sp.secrets {
				if v, _ := m[f].(string); v != "" {
					sealed[secretKey("settings", sp.key, f)] = v
					m[f] = secretPlaceholder
				}
			}
			if len(m) == 0 && len(sp.local) > 0 {
				continue
			}
		}
		b, _ := json.Marshal(raw)
		doc.Settings[sp.key] = b
	}
	if o.Passphrase != "" && len(sealed) > 0 {
		blk, err := sealSecrets(sealed, o.Passphrase)
		if err != nil {
			return nil, err
		}
		doc.Sealed = blk
	}
	return doc, nil
}

// ---- import: plan and apply ----

// prepared is the validated result of a dry run that apply executes.
type prepared struct {
	ruleAdd    []Rule
	ruleUpdate []Rule // with the id of the existing rule
	ruleDel    []int64
	channels   *[]Destination // nil = section absent
	settings   map[string]any
	silAdd     []Silence
	silDel     []int64
	labelSet   []ServerLabels
	labelDel   []string
}

func (p *ImportPlan) errAt(path string, line int, format string, a ...any) {
	p.Errors = append(p.Errors, ImportError{Path: path, Line: line, Msg: fmt.Sprintf(format, a...)})
}

func (p *ImportPlan) count(section, action string) {
	if p.Counts[section] == nil {
		p.Counts[section] = map[string]int{}
	}
	p.Counts[section][action]++
}

func (p *ImportPlan) add(section, action, key string, fields []string) {
	p.count(section, action)
	p.Changes = append(p.Changes, Change{Section: section, Action: action, Key: key, Fields: fields})
}

// Import parses data and, unless o.DryRun is set and nothing failed, applies it.
// The plan is returned in both cases; Errors non-empty means nothing was changed.
func (x *configXfer) Import(data []byte, o ImportOptions) *ImportPlan {
	configXferMu.Lock()
	defer configXferMu.Unlock()
	if o.Mode == "" {
		o.Mode = modeMerge
	}
	plan := &ImportPlan{Mode: o.Mode, Changes: []Change{}, Counts: map[string]map[string]int{}, Errors: []ImportError{}, Warnings: []ImportError{}, Missing: []string{}}
	if o.Mode != modeMerge && o.Mode != modeReplace {
		plan.errAt("mode", 0, "must be merge or replace")
		return plan
	}
	pf := parseConfigFile(data)
	plan.Errors = append(plan.Errors, pf.errs...)
	if pf.doc == nil {
		return plan
	}
	doc := pf.doc
	plan.Version = doc.Version
	var prep *prepared
	func() {
		defer func() {
			if r := recover(); r != nil {
				plan.errAt("", 0, "internal error while checking the file: %v", r)
			}
		}()
		prep = x.prepare(pf, o, plan)
	}()
	sort.Strings(plan.Missing)
	if len(plan.Errors) > 0 || o.DryRun || prep == nil {
		return plan
	}
	if err := x.apply(prep); err != nil {
		plan.errAt("", 0, "nothing was changed, the transaction failed: %v", err)
		return plan
	}
	plan.Applied = true
	return plan
}

func (x *configXfer) prepare(pf *parsedFile, o ImportOptions, plan *ImportPlan) *prepared {
	doc := pf.doc
	prep := &prepared{settings: map[string]any{}}
	vals := newSecretSource(doc, o, plan, pf)

	curDests, err := x.readChannels()
	if err != nil {
		plan.errAt("", 0, "cannot read the channels: %v", err)
		return nil
	}
	finalIDs := map[string]bool{}
	for _, d := range curDests {
		finalIDs[d.ID] = true
	}
	if doc.Channels != nil {
		if o.Mode == modeReplace {
			finalIDs = map[string]bool{}
		}
		x.prepareChannels(pf, o, plan, prep, vals, curDests, finalIDs)
	}
	if doc.Rules != nil {
		x.prepareRules(pf, o, plan, prep, finalIDs)
	}
	if len(doc.Settings) > 0 {
		x.prepareSettings(pf, plan, prep, vals)
	}
	if doc.Silences != nil {
		x.prepareSilences(pf, o, plan, prep)
	}
	if doc.Labels != nil {
		x.prepareLabels(pf, o, plan, prep)
	}
	// Settings that name a channel must find it.
	if raw, ok := prep.settings[settingTelegramBot]; ok {
		if m, _ := raw.(map[string]any); m != nil {
			if id, _ := m["destination_id"].(string); id != "" && !finalIDs[id] {
				plan.errAt("settings.telegram_bot.destination_id", pf.line("settings", settingTelegramBot, "destination_id"), "channel %q does not exist", id)
			}
		}
	}
	return prep
}

// ---- rules ----

func (x *configXfer) prepareRules(pf *parsedFile, o ImportOptions, plan *ImportPlan, prep *prepared, chanIDs map[string]bool) {
	cur, err := x.readRules()
	if err != nil {
		plan.errAt("rules", 0, "cannot read the rules: %v", err)
		return
	}
	byName := map[string]Rule{}
	for _, r := range cur {
		if _, dup := byName[r.Name]; !dup {
			byName[r.Name] = r
		}
	}
	seen := map[string]int{}
	for i, raw := range pf.doc.Rules {
		path := fmt.Sprintf("rules[%d]", i)
		var r Rule
		if !pf.decodeItem(plan, path, raw, &r) {
			continue
		}
		r.ID = 0
		if err := r.Validate(); err != nil {
			pf.itemErr(plan, path, err, reflect.TypeOf(r))
			continue
		}
		if first, dup := seen[r.Name]; dup {
			plan.errAt(path+".name", pf.line(path, "name"), "rule name %q is used twice (first at rules[%d]); names identify rules", r.Name, first)
			continue
		}
		seen[r.Name] = i
		for j, id := range r.Destinations {
			if !chanIDs[id] {
				plan.errAt(fmt.Sprintf("%s.destinations[%d]", path, j), pf.line(path, "destinations", j), "channel %q does not exist on this hub or in the file", id)
			}
		}
		old, ok := byName[r.Name]
		if !ok {
			plan.add("rules", "add", r.Name, nil)
			prep.ruleAdd = append(prep.ruleAdd, r)
			continue
		}
		if f := diffFields(ruleMap(old), ruleMap(r)); len(f) > 0 {
			r.ID = old.ID
			plan.add("rules", "update", r.Name, f)
			prep.ruleUpdate = append(prep.ruleUpdate, r)
		} else {
			plan.count("rules", "same")
		}
	}
	if o.Mode == modeReplace {
		for _, r := range cur {
			if _, ok := seen[r.Name]; !ok {
				plan.add("rules", "remove", r.Name, nil)
				prep.ruleDel = append(prep.ruleDel, r.ID)
			} else if byName[r.Name].ID != r.ID { // a second rule with the same name
				plan.add("rules", "remove", r.Name+" (duplicate name)", nil)
				prep.ruleDel = append(prep.ruleDel, r.ID)
			}
		}
	}
}

// ---- channels ----

func (x *configXfer) prepareChannels(pf *parsedFile, o ImportOptions, plan *ImportPlan, prep *prepared, vals *secretSource, cur []Destination, finalIDs map[string]bool) {
	byID := map[string]Destination{}
	for _, d := range cur {
		byID[d.ID] = d
	}
	final := []Destination{}
	seen := map[string]bool{}
	for i, raw := range pf.doc.Channels {
		path := fmt.Sprintf("channels[%d]", i)
		var d Destination
		if !pf.decodeItem(plan, path, raw, &d) {
			continue
		}
		if d.ID == "" {
			plan.errAt(path+".id", pf.line(path), "id is required: rules refer to channels by id")
			continue
		}
		if seen[d.ID] {
			plan.errAt(path+".id", pf.line(path, "id"), "channel id %q is used twice", d.ID)
			continue
		}
		seen[d.ID] = true
		old, exists := byID[d.ID]
		if exists && old.Kind != d.Kind {
			plan.errAt(path+".kind", pf.line(path, "kind"), "kind of an existing channel cannot change (%s)", old.Kind)
			continue
		}
		for _, f := range destSecretFields {
			p := f.ptr(&d)
			if *p == secretPlaceholder {
				oldv := ""
				if exists {
					oldv = *f.ptr(&old)
				}
				*p = vals.resolve(secretKey("channels", d.ID, f.name), oldv, path+"."+f.name, pf.line(path, f.name))
			}
		}
		if err := d.Validate(); err != nil {
			pf.itemErr(plan, path, err, reflect.TypeOf(d))
			continue
		}
		if err := d.requireSecrets(); err != nil {
			// A missing secret is already reported as missing; do not say it twice.
			if !vals.reportedFor(path) {
				pf.itemErr(plan, path, err, reflect.TypeOf(d))
			}
			continue
		}
		finalIDs[d.ID] = true
		final = append(final, d)
		if !exists {
			plan.add("channels", "add", d.ID, nil)
		} else if f := diffFields(jsonMap(old), jsonMap(d)); len(f) > 0 {
			plan.add("channels", "update", d.ID, f)
		} else {
			plan.count("channels", "same")
		}
	}
	if o.Mode == modeReplace {
		for _, d := range cur {
			if !seen[d.ID] {
				plan.add("channels", "remove", d.ID, nil)
			}
		}
	} else {
		for _, d := range cur {
			if !seen[d.ID] {
				final = append(final, d)
			}
		}
	}
	prep.channels = &final
}

// ---- settings ----

func (x *configXfer) prepareSettings(pf *parsedFile, plan *ImportPlan, prep *prepared, vals *secretSource) {
	keys := make([]string, 0, len(pf.doc.Settings))
	for k := range pf.doc.Settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		path := "settings." + key
		sp := findSpec(key)
		if sp == nil {
			plan.errAt(path, pf.line("settings", key), "this setting is not part of the file format")
			continue
		}
		var val any
		if err := json.Unmarshal(pf.doc.Settings[key], &val); err != nil {
			plan.errAt(path, pf.line("settings", key), "%v", err)
			continue
		}
		var old any
		_, _ = x.store.GetSetting(key, &old)
		if m, ok := val.(map[string]any); ok {
			om, _ := old.(map[string]any)
			for _, f := range sp.local {
				if _, has := m[f]; has {
					plan.errAt(path+"."+f, pf.line("settings", key, f), "belongs to this hub and is not imported: remove it from the file")
				}
				if v, ok := om[f]; ok {
					m[f] = v // keep this hub's value
				}
			}
			for _, f := range sp.secrets {
				if s, _ := m[f].(string); s == secretPlaceholder {
					oldv, _ := om[f].(string)
					m[f] = vals.resolve(secretKey("settings", key, f), oldv, path+"."+f, pf.line("settings", key, f))
				}
			}
			val = m
		}
		b, _ := json.Marshal(val)
		target := sp.zero()
		if err := decodeStrict(b, target); err != nil {
			plan.Errors = append(plan.Errors, pf.decodeErr(path, err))
			continue
		}
		if sp.check != nil {
			if err := sp.check(target); err != nil {
				plan.errAt(path, pf.line("settings", key), "%v", err)
				continue
			}
		}
		prep.settings[key] = val
		if old == nil {
			plan.add("settings", "add", key, nil)
			continue
		}
		var f []string
		om, ok1 := old.(map[string]any)
		nm, ok2 := val.(map[string]any)
		switch {
		case ok1 && ok2:
			f = diffFields(om, nm)
		case !reflect.DeepEqual(old, val):
			f = []string{"value"}
		}
		if len(f) > 0 {
			plan.add("settings", "update", key, f)
		} else {
			plan.count("settings", "same")
		}
	}
}

// ---- silences and labels ----

func silenceKey(s Silence) string {
	return strings.Join([]string{s.Server, s.Process, s.Rule, s.Level, strconv.FormatInt(s.TSStart, 10), strconv.FormatInt(s.TSEnd, 10)}, "|")
}

func (x *configXfer) prepareSilences(pf *parsedFile, o ImportOptions, plan *ImportPlan, prep *prepared) {
	cur, err := x.readSilences()
	if err != nil {
		plan.errAt("silences", 0, "cannot read the silences: %v", err)
		return
	}
	have := map[string]Silence{}
	for _, s := range cur {
		have[silenceKey(s)] = s
	}
	now := x.now()
	want := map[string]bool{}
	for i, raw := range pf.doc.Silences {
		path := fmt.Sprintf("silences[%d]", i)
		var s Silence
		if !pf.decodeItem(plan, path, raw, &s) {
			continue
		}
		if s.TSEnd > 0 && s.TSEnd <= now.UnixMilli() {
			plan.Warnings = append(plan.Warnings, ImportError{Path: path, Line: pf.line(path), Msg: "the silence already ended and is skipped"})
			continue
		}
		if err := s.validate(now); err != nil {
			pf.itemErr(plan, path, err, reflect.TypeOf(s))
			continue
		}
		k := silenceKey(s)
		want[k] = true
		if _, ok := have[k]; ok {
			plan.count("silences", "same")
			continue
		}
		s.ID, s.CreatedBy, s.CreatedAt = 0, "import", now.UnixMilli()
		prep.silAdd = append(prep.silAdd, s)
		plan.add("silences", "add", silenceLabel(s), nil)
	}
	if o.Mode == modeReplace {
		for k, s := range have {
			if !want[k] {
				prep.silDel = append(prep.silDel, s.ID)
				plan.add("silences", "remove", silenceLabel(s), nil)
			}
		}
	}
}

func silenceLabel(s Silence) string {
	f := func(v string) string {
		if v == "" {
			return "*"
		}
		return v
	}
	return fmt.Sprintf("%s/%s/%s until %s", f(s.Server), f(s.Process), f(s.Rule), time.UnixMilli(s.TSEnd).UTC().Format("2006-01-02 15:04Z"))
}

func (x *configXfer) prepareLabels(pf *parsedFile, o ImportOptions, plan *ImportPlan, prep *prepared) {
	cur, err := x.store.ListLabels()
	if err != nil {
		plan.errAt("labels", 0, "cannot read the labels: %v", err)
		return
	}
	have := map[string]ServerLabels{}
	for _, l := range cur {
		have[l.Server] = l
	}
	seen := map[string]bool{}
	for i, raw := range pf.doc.Labels {
		path := fmt.Sprintf("labels[%d]", i)
		var l ServerLabels
		if !pf.decodeItem(plan, path, raw, &l) {
			continue
		}
		if strings.TrimSpace(l.Server) == "" {
			plan.errAt(path+".server", pf.line(path), "server is required")
			continue
		}
		if seen[l.Server] {
			plan.errAt(path+".server", pf.line(path, "server"), "server %q is listed twice", l.Server)
			continue
		}
		seen[l.Server] = true
		g, tags, bad := normalizeLabels(l.Group, l.Tags)
		if bad != "" {
			plan.errAt(path, pf.line(path), "%s", bad)
			continue
		}
		l.Group, l.Tags = g, tags
		old, ok := have[l.Server]
		switch {
		case !ok:
			plan.add("labels", "add", l.Server, nil)
		case !reflect.DeepEqual(jsonMap(old), jsonMap(l)):
			plan.add("labels", "update", l.Server, diffFields(jsonMap(old), jsonMap(l)))
		default:
			plan.count("labels", "same")
			continue
		}
		prep.labelSet = append(prep.labelSet, l)
	}
	if o.Mode == modeReplace {
		for _, l := range cur {
			if !seen[l.Server] {
				prep.labelDel = append(prep.labelDel, l.Server)
				plan.add("labels", "remove", l.Server, nil)
			}
		}
	}
}

// ---- apply ----

func putSettingTx(tx *sql.Tx, s *Store, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	val := string(b)
	if secretSettings[key] {
		val = s.box.seal(b, key)
	}
	_, err = tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, val)
	return err
}

// apply writes everything in one transaction and refreshes the running components after the commit.
func (x *configXfer) apply(p *prepared) error {
	tx, err := x.store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	body := func(r Rule) string { b, _ := json.Marshal(r); return string(b) }
	for _, id := range p.ruleDel {
		if _, err := tx.Exec(`DELETE FROM alert_rules WHERE id=?`, id); err != nil {
			return err
		}
	}
	for _, r := range p.ruleUpdate {
		if _, err := tx.Exec(`UPDATE alert_rules SET body=? WHERE id=?`, body(r), r.ID); err != nil {
			return err
		}
	}
	for _, r := range p.ruleAdd {
		if _, err := tx.Exec(`INSERT INTO alert_rules(body) VALUES(?)`, body(r)); err != nil {
			return err
		}
	}
	if p.channels != nil {
		if err := putSettingTx(tx, x.store, settingChannels, *p.channels); err != nil {
			return err
		}
	}
	for k, v := range p.settings {
		if err := putSettingTx(tx, x.store, k, v); err != nil {
			return err
		}
	}
	for _, id := range p.silDel {
		if _, err := tx.Exec(`DELETE FROM silences WHERE id=?`, id); err != nil {
			return err
		}
	}
	for _, s := range p.silAdd {
		if _, err := tx.Exec(`INSERT INTO silences(ts_start,ts_end,matcher_server,matcher_process,matcher_rule,matcher_level,comment,created_by,created_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, s.TSStart, s.TSEnd, clip(s.Server, 200), clip(s.Process, 200), clip(s.Rule, 200), s.Level, s.Comment, s.CreatedBy, s.CreatedAt); err != nil {
			return err
		}
	}
	for _, srv := range p.labelDel {
		if _, err := tx.Exec(`DELETE FROM server_labels WHERE server=?`, srv); err != nil {
			return err
		}
	}
	for _, l := range p.labelSet {
		if _, err := tx.Exec(`INSERT INTO server_labels(server,grp,tags,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(server) DO UPDATE SET grp=excluded.grp, tags=excluded.tags, updated_at=excluded.updated_at`,
			l.Server, l.Group, strings.Join(l.Tags, ","), x.now().UnixMilli()); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	x.refresh(p)
	return nil
}

// refresh makes the running hub use what was just stored.
func (x *configXfer) refresh(p *prepared) {
	if x.engine != nil {
		x.engine.mu.Lock()
		for _, r := range p.ruleUpdate {
			x.engine.dropStates(r.ID)
		}
		for _, id := range p.ruleDel {
			x.engine.dropStates(id)
		}
		x.engine.mu.Unlock()
		_ = x.engine.loadRules()
	}
	if x.notif != nil && p.channels != nil {
		x.notif.mu.Lock()
		x.notif.dests = append([]Destination(nil), *p.channels...)
		x.notif.mu.Unlock()
	}
	if x.logdb != nil {
		if _, ok := p.settings[logRetentionKey]; ok {
			var r logRetention
			if ok, _ := x.store.GetSetting(logRetentionKey, &r); ok {
				x.logdb.SetLimits(r.Days, r.MaxMB)
			}
		}
	}
}

// summary is the one line the audit log keeps.
func (p *ImportPlan) summary() string {
	var parts []string
	secs := make([]string, 0, len(p.Counts))
	for s := range p.Counts {
		secs = append(secs, s)
	}
	sort.Strings(secs)
	for _, s := range secs {
		c := p.Counts[s]
		parts = append(parts, fmt.Sprintf("%s +%d ~%d -%d", s, c["add"], c["update"], c["remove"]))
	}
	if len(parts) == 0 {
		return "mode=" + p.Mode + " no changes"
	}
	return "mode=" + p.Mode + " " + strings.Join(parts, ", ")
}

// exportRule is the file form of a rule: fields at their zero value are left out
// (an absent field reads back as zero), so the file stays short and a field added
// to Rule later needs no change here.
func exportRule(r Rule) map[string]any {
	m := ruleMap(r)
	for k, v := range m {
		switch k {
		case "name", "type", "level", "enabled":
			continue
		}
		switch t := v.(type) {
		case nil:
			delete(m, k)
		case string:
			if t == "" {
				delete(m, k)
			}
		case float64:
			if t == 0 {
				delete(m, k)
			}
		case bool:
			if !t {
				delete(m, k)
			}
		case []any:
			if len(t) == 0 {
				delete(m, k)
			}
		}
	}
	return m
}
