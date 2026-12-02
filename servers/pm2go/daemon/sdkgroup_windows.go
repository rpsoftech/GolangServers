//go:build windows

package daemon

import "errors"

// groupOf: Windows has no process groups in this sense; only the child's own
// pid matches.
func groupOf(int) (int, error) { return 0, errors.New("not supported") }
