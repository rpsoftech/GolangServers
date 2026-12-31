package whatsapp_server_apis

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
)

// sendBodies has a body for each JSON send route, with room for more fields.
var sendBodies = map[string]string{
	"/send_message":            `{"to":["919876543210"],"msg":"hi"%s}`,
	"/send_media_64":           `{"to":["919876543210"],"msg":"hi","fileName":"a.pdf","base64":"AAAA"%s}`,
	"/send_media_url":          `{"to":["919876543210"],"msg":"hi","url":"https://a.example/a.pdf"%s}`,
	"/send_media_url_multiple": `{"to":["919876543210"],"msg":"hi","urls":["https://a.example/a.pdf"]%s}`,
}

// Every send hands the reference to the core and answers as it does without.
func TestReferenceReachesTheSend(t *testing.T) {
	check := func(t *testing.T, request func(reference string) *http.Request) {
		t.Helper()
		var answers []string
		for _, reference := range []string{"", "order 7/ä"} {
			stub := newStub()
			resp := do(t, newTestApp(t, stub), request(reference))
			if resp.status != http.StatusOK {
				t.Fatalf("answer = %d %s", resp.status, resp.body)
			}
			answers = append(answers, string(resp.body))
			if call := waitCall(t, stub); call.reference != reference {
				t.Errorf("the send got reference %q, want %q", call.reference, reference)
			}
		}
		if answers[0] != answers[1] {
			t.Errorf("the reference changed the answer from %s to %s", answers[0], answers[1])
		}
	}
	for _, headless := range []bool{false, true} {
		for path, body := range sendBodies {
			for _, version := range []string{"", "/v2"} {
				if version != "" && path == "/send_media_url_multiple" {
					continue
				}
				t.Run(fmt.Sprintf("%s%s headless %v", version, path, headless), func(t *testing.T) {
					check(t, func(reference string) *http.Request {
						field := ""
						if reference != "" {
							field = `,"reference":"` + reference + `"`
						}
						return jsonRequest(version+path, fmt.Sprintf(body, field), headless)
					})
				})
			}
		}
		t.Run(fmt.Sprintf("multipart headless %v", headless), func(t *testing.T) {
			check(t, func(reference string) *http.Request {
				fields := map[string]string{"to": "919876543210"}
				if reference != "" {
					fields["reference"] = reference
				}
				return multipartRequest(t, fields, "a.pdf", []byte("pdf"), headless)
			})
		})
	}
}

func TestBadReference(t *testing.T) {
	bad := map[string]string{
		"too long":     strings.Repeat("x", maxReferenceBytes+1),
		"line break":   `a\nb`,
		"delete":       `a\u007fb`,
		"C1 character": `a\u0085b`,
	}
	for name, reference := range bad {
		for path, body := range sendBodies {
			t.Run(name+path, func(t *testing.T) {
				stub := newStub()
				resp := do(t, newTestApp(t, stub), jsonRequest(path, fmt.Sprintf(body, `,"reference":"`+reference+`"`), false))
				if resp.status != http.StatusBadRequest || !strings.Contains(string(resp.body), "Invalid Reference") {
					t.Errorf("answer = %d %s, want 400", resp.status, resp.body)
				}
				assertNoCall(t, stub)
			})
		}
	}
	for name, reference := range map[string]string{"line break": "a\nb", "not UTF-8": "a\xffb"} {
		t.Run("multipart "+name, func(t *testing.T) {
			stub := newStub()
			resp := do(t, newTestApp(t, stub), multipartRequest(t, map[string]string{"to": "919876543210", "reference": reference}, "a.pdf", []byte("pdf"), false))
			if resp.status != http.StatusBadRequest {
				t.Errorf("answer = %d %s, want 400", resp.status, resp.body)
			}
			assertNoCall(t, stub)
			assertUploadDirEmpty(t)
		})
	}
	if got, err := parseReference(strings.Repeat("x", maxReferenceBytes)); err != nil || len(got) != maxReferenceBytes {
		t.Errorf("the longest reference is refused: %v", err)
	}
}

// Fiber reuses the memory of a form body. The reference is kept for days.
func TestReferenceKeepsItsValue(t *testing.T) {
	stub := newStub()
	app := newTestApp(t, stub)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
	t.Cleanup(func() { app.Shutdown() })
	client := &http.Client{Timeout: 5 * time.Second}
	for _, reference := range []string{"order-A", "order-B"} {
		resp, err := client.Post("http://"+listener.Addr().String()+"/send_message", "application/x-www-form-urlencoded",
			strings.NewReader("to=919876543210&msg=hi&reference="+reference))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("answer = %d", resp.StatusCode)
		}
	}
	if call := waitCall(t, stub); call.reference != "order-A" {
		t.Errorf("after the second request the first send holds %q", call.reference)
	}
}
