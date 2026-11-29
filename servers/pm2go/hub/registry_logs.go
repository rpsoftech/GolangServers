package hub

import "log"

// AttachLogStore makes OnLogs copy every line into the persistent store and
// fills each in-memory ring from the newest stored lines, so the live viewer
// is not empty after a hub restart. Call it before agents connect.
func (r *Registry) AttachLogStore(ls *LogStore) {
	for _, src := range ls.Sources() {
		rows, err := ls.Recent(src.Server, src.Name, logPreloadRing)
		if err != nil {
			log.Printf("log preload %s/%s: %v", src.Server, src.Name, err)
			continue
		}
		g := r.ringFor(src.Server, src.Name)
		for _, row := range rows {
			g.add(logEntry{TS: row.TS, Inst: row.Inst, Stream: row.Stream, Line: row.Line})
		}
	}
	r.mu.Lock()
	r.logs = ls
	r.mu.Unlock()
}
