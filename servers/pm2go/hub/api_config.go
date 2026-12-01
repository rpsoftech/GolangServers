package hub

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Routes of export and import of the hub configuration (config_xfer.go). Admin only.
//
//	POST /api/config/export   body {format, passphrase}  -> the file (json or yaml)
//	POST /api/config/import   body {data, mode, dry_run, passphrase, secrets} -> the plan
//
// Export is a POST so the passphrase travels in the body, never in a URL or an access log.

func (a *API) configRoutes(mux *http.ServeMux, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /api/config/export", admin(a.configExport))
	mux.HandleFunc("POST /api/config/import", admin(a.configImport))
}

func (a *API) xfer() *configXfer { return newConfigXfer(a.store, a.engine, a.notif, a.logdb) }

func (a *API) configExport(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Format     string `json:"format"`
		Passphrase string `json:"passphrase"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	doc, err := a.xfer().Export(ExportOptions{Passphrase: b.Passphrase})
	if err != nil {
		a.audit(r, "config.export", "", err.Error(), false)
		httpErr(w, 400, err.Error())
		return
	}
	out, err := doc.Marshal(strings.ToLower(b.Format))
	if err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	ext, ct := "json", "application/json"
	if f := strings.ToLower(b.Format); f == "yaml" || f == "yml" {
		ext, ct = "yaml", "application/yaml"
	}
	detail := "secrets as placeholders"
	if doc.Sealed != nil {
		detail = "secrets sealed with a passphrase"
	}
	a.audit(r, "config.export", ext, detail, true)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `attachment; filename="pm2go-config-`+time.Now().UTC().Format("20060102-150405")+"."+ext+`"`)
	_, _ = w.Write(out)
}

func (a *API) configImport(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Data       string            `json:"data"`
		Mode       string            `json:"mode"`
		DryRun     bool              `json:"dry_run"`
		Passphrase string            `json:"passphrase"`
		Secrets    map[string]string `json:"secrets"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxConfigFile+(1<<20))
	if !readJSONLimit(w, r, &b) {
		return
	}
	plan := a.xfer().Import([]byte(b.Data), ImportOptions{Mode: b.Mode, Passphrase: b.Passphrase, Secrets: b.Secrets, DryRun: b.DryRun})
	action := "config.import"
	if b.DryRun {
		action = "config.import.preview"
	}
	ok := len(plan.Errors) == 0
	detail := plan.summary()
	if !ok {
		detail = plan.Errors[0].String()
		if len(plan.Errors) > 1 {
			detail += " (and more)"
		}
	}
	a.audit(r, action, plan.Mode, detail, ok)
	writeJSON(w, plan) // 200 also for a file with errors: the plan lists them, nothing was changed
}

// readJSONLimit is readJSON for a body that may hold a whole configuration file; the caller set the limit.
func readJSONLimit(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		httpErr(w, 400, "bad json: "+err.Error())
		return false
	}
	return true
}
