// Command example is a small HTTP server instrumented with sdk/trace: three
// routes (one fast, one slow, one failing) plus a user lookup that makes
// database and outbound HTTP calls, so the Requests section of the process
// page and the span waterfall have something to show. Run it under pm2go:
//
//	go build -o /tmp/trace-example ./servers/pm2go/sdk/trace/example
//	pm2go start /tmp/trace-example --name trace-example
//	curl localhost:8099/fast; curl localhost:8099/slow; curl localhost:8099/fail
//
// Settings (environment): EXAMPLE_ADDR (default 127.0.0.1:8099), EXAMPLE_FAST_MS
// (default 40), EXAMPLE_SLOW_MS (default 600), EXAMPLE_SAMPLE (trace sample
// rate, default 1 so every request shows up), EXAMPLE_STATS_MS (how often route
// statistics are sent, default 10000).
//
// Without pm2go the SDK does nothing and this is a plain HTTP server.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	"github.com/rpsoftech/golang-servers/servers/pm2go/sdk"
	"github.com/rpsoftech/golang-servers/servers/pm2go/sdk/trace"
)

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return n
	}
	return def
}

func main() {
	addr := os.Getenv("EXAMPLE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8099"
	}
	fast := time.Duration(envInt("EXAMPLE_FAST_MS", 40)) * time.Millisecond
	slow := time.Duration(envInt("EXAMPLE_SLOW_MS", 600)) * time.Millisecond
	sample := 1.0
	if v, err := strconv.ParseFloat(os.Getenv("EXAMPLE_SAMPLE"), 64); err == nil {
		sample = v
	}
	sdk.Init(sdk.WithRuntimeMetrics())
	defer sdk.Close()
	trace.Configure(trace.WithSampleRate(sample), trace.WithSlowThreshold(time.Duration(envInt("EXAMPLE_SLOW_THRESHOLD_MS", 500))*time.Millisecond),
		trace.WithStatsInterval(time.Duration(envInt("EXAMPLE_STATS_MS", 10000))*time.Millisecond), trace.WithFlushInterval(500*time.Millisecond))
	defer trace.Shutdown()

	db, err := trace.OpenDB("sqlite", "file:example?mode=memory&cache=shared")
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
		log.Fatal(err)
	}
	for i := 1; i <= 50; i++ {
		_, _ = db.Exec(`INSERT INTO users(id,name) VALUES(?,?)`, i, fmt.Sprintf("user %d", i))
	}
	client := &http.Client{Transport: trace.Transport(nil), Timeout: 10 * time.Second}

	mux := http.NewServeMux()
	// an upstream service of our own, called through the traced client
	mux.HandleFunc("GET /upstream/{id}", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(fast / 4)
		fmt.Fprintf(w, `{"id":%q}`, r.PathValue("id"))
	})
	mux.HandleFunc("GET /fast", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(fast)
		fmt.Fprint(w, "fast\n")
	})
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(slow)
		fmt.Fprint(w, "slow\n")
	})
	mux.HandleFunc("GET /fail", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(fast)
		trace.SpanFromContext(r.Context()).SetError(fmt.Errorf("upstream refused the request"))
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	// a request with nested spans: two queries, a cache step and an outbound call
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var name string
		if err := db.QueryRowContext(ctx, `SELECT name FROM users WHERE id = ?`, r.PathValue("id")).Scan(&name); err != nil {
			http.Error(w, "no such user", http.StatusNotFound)
			return
		}
		cctx, span := trace.StartSpan(ctx, "enrich", trace.A("user", "lookup"))
		req, _ := http.NewRequestWithContext(cctx, "GET", "http://"+addr+"/upstream/"+r.PathValue("id"), nil)
		if resp, err := client.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		} else {
			span.SetError(err)
		}
		_, _ = db.ExecContext(cctx, `UPDATE users SET name = name WHERE id = ?`, r.PathValue("id"))
		span.End()
		time.Sleep(time.Duration(rand.IntN(5)) * time.Millisecond)
		fmt.Fprintf(w, "%s\n", name)
	})

	srv := &http.Server{Addr: addr, Handler: trace.Middleware(mux), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	log.Printf("trace example listening on %s", addr)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
