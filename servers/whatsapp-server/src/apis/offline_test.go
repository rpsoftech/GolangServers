package whatsapp_server_apis

import (
	"net/http"
	"testing"

	"github.com/rpsoftech/golang-servers/interfaces"
)

// For a number that is offline, /v1 keeps its answer: 200 with false per
// number. Only /v2 answers an error.
func TestSendOfAnOfflineNumber(t *testing.T) {
	bodies := map[string]string{
		"/send_message":   `{"to":["` + notSentNumber + `"],"msg":"hi"}`,
		"/send_media_64":  `{"to":["` + notSentNumber + `"],"fileName":"a.pdf","base64":"aGVsbG8="}`,
		"/send_media_url": `{"to":["` + notSentNumber + `"],"url":"https://example.com/a.pdf"}`,
	}
	for path, body := range bodies {
		for _, offline := range []*interfaces.RequestError{
			{StatusCode: http.StatusServiceUnavailable, Code: interfaces.ERROR_CONNECTION_RECONNECTING},
			{StatusCode: http.StatusConflict, Code: interfaces.ERROR_CONNECTION_STOPPED},
		} {
			stub := newStub()
			stub.offlineErr = offline
			app := newTestApp(t, stub)

			v1 := do(t, app, jsonRequest(path, body, false))
			if want := `{"` + notSentNumber + `":false}`; v1.status != http.StatusOK || string(v1.body) != want {
				t.Errorf("/v1%s = %d %s, want 200 %s", path, v1.status, v1.body, want)
			}
			waitCall(t, stub)
			if headless := do(t, app, jsonRequest(path, body, true)); headless.status != http.StatusOK {
				t.Errorf("/v1%s headless = %d %s, want 200", path, headless.status, headless.body)
			}
			waitCall(t, stub)

			v2 := do(t, app, jsonRequest("/v2"+path, body, false))
			if v2.status != offline.StatusCode || v2.errorCode(t) != offline.Code {
				t.Errorf("/v2%s = %d %s, want %d with code %d", path, v2.status, v2.body, offline.StatusCode, offline.Code)
			}
			assertNoCall(t, stub)
		}
	}
}
