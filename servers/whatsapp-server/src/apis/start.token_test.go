package whatsapp_server_apis

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/rpsoftech/golang-servers/env"
	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	whatsapp_middleware "github.com/rpsoftech/golang-servers/functions/whatsapp/middleware"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
)

// A connection keeps the token of its start call. Fiber reuses the memory of
// the header for the next request, so without a copy the connection of one
// customer would take over the token of another. The two tokens have the same
// length and the requests share one TCP connection, which reuses the memory
// every time.
func TestStartedConnectionKeepsItsToken(t *testing.T) {
	const first, second = "token-first-1", "token-other-2"

	oldEnv, oldConfig := whatsapp_config.Env, whatsapp_config.WhatsappNumberConfigMap
	whatsapp_config.Env = &whatsapp_interfaces.EnvInterface{}
	whatsapp_config.WhatsappNumberConfigMap = &whatsapp_interfaces.IServerConfig{
		Tokens: map[string]string{first: "1", second: "2"},
		JID:    map[string]string{},
	}
	block := make(chan struct{})
	close(block)
	calls := stubConnect(t, block)
	t.Cleanup(func() {
		whatsapp_config.Env, whatsapp_config.WhatsappNumberConfigMap = oldEnv, oldConfig
		whatsapp_core.ConnectionMap.Delete(first)
		whatsapp_core.ConnectionMap.Delete(second)
	})

	app := fiber.New()
	AddApis(app.Group("/v1", whatsapp_middleware.TokenDecrypter, whatsapp_middleware.AllowOnlyValidTokenMiddleWare))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
	t.Cleanup(func() { app.Shutdown() })

	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(conn)
	request := func(method, path, token string) {
		t.Helper()
		fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: test\r\n%s: %s\r\nContent-Length: 0\r\n\r\n", method, path, env.RequestTokenHeaderKey, token)
		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	request(http.MethodPost, "/v1/start", first)
	var kept string
	select {
	case kept = <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("connect was not started")
	}
	request(http.MethodGet, "/v1/qr_code", second)

	if kept != first {
		t.Errorf("the started connection now has token %q, want %q", kept, first)
	}
	if _, ok := whatsapp_core.ConnectionMap.Get(first); !ok {
		t.Error("the connection is no longer registered under its token")
	}
}
