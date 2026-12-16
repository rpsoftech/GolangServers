package common

import "strings"

// MaxStopCommand is the longest stop_command accepted.
const MaxStopCommand = 4096

// checkStopCommand validates stop_command. It is refused on a monitor-only
// entry, which pm2go never stops, so a typo cannot silently do nothing.
var checkStopCommand = eachApp(func(a AppConfig) []Problem {
	if a.StopCommand == "" {
		return nil
	}
	switch {
	case strings.TrimSpace(a.StopCommand) == "":
		return bad("stop_command", "must not be blank")
	case len(a.StopCommand) > MaxStopCommand:
		return bad("stop_command", "is longer than %d characters", MaxStopCommand)
	case strings.ContainsRune(a.StopCommand, 0):
		return bad("stop_command", "must not contain a NUL byte")
	case a.IsMonitor():
		return bad("stop_command", "is not used with monitor_only or monitor_service (pm2go never stops that process)")
	}
	return nil
})

func init() { RegisterValidator(checkStopCommand) }
