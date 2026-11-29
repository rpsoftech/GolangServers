// Package trace adds request tracing to a Go application that runs under
// pm2go: one trace per HTTP request with nested spans for database calls and
// outbound HTTP requests, plus per-route statistics (count, errors, latency
// histogram) that are computed for every request, sampled or not.
//
//	sdk.Init()
//	defer sdk.Close()
//	mux := http.NewServeMux()
//	mux.HandleFunc("GET /users/{id}", getUser)
//	http.ListenAndServe(":8080", trace.Middleware(mux))
//
//	db, _ := trace.OpenDB("sqlite", "app.db")                    // database/sql
//	client := &http.Client{Transport: trace.Transport(nil)}      // outbound HTTP
//	ctx, span := trace.StartSpan(ctx, "cache.lookup", trace.A("key", "user"))
//	defer span.End()
//
// Outside pm2go (PMGO_SDK_SOCKET unset, or sdk.Init not called) every entry
// point is a pass-through: no goroutine, no allocation per request. The wire
// messages (trace, route_stats) are documented in
// docs/knowledge-base/pm2go-sdk-protocol.md and pm2go-tracing.md. The package
// depends on the standard library and package sdk only.
package trace
