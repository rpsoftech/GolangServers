//go:build windows

package daemon

import "net"

func listenUnixForTest(path string) (net.Listener, error) { return net.Listen("unix", path) }
func dialUnixForTest(path string) (net.Conn, error)       { return net.Dial("unix", path) }
