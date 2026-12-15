//go:build windows

package daemon

import "errors"

func freeBytes(dir string) (uint64, error) { return 0, errors.New("not supported") }

func supervised() bool { return false }

func checkUnitKillMode() error { return nil }

// execSelf: over-the-air updates are Linux only; Apply refuses elsewhere.
func execSelf(exe string) error { return errors.New("restart by exec is not supported on windows") }

func reapAdopted(pid int) { forgetJob(pid) }
