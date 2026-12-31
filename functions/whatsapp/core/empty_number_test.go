package whatsapp_core_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	whatsapp_config "github.com/rpsoftech/golang-servers/functions/whatsapp/config"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	"github.com/rpsoftech/golang-servers/interfaces"
	whatsapp_interfaces "github.com/rpsoftech/golang-servers/interfaces/whatsapp"
	whatsapp_server_apis "github.com/rpsoftech/golang-servers/servers/whatsapp-server/src/apis"
)

// The number in the config stays empty after a QR scan. An offline number must
// then get the answer of the send handler and not "logged out". The requests go
// through the real routes, because the token check and the handler decide it
// together.
func TestSendWithAnEmptyNumber(t *testing.T) {
	const token = "empty-number"
	whatsapp_core.UseTempLog(t, time.Now())
	oldConfig := whatsapp_config.WhatsappNumberConfigMap
	whatsapp_config.WhatsappNumberConfigMap = &whatsapp_interfaces.IServerConfig{
		Tokens: map[string]string{token: ""},
		JID:    map[string]string{},
	}
	t.Cleanup(func() {
		whatsapp_config.WhatsappNumberConfigMap = oldConfig
		whatsapp_core.ConnectionMap.Delete(token)
	})

	app := fiber.New(fiber.Config{
		ErrorHandler: func(c fiber.Ctx, err error) error {
			var answer *interfaces.RequestError
			if !errors.As(err, &answer) {
				return c.Status(http.StatusInternalServerError).SendString(err.Error())
			}
			return c.Status(answer.StatusCode).JSON(answer)
		},
	})
	app.Use(func(c fiber.Ctx) error {
		c.Locals(whatsapp_interfaces.REQ_LOCAL_NUMBER_KEY, token)
		return c.Next()
	})
	whatsapp_server_apis.AddApis(app.Group("/v1"))
	whatsapp_server_apis.AddV2Apis(app.Group("/v2"))

	const notSent = `{"911111111111":false}`
	type answer struct {
		status int
		text   string // the name of the error, or the body of a 200
	}
	for _, tc := range []struct {
		name         string
		status       int
		wasConnected bool
		v1, v2       answer
	}{
		{"reconnecting", whatsapp_core.StatusReconnecting, true,
			answer{http.StatusOK, notSent}, answer{http.StatusServiceUnavailable, "ERROR_CONNECTION_RECONNECTING"}},
		{"stopped", whatsapp_core.StatusStopped, true,
			answer{http.StatusOK, notSent}, answer{http.StatusConflict, "ERROR_CONNECTION_STOPPED"}},
		// Version 1 answers a number that was never online like one with a
		// number in the config: not initialized.
		{"never online, reconnecting", whatsapp_core.StatusReconnecting, false,
			answer{http.StatusNotFound, "ERROR_CONNECTION_NOT_INITIALIZED"}, answer{http.StatusServiceUnavailable, "ERROR_CONNECTION_RECONNECTING"}},
		{"never online, stopped", whatsapp_core.StatusStopped, false,
			answer{http.StatusNotFound, "ERROR_CONNECTION_NOT_INITIALIZED"}, answer{http.StatusConflict, "ERROR_CONNECTION_STOPPED"}},
		{"waits for a QR scan", whatsapp_core.StatusWaiting, false,
			answer{http.StatusUnauthorized, "ERROR_CONNECTION_LOGGED_OUT"}, answer{http.StatusUnauthorized, "ERROR_CONNECTION_LOGGED_OUT"}},
		{"logged out", whatsapp_core.StatusLoggedOut, true,
			answer{http.StatusUnauthorized, "ERROR_CONNECTION_LOGGED_OUT"}, answer{http.StatusUnauthorized, "ERROR_CONNECTION_LOGGED_OUT"}},
	} {
		whatsapp_core.ConnectionMap.Set(token, whatsapp_core.NewTestConnection(token, tc.status, tc.wasConnected))
		for version, want := range map[string]answer{"/v1": tc.v1, "/v2": tc.v2} {
			t.Run(tc.name+version, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, version+"/send_message", strings.NewReader(`{"to":["911111111111"],"msg":"hi"}`))
				req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
				resp, err := app.Test(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				got := answer{resp.StatusCode, string(body)}
				if resp.StatusCode != http.StatusOK {
					var failed interfaces.RequestError
					if err := json.Unmarshal(body, &failed); err != nil {
						t.Fatalf("answer = %d %s", resp.StatusCode, body)
					}
					got.text = failed.Name
				}
				if got != want {
					t.Errorf("answer = %+v, want %+v", got, want)
				}
			})
		}
	}
}
