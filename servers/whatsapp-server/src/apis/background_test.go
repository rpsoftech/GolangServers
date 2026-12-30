package whatsapp_server_apis

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
)

// keepingSender keeps the strings it got, like whatsmeow, which keeps the last
// messages to send them again.
type keepingSender struct {
	*stubSender
	kept chan []string
}

func (s *keepingSender) keep(to []string, values ...string) whatsapp_core.SendResults {
	s.kept <- append(slices.Clone(to), values...)
	return s.result(to)
}

func (s *keepingSender) SendTextMessage(_ context.Context, to []string, msg string) whatsapp_core.SendResults {
	return s.keep(to, msg)
}

func (s *keepingSender) SendMediaFileBase64(_ context.Context, to []string, data, fileName, msg string) whatsapp_core.SendResults {
	return s.keep(to, data, fileName, msg)
}

func (s *keepingSender) SendMediaFileFromURL(_ context.Context, to []string, url, fileName, msg string) whatsapp_core.SendResults {
	return s.keep(to, url, fileName, msg)
}

func (s *keepingSender) SendMediaFileFromURLs(_ context.Context, to, urls []string, msg string) {
	s.keep(to, append(slices.Clone(urls), msg)...)
}

// Fiber reuses the memory of a form body for the next request. A message must
// keep its own number, text and file, in the background and after the answer.
func TestFormSendKeepsItsValues(t *testing.T) {
	forms := map[string][2]string{
		"/send_message":            {"to=919876543210&msg=order-A", "to=911111111111&msg=order-B"},
		"/send_media_64":           {"to=919876543210&msg=order-A&filename=a.pdf&base64=AAAA", "to=911111111111&msg=order-B&filename=b.pdf&base64=BBBB"},
		"/send_media_url":          {"to=919876543210&msg=order-A&url=https://a.example/a.pdf&filename=a.pdf", "to=911111111111&msg=order-B&url=https://b.example/b.pdf&filename=b.pdf"},
		"/send_media_url_multiple": {"to=919876543210&msg=order-A&url=https://a.example/a.pdf", "to=911111111111&msg=order-B&url=https://b.example/b.pdf"},
	}
	want := map[string]string{
		"/send_message":            "[919876543210 order-A]",
		"/send_media_64":           "[919876543210 AAAA a.pdf order-A]",
		"/send_media_url":          "[919876543210 https://a.example/a.pdf a.pdf order-A]",
		"/send_media_url_multiple": "[919876543210 https://a.example/a.pdf order-A]",
	}
	for path, bodies := range forms {
		for _, headless := range []string{"true", "false"} {
			t.Run(path+" headless "+headless, func(t *testing.T) {
				sender := &keepingSender{stubSender: newStub(), kept: make(chan []string, 1)}
				app := newTestApp(t, sender.stubSender)
				getConnection = func(string) (whatsappSender, bool) { return sender, true } // newTestApp puts it back
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				go app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
				t.Cleanup(func() { app.Shutdown() })

				client := &http.Client{Timeout: 5 * time.Second}
				var first []string
				for i, body := range bodies {
					req, _ := http.NewRequest(http.MethodPost, "http://"+listener.Addr().String()+path, strings.NewReader(body))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					req.Header.Set("Headless", headless)
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					answer, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						t.Fatalf("answer %d %s", resp.StatusCode, answer)
					}
					if kept := <-sender.kept; i == 0 {
						first = kept
					}
				}
				if got := fmt.Sprint(first); got != want[path] {
					t.Errorf("after the second request the first send holds %s, want %s", got, want[path])
				}
			})
		}
	}
}

// Version 2 answers one id per number, so it sends once to a number that is
// listed twice. Version 1 sends as before.
func TestRepeatedNumber(t *testing.T) {
	const body = `{"to": ["919876543210", "+919876543210", "911111111111", " 919876543210 "], "msg": "hi"}`
	for path, want := range map[string]int{"/v2/send_message": 2, "/send_message": 4} {
		stub := newStub()
		app := newTestApp(t, stub)
		if resp := do(t, app, jsonRequest(path, body, false)); resp.status != http.StatusOK {
			t.Fatalf("%s: answer %d %s", path, resp.status, resp.body)
		}
		if call := <-stub.calls; len(call.to) != want || call.to[0] != "919876543210" {
			t.Errorf("%s: sent to %v, want %d numbers", path, call.to, want)
		}
	}
}
