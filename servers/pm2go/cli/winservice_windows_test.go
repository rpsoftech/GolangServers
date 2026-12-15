//go:build windows

package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// TestWindowsServiceLifecycle registers a real Windows service, checks that the
// daemon answers on its RPC socket, that a killed daemon is restarted by the
// Service Control Manager, and that unstartup removes everything. It changes
// the machine, so it only runs where the workflow asks for it (an elevated CI
// runner): PM2GO_WIN_SERVICE_TEST=1 and PM2GO_EXE=<path of a built pm2go.exe>.
func TestWindowsServiceLifecycle(t *testing.T) {
	exe := os.Getenv("PM2GO_EXE")
	if os.Getenv("PM2GO_WIN_SERVICE_TEST") != "1" || exe == "" {
		t.Skip("set PM2GO_WIN_SERVICE_TEST=1 and PM2GO_EXE to register a real service")
	}
	if !elevated() {
		t.Fatal("this test needs an elevated shell")
	}
	home := filepath.Join(t.TempDir(), "h")
	name := "pm2go-ci-" + strconv.Itoa(os.Getpid())
	env := append(os.Environ(), "PMGO_HOME="+home, "PM2GO_SERVICE_NAME="+name)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(exe, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("pm2go %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	t.Cleanup(func() { // never leave the service behind, whatever failed
		_ = exec.Command("sc.exe", "stop", name).Run()
		time.Sleep(2 * time.Second)
		_ = exec.Command("sc.exe", "delete", name).Run()
	})

	if out := run("startup"); !strings.Contains(out, "is running") {
		t.Fatalf("startup output: %s", out)
	}
	first := pingDaemon(t, filepath.Join(home, "rpc.sock"))
	if out := run("startup"); !strings.Contains(out, "already registered") { // idempotent
		t.Fatalf("second startup output: %s", out)
	}
	if out := run("startup", "status"); !strings.Contains(out, "running") {
		t.Fatalf("status: %s", out)
	}
	cfg, err := exec.Command("sc.exe", "qfailure", name).CombinedOutput()
	if err != nil || !strings.Contains(strings.ToUpper(string(cfg)), "RESTART") {
		t.Fatalf("no restart on failure configured: %v\n%s", err, cfg)
	}

	// Kill the daemon the hard way: the Service Control Manager must start it again.
	p, err := os.FindProcess(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if time.Now().After(deadline) {
			t.Fatal("the service was not restarted after its process was killed")
		}
		time.Sleep(time.Second)
		if pid, err := tryPing(filepath.Join(home, "rpc.sock")); err == nil && pid != first {
			break
		}
	}

	run("unstartup")
	if out, _ := exec.Command("sc.exe", "query", name).CombinedOutput(); !strings.Contains(string(out), "1060") {
		t.Fatalf("service still registered after unstartup:\n%s", out)
	}
	if _, err := tryPing(filepath.Join(home, "rpc.sock")); err == nil {
		t.Fatal("daemon still answers after unstartup")
	}
}

func tryPing(sock string) (int, error) {
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := json.NewEncoder(c).Encode(common.Request{Method: common.MethodPing}); err != nil {
		return 0, err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return 0, err
	}
	var resp common.Response
	if err := json.Unmarshal(line, &resp); err != nil || !resp.OK {
		return 0, fmt.Errorf("ping: %v %s", err, resp.Error)
	}
	var data map[string]int
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return 0, err
	}
	return data["pid"], nil
}

func pingDaemon(t *testing.T, sock string) int {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		pid, err := tryPing(sock)
		if err == nil && pid > 0 {
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon does not answer on %s: %v", sock, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
