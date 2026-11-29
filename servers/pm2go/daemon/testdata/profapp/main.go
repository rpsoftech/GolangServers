// Command profapp is a busy test application for the profiling tests: one hot
// function (burn), lock contention and a few blocked goroutines. With
// PROFAPP_DUMP=<file> it writes a CPU profile of PROFAPP_SECONDS seconds
// straight to the file and exits, without pm2go.
package main

import (
	"os"
	"os/signal"
	"runtime"
	"runtime/pprof"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/sdk"
)

var sink uint64

//go:noinline
func burn(n int) uint64 {
	var x uint64 = 1
	for i := 0; i < n; i++ {
		x = x*6364136223846793005 + 1442695040888963407
		x ^= x >> 13
	}
	return x
}

func busy(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
			sink += burn(1 << 20)
		}
	}
}

func main() {
	stop := make(chan struct{})
	for i := 0; i < 2; i++ {
		go busy(stop)
	}
	if path := os.Getenv("PROFAPP_DUMP"); path != "" {
		secs, _ := strconv.Atoi(os.Getenv("PROFAPP_SECONDS"))
		f, err := os.Create(path)
		if err != nil {
			panic(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			panic(err)
		}
		time.Sleep(time.Duration(max(secs, 1)) * time.Second)
		pprof.StopCPUProfile()
		f.Close()
		return
	}
	runtime.SetMutexProfileFraction(1)
	runtime.SetBlockProfileRate(1)
	var mu sync.Mutex
	for i := 0; i < 3; i++ {
		go func() {
			for {
				mu.Lock()
				time.Sleep(time.Millisecond)
				mu.Unlock()
			}
		}()
	}
	sdk.Init()
	defer sdk.Close()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
}
