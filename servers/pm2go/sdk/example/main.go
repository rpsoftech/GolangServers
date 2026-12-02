// Command example is a small app that uses the pm2go SDK: a gauge, a
// counter, a meter, a histogram, two actions and error reports. Run it under
// pm2go to see everything on the process page of the dashboard:
//
//	go build -o /tmp/sdk-example ./servers/pm2go/sdk/example
//	pm2go start /tmp/sdk-example --name sdk-example
//
// It also runs fine on its own: without pm2go the SDK does nothing.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/sdk"
)

func main() {
	sdk.Init(sdk.WithRuntimeMetrics())
	defer sdk.Close()

	var mu sync.Mutex
	queue := 0
	load := 5 // jobs arriving per second

	requests := sdk.NewCounter("jobs_total")
	rate := sdk.NewMeter("jobs_per_sec")
	latency := sdk.NewHistogram("job_latency_ms")
	sdk.Gauge("queue_len", func() float64 { mu.Lock(); defer mu.Unlock(); return float64(queue) })

	sdk.RegisterAction("clear-queue", "Drop every waiting job", func(ctx context.Context, _ map[string]any) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		n := queue
		queue = 0
		return map[string]int{"dropped": n}, nil
	})
	sdk.RegisterAction("set-load", "Change how many jobs arrive per second", func(ctx context.Context, args map[string]any) (any, error) {
		n, ok := args["jobs_per_sec"].(float64)
		if !ok || n < 0 || n > 10000 {
			return nil, errors.New("jobs_per_sec must be a number between 0 and 10000")
		}
		mu.Lock()
		load = int(n)
		mu.Unlock()
		return map[string]any{"jobs_per_sec": n}, nil
	}, sdk.Arg{Name: "jobs_per_sec", Type: "number"})
	sdk.RegisterAction("report-error", "Send an error report to the Issues page", func(ctx context.Context, args map[string]any) (any, error) {
		msg, _ := args["message"].(string)
		if msg == "" {
			msg = "example error"
		}
		sdk.NotifyError(fmt.Errorf("%s", msg), sdk.WithFingerprint("example-report"))
		return "reported", nil
	}, sdk.Arg{Name: "message", Type: "string"})

	// A handler that panics is reported by the middleware and answered with 500.
	mux := http.NewServeMux()
	mux.HandleFunc("/panic", func(http.ResponseWriter, *http.Request) { panic("handler panicked") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "sdk example; GET /panic reports a panic")
	})
	addr := os.Getenv("EXAMPLE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8089"
	}
	go func() {
		if err := http.ListenAndServe(addr, sdk.RecoverMiddleware(mux)); err != nil {
			log.Println("http:", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			mu.Lock()
			n := load
			queue += n
			// the workers drain up to 6 jobs per second, so a load above 6 builds a queue
			drained := min(queue, 6)
			queue -= drained
			mu.Unlock()
			requests.Add(float64(n))
			rate.MarkN(float64(n))
			for i := 0; i < 20; i++ {
				latency.Observe(10 + rand.Float64()*float64(20+n*3))
			}
		}
	}
}
