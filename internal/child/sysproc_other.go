//go:build !linux

package child

import "syscall"

// sysProcAttr is nothing outside Linux: a child notices its parent is gone
// when the channel closes.
func sysProcAttr() *syscall.SysProcAttr {
	return nil
}
