package sdk

// Publish queues one raw protocol line for the daemon. It is the hook add-on
// packages (sdk/trace) use to send their own message types over the SDK's
// single connection. The line must be one JSON object ending in "\n" and at
// most 1 MB. Publish never blocks: it returns false, and the caller keeps or
// drops its data, when the app does not run under pm2go, the connection is
// down, or the outgoing queue is full.
func Publish(line []byte) bool {
	c := current()
	if c == nil || !c.connected.Load() || len(line) == 0 || len(line) > maxLine {
		return false
	}
	select {
	case c.pub <- line:
		return true
	default:
		return false
	}
}
