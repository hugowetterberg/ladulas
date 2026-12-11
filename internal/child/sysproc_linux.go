//go:build linux

package child

import "syscall"

// sysProcAttr has the kernel stop a child whose parent dies without
// stopping it — killed, say — so that no sync process outlives the ladulasd
// that routed its calls.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
