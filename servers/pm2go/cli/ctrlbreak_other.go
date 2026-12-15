//go:build !windows

package cli

import "errors"

func cmdCtrlBreak([]string) error { return errors.New("__ctrlbreak is only used on Windows") }
