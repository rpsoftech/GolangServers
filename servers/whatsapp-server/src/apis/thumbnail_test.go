package whatsapp_server_apis

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	whatsapp_core "github.com/rpsoftech/golang-servers/functions/whatsapp/core"
	"github.com/rpsoftech/golang-servers/interfaces"
)

// thumbnailCall is what the core learns about the thumbnail of one send.
type thumbnailCall struct {
	thumbnail []byte
	decided   bool // the core must not make a thumbnail itself
}

type thumbnailStub struct {
	*stubSender
	thumbnails chan thumbnailCall
}

func (s *thumbnailStub) note(ctx context.Context, to []string) whatsapp_core.SendResults {
	thumbnail, decided := whatsapp_core.CallerThumbnail(ctx)
	s.thumbnails <- thumbnailCall{thumbnail, decided}
	return s.result(to)
}

func (s *thumbnailStub) SendMediaFileFromURL(ctx context.Context, to []string, _, _, _ string) whatsapp_core.SendResults {
	return s.note(ctx, to)
}

func (s *thumbnailStub) SendMediaFileBase64(ctx context.Context, to []string, _, _, _ string) whatsapp_core.SendResults {
	return s.note(ctx, to)
}

func (s *thumbnailStub) SendMediaFileWithPath(ctx context.Context, to []string, _, _, _ string) whatsapp_core.SendResults {
	return s.note(ctx, to)
}

func newThumbnailApp(t *testing.T) (*fiber.App, *thumbnailStub) {
	t.Helper()
	stub := &thumbnailStub{stubSender: newStub(), thumbnails: make(chan thumbnailCall, 4)}
	app := newTestApp(t, stub.stubSender)
	getConnection = func(string) (whatsappSender, bool) { return stub, true } // newTestApp puts it back
	return app, stub
}

func (s *thumbnailStub) wait(t *testing.T) thumbnailCall {
	t.Helper()
	select {
	case call := <-s.thumbnails:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("send was not called")
		return thumbnailCall{}
	}
}

func jpegThumbnail(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// mediaRequest builds a send with the given thumbnail; nil leaves it out.
type mediaRequest func(t *testing.T, version string, thumbnail []byte) *http.Request

func jsonMedia(path string, fields map[string]any) mediaRequest {
	return func(t *testing.T, version string, thumbnail []byte) *http.Request {
		body := map[string]any{"to": []string{"919876543210"}}
		for name, value := range fields {
			body[name] = value
		}
		if thumbnail != nil {
			body["thumbnail"] = base64.StdEncoding.EncodeToString(thumbnail)
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return jsonRequest(version+path, string(data), false)
	}
}

// uploadMedia sends the thumbnail as a file part, or as a base64 text field.
func uploadMedia(asText bool) mediaRequest {
	return func(t *testing.T, version string, thumbnail []byte) *http.Request {
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		form.WriteField("to", "919876543210")
		part, _ := form.CreateFormFile("file", "a.pdf")
		part.Write([]byte("hello"))
		if thumbnail != nil && asText {
			form.WriteField("thumbnail", base64.StdEncoding.EncodeToString(thumbnail))
		} else if thumbnail != nil {
			part, _ := form.CreateFormFile("thumbnail", "t.jpg")
			part.Write(thumbnail)
		}
		form.Close()
		req := httptest.NewRequest(http.MethodPost, version+"/send_media", &buf)
		req.Header.Set("Content-Type", form.FormDataContentType())
		return req
	}
}

func formMedia(t *testing.T, version string, thumbnail []byte) *http.Request {
	values := url.Values{"to": {"919876543210"}, "filename": {"a.pdf"}, "base64": {"aGVsbG8="}}
	if thumbnail != nil {
		values.Set("thumbnail", base64.StdEncoding.EncodeToString(thumbnail))
	}
	req := httptest.NewRequest(http.MethodPost, version+"/send_media_64", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func mediaRequests() map[string]mediaRequest {
	return map[string]mediaRequest{
		"base64":         jsonMedia("/send_media_64", map[string]any{"fileName": "a.pdf", "base64": "aGVsbG8="}),
		"url":            jsonMedia("/send_media_url", map[string]any{"url": "https://example.com/a.mp4"}),
		"form":           formMedia,
		"multipart":      uploadMedia(false),
		"multipart text": uploadMedia(true),
	}
}

func eachHeadless(t *testing.T, run func(t *testing.T, request mediaRequest, headless string)) {
	for name, request := range mediaRequests() {
		for _, headless := range []string{"false", "true"} {
			t.Run(name+" headless "+headless, func(t *testing.T) { run(t, request, headless) })
		}
	}
}

// Version 2 hands the caller's thumbnail to the core, and tells it to make none
// when there is none.
func TestV2Thumbnail(t *testing.T) {
	thumbnail := jpegThumbnail(t, 40, 30)
	eachHeadless(t, func(t *testing.T, request mediaRequest, headless string) {
		for _, want := range [][]byte{thumbnail, nil} {
			app, stub := newThumbnailApp(t)
			req := request(t, "/v2", want)
			req.Header.Set("Headless", headless)
			if resp := do(t, app, req); resp.status != http.StatusOK {
				t.Fatalf("got %d %s, want 200", resp.status, resp.body)
			}
			if call := stub.wait(t); !call.decided || !bytes.Equal(call.thumbnail, want) {
				t.Errorf("core got %d bytes (decided %v), want %d", len(call.thumbnail), call.decided, len(want))
			}
		}
	})
}

func assertThumbnailRefused(t *testing.T, app *fiber.App, stub *thumbnailStub, req *http.Request) {
	t.Helper()
	resp := do(t, app, req)
	if resp.status != http.StatusBadRequest || resp.errorCode(t) != interfaces.ERROR_INVALID_INPUT ||
		!strings.Contains(string(resp.body), "Invalid Thumbnail") {
		t.Errorf("got %d %s, want 400 Invalid Thumbnail", resp.status, resp.body)
	}
	if len(stub.thumbnails) != 0 {
		t.Error("the media was sent")
	}
	assertUploadDirEmpty(t)
}

func TestV2RefusesABadThumbnail(t *testing.T) {
	bad := map[string][]byte{
		"not a JPEG": []byte("not a picture"),
		"too large":  append(jpegThumbnail(t, 40, 30), make([]byte, whatsapp_core.MaxThumbnailBytes)...),
		"far too large": append(jpegThumbnail(t, 40, 30),
			make([]byte, 3*whatsapp_core.MaxThumbnailBytes)...),
		"too wide": jpegThumbnail(t, whatsapp_core.MaxThumbnailSide+1, 1),
	}
	eachHeadless(t, func(t *testing.T, request mediaRequest, headless string) {
		for reason, thumbnail := range bad {
			t.Run(reason, func(t *testing.T) {
				app, stub := newThumbnailApp(t)
				req := request(t, "/v2", thumbnail)
				req.Header.Set("Headless", headless)
				assertThumbnailRefused(t, app, stub, req)
			})
		}
	})
}

func TestV2RefusesAThumbnailThatIsNotBase64(t *testing.T) {
	for _, value := range []string{`"!!notbase64"`, `"data:image/jpeg;base64,/9j/"`, `123`} {
		for path, media := range map[string]string{
			"/v2/send_media_64":  `"fileName": "a.pdf", "base64": "aGVsbG8="`,
			"/v2/send_media_url": `"url": "https://example.com/a.pdf"`,
		} {
			for _, headless := range []bool{false, true} {
				app, stub := newThumbnailApp(t)
				body := `{"to": ["919876543210"], ` + media + `, "thumbnail": ` + value + `}`
				assertThumbnailRefused(t, app, stub, jsonRequest(path, body, headless))
			}
		}
	}
}

func TestV2EmptyThumbnailIsNone(t *testing.T) {
	for _, value := range []string{`""`, `null`} {
		app, stub := newThumbnailApp(t)
		body := `{"to": ["919876543210"], "fileName": "a.pdf", "base64": "aGVsbG8=", "thumbnail": ` + value + `}`
		if resp := do(t, app, jsonRequest("/v2/send_media_64", body, false)); resp.status != http.StatusOK {
			t.Fatalf("%s: got %d %s, want 200", value, resp.status, resp.body)
		}
		if call := stub.wait(t); !call.decided || call.thumbnail != nil {
			t.Errorf("%s: core got %q (decided %v), want none", value, call.thumbnail, call.decided)
		}
	}
}

// Version 1 ignores the field, whatever it holds, answers booleans and leaves
// the thumbnail to the core.
func TestV1IgnoresTheThumbnail(t *testing.T) {
	check := func(t *testing.T, req *http.Request) {
		t.Helper()
		app, stub := newThumbnailApp(t)
		resp := do(t, app, req)
		if want := `{"919876543210":true}`; resp.status != http.StatusOK || strings.TrimSpace(string(resp.body)) != want {
			t.Fatalf("got %d %s, want 200 %s", resp.status, resp.body, want)
		}
		if call := stub.wait(t); call.decided {
			t.Errorf("core got a thumbnail of %d bytes, want it to make its own", len(call.thumbnail))
		}
	}
	for name, request := range mediaRequests() {
		for _, thumbnail := range [][]byte{jpegThumbnail(t, 40, 30), []byte("not a picture"), nil} {
			t.Run(name, func(t *testing.T) { check(t, request(t, "", thumbnail)) })
		}
	}
	check(t, jsonRequest("/send_media_64", `{"to": ["919876543210"], "fileName": "a.pdf", "base64": "aGVsbG8=", "thumbnail": 123}`, false))
}
