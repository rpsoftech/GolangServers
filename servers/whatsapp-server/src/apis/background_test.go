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

// waitingSender reads what it got only after release is closed, like a send
// that is still running when the next request comes in.
type waitingSender struct {
	*stubSender
	release chan struct{}
	got     chan string
}

func (s *waitingSender) record(values ...any) whatsapp_core.SendResults {
	<-s.release
	s.got <- fmt.Sprint(values...)
	return nil
}

func (s *waitingSender) SendTextMessage(_ context.Context, to []string, msg string) whatsapp_core.SendResults {
	return s.record(to, msg)
}

func (s *waitingSender) SendMediaFileBase64(_ context.Context, to []string, data, fileName, msg string) whatsapp_core.SendResults {
	return s.record(to, data, fileName, msg)
}

func (s *waitingSender) SendMediaFileFromURL(_ context.Context, to []string, url, fileName, msg string) whatsapp_core.SendResults {
	return s.record(to, url, fileName, msg)
}

func (s *waitingSender) SendMediaFileFromURLs(_ context.Context, to, urls []string, msg string) {
	s.record(to, urls, msg)
}

// Fiber reuses the memory of a form body for the next request. A background
// send must keep its own number and text.
func TestBackgroundFormSendKeepsItsValues(t *testing.T) {
	forms := map[string][2]string{
		"/send_message":            {"to=919876543210&msg=order-A", "to=911111111111&msg=order-B"},
		"/send_media_64":           {"to=919876543210&msg=order-A&filename=a.pdf&base64=AAAA", "to=911111111111&msg=order-B&filename=b.pdf&base64=BBBB"},
		"/send_media_url":          {"to=919876543210&msg=order-A&url=https://a.example/a.pdf", "to=911111111111&msg=order-B&url=https://b.example/b.pdf"},
		"/send_media_url_multiple": {"to=919876543210&msg=order-A&url=https://a.example/a.pdf", "to=911111111111&msg=order-B&url=https://b.example/b.pdf"},
	}
	for path, bodies := range forms {
		t.Run(path, func(t *testing.T) {
			sender := &waitingSender{stubSender: newStub(), release: make(chan struct{}), got: make(chan string, 2)}
			app := newTestApp(t, sender.stubSender)
			getConnection = func(string) (whatsappSender, bool) { return sender, true } // newTestApp puts it back
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
			t.Cleanup(func() { app.Shutdown() })

			client := &http.Client{Timeout: 5 * time.Second}
			for _, body := range bodies {
				req, _ := http.NewRequest(http.MethodPost, "http://"+listener.Addr().String()+path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Headless", "true")
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				answer, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("answer %d %s", resp.StatusCode, answer)
				}
			}
			close(sender.release)
			got := []string{<-sender.got, <-sender.got}
			slices.Sort(got)
			if !strings.Contains(got[0], "911111111111") || !strings.Contains(got[0], "order-B") || strings.Contains(got[0], "a.example") ||
				!strings.Contains(got[1], "919876543210") || !strings.Contains(got[1], "order-A") || strings.Contains(got[1], "b.example") {
				t.Errorf("the sends got %q", got)
			}
		})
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
