package whatsapp_core_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofiber/fiber/v3"
	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	whatsapp_webhook "github.com/rpsoftech/golang-servers/functions/whatsapp/webhook"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	whatsapp_server_apis "github.com/rpsoftech/golang-servers/servers/whatsapp-server/src/apis"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	statusToken = "status-token"
	// perMessage makes a send to a few numbers last longer than the 3 seconds
	// a status waits. The clock of these tests is fake.
	perMessage = 5 * time.Second
	statusWait = 3 * time.Second
)

// statusCall is one status as the portal got it.
type statusCall struct {
	MessageID string `json:"message_id"`
	Status    string `json:"status"`
	Reference string `json:"reference"`
	To        string `json:"to"`
	body      string
	at        time.Time
}

// statusPortal answers the webhook calls without a network.
type statusPortal struct {
	mu    sync.Mutex
	calls []statusCall
}

func (p *statusPortal) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	call := statusCall{body: string(body), at: time.Now()}
	json.Unmarshal(body, &call)
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
}

func (p *statusPortal) got() []statusCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]statusCall(nil), p.calls...)
}

func delivered(kind types.ReceiptType, ids ...types.MessageID) *events.Receipt {
	other := types.NewJID("911111111111", types.DefaultUserServer)
	return &events.Receipt{
		MessageSource: types.MessageSource{Chat: other, Sender: other},
		MessageIDs:    ids, Timestamp: time.Now(), Type: kind,
	}
}

// statusTest runs a test with a fake clock on the real routes, the real send
// calls and the real dispatcher. send makes one request and returns its answer.
func statusTest(t *testing.T, run func(t *testing.T, portal *statusPortal, send func(path, body string, headless bool) string)) {
	whatsapp_core.UseTempLog(t, time.Now())
	oldConfig, oldTransport := whatsapp_config.WhatsappNumberConfigMap, http.DefaultTransport
	portal := &statusPortal{}
	whatsapp_config.WhatsappNumberConfigMap = &whatsapp_interfaces.IServerConfig{
		Tokens: map[string]string{statusToken: "919876543210"},
		JID:    map[string]string{},
	}
	connection := whatsapp_core.NewTestConnection(statusToken, 1, true)
	http.DefaultTransport = portal // after NewTestConnection, which copies the real one
	whatsapp_core.ConnectionMap.Set(statusToken, connection)
	t.Cleanup(func() {
		whatsapp_core.EventTap = nil
		whatsapp_core.ConnectionMap.Delete(statusToken)
		whatsapp_config.WhatsappNumberConfigMap, http.DefaultTransport = oldConfig, oldTransport
	})
	whatsapp_core.UseSlowClient(t, perMessage, func(id types.MessageID) {
		whatsapp_core.EventTap(connection, delivered(types.ReceiptTypeDelivered, id))
	})

	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		c.Locals(whatsapp_interfaces.REQ_LOCAL_NUMBER_KEY, statusToken)
		return c.Next()
	})
	whatsapp_server_apis.AddApis(app.Group("/v1"))
	whatsapp_server_apis.AddV2Apis(app.Group("/v2"))
	// The HTTP server starts a goroutine that never ends with its first
	// request. It must not belong to the test with the fake clock.
	if _, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil)); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		dispatcher := whatsapp_webhook.NewDispatcher(map[string]whatsapp_interfaces.WebhookConfig{
			statusToken: {PortalURL: "https://portal.example.com", Secret: "secret"},
		})
		defer dispatcher.Close(context.Background())
		whatsapp_core.EventTap = func(connection *whatsapp_core.WhatsappConnection, evt any) {
			dispatcher.HandleEvent(connection.Token, connection.PhoneNumber, evt)
		}
		run(t, portal, func(path, body string, headless bool) string {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
			if headless {
				req.Header.Set("Headless", "true")
			}
			resp, err := app.Test(req, fiber.TestConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			answer, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("answer = %d %s", resp.StatusCode, answer)
			}
			return string(answer)
		})
	})
}

// A send to many numbers lasts much longer than a status waits. No status may
// go out before the caller got the answer with the ids, plus the wait that
// gives it time to store them.
func TestNoStatusBeforeTheAnswerOfALongSend(t *testing.T) {
	statusTest(t, func(t *testing.T, portal *statusPortal, send func(string, string, bool) string) {
		start := time.Now()
		answer := send("/v2/send_message", `{"to":["911111111111","912222222222","913333333333"],"msg":"hi"}`, false)
		answered := time.Now()
		if lasted := answered.Sub(start); lasted <= statusWait {
			t.Fatalf("the send took %s, which proves nothing", lasted)
		}
		if want := `{"911111111111":"MSG-1","912222222222":"MSG-2","913333333333":"MSG-3"}`; answer != want {
			t.Fatalf("answer = %s, want %s", answer, want)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		calls := portal.got()
		if len(calls) != 6 {
			t.Fatalf("the portal got %d statuses, want sent and delivered of 3 messages: %+v", len(calls), calls)
		}
		for _, call := range calls {
			if early := call.at.Sub(answered); early < statusWait {
				t.Errorf("%s came %s after the answer, want at least %s", call.body, early, statusWait)
			}
			if strings.Contains(call.body, "reference") || strings.Contains(call.body, `"to"`) {
				t.Errorf("a send without a reference gave %s", call.body)
			}
		}
	})
}

// A headless send answers no ids. The reference and the number say which
// message a status is about, also when the receipt comes hours later.
func TestReferenceOfAHeadlessSend(t *testing.T) {
	statusTest(t, func(t *testing.T, portal *statusPortal, send func(string, string, bool) string) {
		answer := send("/v1/send_message", `{"to":["911111111111","+912222222222"],"msg":"hi","reference":"order-7"}`, true)
		if answer != `{"success":true}` {
			t.Fatalf("answer = %s", answer)
		}
		time.Sleep(5 * time.Hour)
		connection, _ := whatsapp_core.ConnectionMap.Get(statusToken)
		whatsapp_core.EventTap(connection, delivered(types.ReceiptTypeRead, "MSG-2"))
		time.Sleep(time.Minute)
		synctest.Wait()

		got := map[string]string{}
		for _, call := range portal.got() {
			if call.Reference != "order-7" {
				t.Errorf("no reference in %s", call.body)
			}
			got[call.To] += call.Status + " "
		}
		if len(got) != 2 || got["911111111111"] != "sent delivered " || got["912222222222"] != "sent delivered read " {
			t.Errorf("statuses per number = %v", got)
		}
	})
}

// Audio with a text goes out as two messages. Both belong to the send.
func TestReferenceOfAudioWithAText(t *testing.T) {
	statusTest(t, func(t *testing.T, portal *statusPortal, send func(string, string, bool) string) {
		send("/v1/send_media_64", `{"to":["911111111111"],"msg":"listen","fileName":"a.mp3","base64":"AAAA","reference":"order-8"}`, false)
		time.Sleep(time.Minute)
		synctest.Wait()
		ids := map[string]bool{}
		for _, call := range portal.got() {
			if call.Reference != "order-8" || call.To != "911111111111" {
				t.Errorf("no reference or number in %s", call.body)
			}
			ids[call.MessageID] = true
		}
		if len(ids) != 2 {
			t.Errorf("statuses for messages %v, want the audio and the text", ids)
		}
	})
}
