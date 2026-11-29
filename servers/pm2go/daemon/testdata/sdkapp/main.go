// Command sdkapp is a test application for the SDK server tests. It exposes
// one gauge, one counter, one histogram and a few actions, then waits.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/rpsoftech/golang-servers/servers/pm2go/sdk"
)

func main() {
	v, _ := strconv.ParseFloat(os.Getenv("APP_VALUE"), 64)
	sdk.NewGauge("app.value").Set(v)
	sdk.NewCounter("app.requests").Add(3)
	h := sdk.NewHistogram("app.latency")
	for i := 1; i <= 10; i++ {
		h.Observe(float64(i))
	}
	sdk.RegisterAction("echo", "Returns its arguments and the pid", func(ctx context.Context, args map[string]any) (any, error) {
		return map[string]any{"args": args, "pid": os.Getpid(), "instance": os.Getenv("PMGO_INSTANCE_ID")}, nil
	}, sdk.Arg{Name: "msg", Type: "string"})
	sdk.RegisterAction("fail", "Always fails", func(context.Context, map[string]any) (any, error) {
		return nil, errors.New("action failed on purpose")
	})
	sdk.RegisterAction("hang", "Never answers", func(ctx context.Context, _ map[string]any) (any, error) {
		<-make(chan struct{})
		return nil, nil
	})
	sdk.RegisterAction("report", "Reports an error", func(ctx context.Context, args map[string]any) (any, error) {
		sdk.NotifyError(fmt.Errorf("reported from action: %v", args["msg"]), sdk.WithFingerprint("test-report"))
		return "reported", nil
	})
	sdk.Init()
	defer sdk.Close()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
}
