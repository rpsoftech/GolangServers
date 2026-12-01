// Command app is the test application for the Linux Docker checks in
// servers/pm2go/verify. It serves HTTP on the shared socket pm2go passes as fd 3
// (LISTEN_FDS=1), reports its pid, and can signal readiness, delay or withhold
// it, burn CPU and hold a known amount of resident memory.
package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

func main() {
	delay := flag.Duration("ready-delay", 0, "wait this long before writing ready")
	never := flag.Bool("never-ready", false, "listen but never signal ready")
	burn := flag.Bool("burn", false, "busy loop on one core")
	memMB := flag.Int("mem-mb", 0, "hold and touch this many MiB")
	flag.Parse()

	var held []byte
	if *memMB > 0 {
		held = make([]byte, *memMB<<20)
		for i := 0; i < len(held); i += 4096 {
			held[i] = 1
		}
	}
	if *burn {
		go func() {
			for x := 0; ; x++ {
				_ = x * x
			}
		}()
	}

	var ln net.Listener
	if os.Getenv("LISTEN_FDS") == "1" {
		l, err := net.FileListener(os.NewFile(3, "shared"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "fd 3:", err)
			os.Exit(1)
		}
		ln = l
	} else {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(1)
		}
		ln = l
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "pid=%d held=%d\n", os.Getpid(), len(held))
	})
	go func() { _ = http.Serve(ln, mux) }()

	if fd := os.Getenv("PMGO_READY_FD"); fd != "" && !*never {
		time.Sleep(*delay)
		n, _ := strconv.Atoi(fd)
		_, _ = os.NewFile(uintptr(n), "ready").WriteString("ready\n")
	}
	select {}
}
