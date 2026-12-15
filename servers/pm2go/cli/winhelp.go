package cli

import (
	"runtime"
	"strings"
)

// hiddenCtrlBreakCmd is the helper the daemon runs on Windows to send
// CTRL_BREAK_EVENT to a child (see daemon/ctrlbreak_windows.go).
const hiddenCtrlBreakCmd = "__ctrlbreak"

// helpText is the usage text for goos. Windows hosts do not see what they
// cannot do: systemd units (`startup --user`, --delegate), the shared socket
// (--listen, --wait-ready) and uid and gid. See docs/knowledge-base/pm2go-windows.md.
func helpText(goos, text string) string {
	if goos != "windows" {
		return text
	}
	var out []string
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "  startup [daemon|hub]"):
			l = "  startup                 register the Windows service (elevated shell)"
		case strings.HasPrefix(l, "  startup status"):
			l = "  startup status          show the Windows service state"
		case strings.HasPrefix(l, "  unstartup"):
			l = "  unstartup               remove the Windows service"
		case strings.HasPrefix(l, "  --listen "):
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func usageText() string { return helpText(runtime.GOOS, usage) }
