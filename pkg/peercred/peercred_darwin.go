package peercred

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/sys/unix"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Process reads the peer of a unix socket on macOS: its pid from
// LOCAL_PEERPID and its credentials from LOCAL_PEERCRED, with the rest from
// the kernel's process table (kinfo_proc and kern.procargs2), which is what
// /proc is on Linux.
func Process(conn net.Conn) (*ladulasv1.ClientProcess, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, errors.New("not a unix socket connection")
	}

	raw, err := unixConn.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("get raw connection: %w", err)
	}

	var (
		pid      int
		cred     *unix.Xucred
		credsErr error
	)

	err = raw.Control(func(fd uintptr) {
		pid, credsErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		if credsErr != nil {
			return
		}

		cred, credsErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	})
	if err != nil {
		return nil, fmt.Errorf("control socket: %w", err)
	}

	if credsErr != nil {
		return nil, fmt.Errorf("read peer credentials: %w", credsErr)
	}

	return describe(int32(pid), cred.Uid, groupOf(cred.Ngroups, cred.Groups)), nil //nolint:gosec // a pid fits
}

// ProcessOf describes a process this one started, from the process table:
// ladulasd names its own children this way (decision BO).
func ProcessOf(pid int32) (*ladulasv1.ClientProcess, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil {
		return nil, fmt.Errorf("find process %d: %w", pid, err)
	}

	if kp.Proc.P_pid != pid {
		return nil, fmt.Errorf("find process %d: no such process", pid)
	}

	cred := kp.Eproc.Ucred

	return describe(pid, cred.Uid, groupOf(cred.Ngroups, cred.Groups)), nil
}

func groupOf(n int16, groups [16]uint32) uint32 {
	if n <= 0 {
		return 0
	}

	return groups[0]
}

// noDevice is NODEV, what kinfo_proc has for a process with no
// controlling terminal.
const noDevice = -1

// readStat reads a process's parent, session and controlling terminal.
func readStat(pid int32) (procStat, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil || kp.Proc.P_pid != pid {
		return procStat{}, false
	}

	session, err := unix.Getsid(int(pid))
	if err != nil {
		return procStat{}, false
	}

	tty := kp.Eproc.Tdev
	if tty == noDevice {
		tty = 0
	}

	return procStat{
		parent:  kp.Eproc.Ppid,
		session: int32(session), //nolint:gosec // a pid fits
		tty:     tty,
	}, true
}

// procArgs reads kern.procargs2: the argument count, the executable's path,
// padding, then the arguments, all NUL-terminated.
func procArgs(pid int32) (string, []string) {
	raw, err := unix.SysctlRaw("kern.procargs2", int(pid))
	if err != nil || len(raw) < 4 {
		return "", nil
	}

	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	rest := raw[4:]

	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return "", nil
	}

	exe := string(rest[:end])
	rest = bytes.TrimLeft(rest[end:], "\x00")

	args := make([]string, 0, argc)

	for len(args) < argc && len(rest) > 0 {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			args = append(args, string(rest))

			break
		}

		args = append(args, string(rest[:end]))
		rest = rest[end+1:]
	}

	return exe, args
}

func processExecutable(pid int32) string {
	exe, _ := procArgs(pid)

	return exe
}

func processCommandLine(pid int32) string {
	_, args := procArgs(pid)

	line := strings.Join(args, " ")
	if len(line) > maxCommandLine {
		line = line[:maxCommandLine] + "…"
	}

	return line
}
