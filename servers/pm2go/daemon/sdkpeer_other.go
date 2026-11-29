//go:build !linux && !darwin

package daemon

import "net"

// peerPID is not available here: the SDK server falls back to the pid the
// app states in its hello message (see pm2go-sdk-protocol.md).
func peerPID(*net.UnixConn) (int, bool) { return 0, false }
