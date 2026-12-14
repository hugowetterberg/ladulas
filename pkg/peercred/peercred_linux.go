//go:build linux

// Package peercred reads the credentials of the process on the other end of a
// unix socket.
//
// It is the local equivalent of the identity a remote peer proves with its key:
// it says which program is asking, for the prompt and for policy rules. It is
// never an authorization — anything running as the same user can arrange to
// look like anything else — but "which binary is asking for this signature" is
// most of what makes a local prompt readable.
package peercred

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Process reads SO_PEERCRED off a unix socket connection and fills in what /proc
// knows about the process on the other end.
//
// This is the local equivalent of the identity a remote peer proves with its
// key: it says which program is asking. It is context for the prompt and for
// policy rules, not an authorization — anything running as the same user can
// arrange to look like anything else.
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
		ucred    *unix.Ucred
		credsErr error
	)

	err = raw.Control(func(fd uintptr) {
		ucred, credsErr = unix.GetsockoptUcred(
			int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err != nil {
		return nil, fmt.Errorf("control socket: %w", err)
	}

	if credsErr != nil {
		return nil, fmt.Errorf("read peer credentials: %w", credsErr)
	}

	return describe(ucred.Pid, ucred.Uid, ucred.Gid), nil
}

// ProcessOf fills in what /proc knows about a process this one started,
// which needs no socket to say who it is: ladulasd names its own children
// this way (decision BO), since the channel to each is a pipe.
func ProcessOf(pid int32) (*ladulasv1.ClientProcess, error) {
	var st unix.Stat_t

	if err := unix.Stat(fmt.Sprintf("/proc/%d", pid), &st); err != nil {
		return nil, fmt.Errorf("find process %d: %w", pid, err)
	}

	return describe(pid, st.Uid, st.Gid), nil
}

// readStat parses /proc/<pid>/stat.
//
// The second field is the executable name in parentheses and may contain both
// spaces and parentheses, so the fields after it are found from the *last*
// closing parenthesis rather than by splitting the line. Everything after that
// is space separated: state, ppid, pgrp, session, tty_nr.
func readStat(pid int32) (procStat, bool) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procStat{}, false
	}

	end := strings.LastIndex(string(raw), ")")
	if end < 0 {
		return procStat{}, false
	}

	fields := strings.Fields(string(raw)[end+1:])
	if len(fields) < 5 {
		return procStat{}, false
	}

	parent, err := strconv.ParseInt(fields[1], 10, 32)
	if err != nil {
		return procStat{}, false
	}

	session, err := strconv.ParseInt(fields[3], 10, 32)
	if err != nil {
		return procStat{}, false
	}

	// A terminal this process cannot be described by is the same as none, which
	// is why an unreadable field is not a failure.
	tty, _ := strconv.ParseInt(fields[4], 10, 32)

	return procStat{
		parent:  int32(parent),
		session: int32(session),
		tty:     int32(tty),
	}, true
}

func processExecutable(pid int32) string {
	path, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return ""
	}

	return path
}

func processCommandLine(pid int32) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return ""
	}

	// /proc/*/cmdline separates arguments with NUL and ends with one.
	args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")

	line := strings.Join(args, " ")
	if len(line) > maxCommandLine {
		line = line[:maxCommandLine] + "…"
	}

	return line
}
