// Package sdk lets a Go application talk to the pm2go daemon that runs it:
// custom metrics (gauge, counter, meter, histogram), actions the dashboard can
// call, and error reports that show up under Issues.
//
//	sdk.Init()
//	defer sdk.Close()
//	reqs := sdk.NewCounter("requests")
//	lat := sdk.NewHistogram("latency_ms")
//	sdk.Gauge("queue_len", func() float64 { return float64(len(queue)) })
//	sdk.RegisterAction("clear-cache", "Drop the in-memory cache", func(ctx context.Context, args map[string]any) (any, error) {
//		return map[string]int{"dropped": cache.Clear()}, nil
//	})
//	http.ListenAndServe(":8080", sdk.RecoverMiddleware(mux))
//
// Everything is a harmless no-op when the application does not run under
// pm2go: Init starts nothing, metrics are plain in-memory values, NotifyError
// returns immediately. The wire protocol is documented in
// docs/knowledge-base/pm2go-sdk-protocol.md so other languages can follow.
//
// The package depends on the standard library only and does not import the
// rest of pm2go.
package sdk
