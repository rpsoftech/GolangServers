//go:build !windows

package daemon

import (
	"io/fs"
	"syscall"
)

func fileUID(st fs.FileInfo) int { return int(st.Sys().(*syscall.Stat_t).Uid) }
