package whatsapp_logging

import (
	"bytes"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
)

func TestFailureLoggerLeavesOutGoodRequests(t *testing.T) {
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	for level, want := range map[slog.Level][]string{
		slog.LevelInfo:  {"/bad", "/error"},
		slog.LevelDebug: {"/good", "/bad", "/error"},
	} {
		slog.SetDefault(levellog.New(io.Discard, io.Discard, level))
		var out bytes.Buffer
		app := fiber.New()
		app.Use(NewFailureLoggerTo(&out))
		app.Get("/good", func(c fiber.Ctx) error { return c.SendString("ok") })
		app.Get("/bad", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusConflict) })
		app.Get("/error", func(c fiber.Ctx) error { return io.ErrUnexpectedEOF })
		for _, path := range []string{"/good", "/bad", "/error"} {
			if _, err := app.Test(httptest.NewRequest("GET", path, nil)); err != nil {
				t.Fatal(err)
			}
		}
		if got := strings.Count(out.String(), "\n"); got != len(want) {
			t.Errorf("%s: %d lines, want %d: %s", level, got, len(want), out.String())
		}
		for _, path := range want {
			if !strings.Contains(out.String(), path) {
				t.Errorf("%s: no line for %s", level, path)
			}
		}
	}
}
