//go:build !windows

package cli

func winServiceInstall(winServiceSpec) error { return errNotWindows }
func winServiceRemove(string) error          { return errNotWindows }
func winServiceStatusCmd(string) error       { return errNotWindows }

// runsAsWindowsService is always false off Windows.
func runsAsWindowsService() bool { return false }

func runWindowsService(string, func(stop <-chan struct{}) error) error { return errNotWindows }
