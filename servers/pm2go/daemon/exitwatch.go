package daemon

import "time"

const exitPollInterval = 500 * time.Millisecond

// pollExit returns a channel that is closed when the pid is gone: not running,
// a zombie, or running with another start time (the pid was reused).
func pollExit(pid int, start string) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		for processAlive(pid) {
			if st, err := procStartTime(pid); err != nil || st != start {
				return
			}
			time.Sleep(exitPollInterval)
		}
	}()
	return ch
}

// settledCmdline reads the command line of a process that was just started.
// A shell may still replace itself with its last command (exec optimisation)
// right after it started, so read until two reads agree.
func settledCmdline(pid int) string {
	prev, _ := procCmdline(pid)
	for i := 0; i < 20; i++ {
		time.Sleep(3 * time.Millisecond)
		cur, _ := procCmdline(pid)
		if cur == prev {
			return cur
		}
		prev = cur
	}
	return prev
}
