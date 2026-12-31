package whatsapp_core

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
)

// Errors of whatsmeow belong on stderr, and its lines below min stay out also
// when the server writes DEBUG.
func TestClientLogKeepsTheLevel(t *testing.T) {
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	var out, errOut bytes.Buffer
	slog.SetDefault(levellog.New(&out, &errOut, slog.LevelDebug))

	log := clientLog{"Client", slog.LevelWarn}.Sub("Socket")
	log.Debugf("one")
	log.Infof("two")
	log.Warnf("three %d", 3)
	log.Errorf("four %d", 4)

	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, `level=WARN msg="[Client/Socket] three 3"`) {
		t.Errorf("stdout: %s", got)
	}
	if got := errOut.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, `level=ERROR msg="[Client/Socket] four 4"`) {
		t.Errorf("stderr: %s", got)
	}
}
