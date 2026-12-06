package utils

import "golang.org/x/sys/unix"

// prctl is a seam for tests; production always uses the real syscall.
var prctl = unix.Prctl

// ApplyTHPDisable sets PR_SET_THP_DISABLE for this process and its future
// children. False is a no-op, so an inherited THP setting is preserved.
func ApplyTHPDisable(disable bool) error {
	if !disable {
		return nil
	}
	return prctl(unix.PR_SET_THP_DISABLE, 1, 0, 0, 0)
}
