//go:build linux || darwin

package peercred

import (
	"os/user"
	"strconv"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// maxCommandLine caps how much of a process command line is kept. It ends up in
// prompts and in the audit log, and neither wants a megabyte of arguments.
const maxCommandLine = 512

func describe(pid int32, uid, gid uint32) *ladulasv1.ClientProcess {
	proc := &ladulasv1.ClientProcess{
		Pid: pid,
		Uid: uid,
		Gid: gid,
	}

	if u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10)); err == nil {
		proc.UserName = u.Username
	}

	proc.Executable = processExecutable(pid)
	proc.CommandLine = processCommandLine(pid)

	describeSession(proc, pid)

	return proc
}

// maxAncestry bounds the walk up the process tree. Nothing legible is more than
// a handful of steps from its session, and a tree this deep is a tree with
// something wrong with it.
const maxAncestry = 8

// describeSession fills in the session and the walk up to it (decision U).
//
// The session is the answer to "who is asking", and the ancestry is what makes
// the answer readable: the program at the socket is a helper — ssh, or
// ladulas-sign — and the interesting name is two or three steps above it.
//
// The walk stops at the session, deliberately, rather than at init. Walking to
// the top of the tree looks like it would name the application and does not: on
// a desktop it ends at the window manager or at whatever launched the terminal,
// which is the same answer for everything and tells nobody anything.
//
// Everything here is best effort. A process that exits while its ancestry is
// being read leaves a shorter chain, and a shorter chain costs a word in a
// prompt.
func describeSession(proc *ladulasv1.ClientProcess, pid int32) {
	stat, ok := readStat(pid)
	if !ok {
		return
	}

	proc.SessionId = stat.session

	// The caller may be the session itself: a daemon that set one up, or a
	// program a terminal ran in place of a shell. There is nothing between it and
	// its session, so the only thing left to look for is whatever created it.
	if pid == stat.session {
		describeCreator(proc, stat)

		return
	}

	// Otherwise the caller is already described, so the walk starts at its parent
	// and the chain holds what is above it.
	for at := stat.parent; at > 1 && len(proc.Ancestry) < maxAncestry; {
		above, ok := readStat(at)
		if !ok {
			return
		}

		leader := at == stat.session

		proc.Ancestry = append(proc.Ancestry, &ladulasv1.ProcessAncestor{
			Pid:           at,
			Executable:    processExecutable(at),
			CommandLine:   processCommandLine(at),
			SessionLeader: leader,
		})

		if !leader {
			at = above.parent

			continue
		}

		describeCreator(proc, above)

		return
	}
}

// describeCreator adds the process that opened a terminal session, and adds
// nothing for a session that has no terminal.
//
// That condition is the whole difference between naming the right thing and
// naming the window manager. A session with a controlling terminal is a window:
// its leader is the shell inside, and the name somebody recognises is the
// emulator that opened it — kitty, or tmux, or sshd. A session without one was
// made by a program that wanted its own, an editor or a daemon, and that program
// is the answer; its parent is i3 or an init, which is the same answer for
// everything on the desktop and names nothing.
func describeCreator(proc *ladulasv1.ClientProcess, leader procStat) {
	if leader.tty == 0 || leader.parent <= 1 {
		return
	}

	parent, ok := readStat(leader.parent)
	if !ok || parent.session == leader.session {
		return
	}

	proc.Ancestry = append(proc.Ancestry, &ladulasv1.ProcessAncestor{
		Pid:            leader.parent,
		Executable:     processExecutable(leader.parent),
		CommandLine:    processCommandLine(leader.parent),
		StartedSession: true,
	})
}

// procStat is what this package reads about a process: on Linux the fields
// of /proc/<pid>/stat, on macOS its kinfo_proc and session.
type procStat struct {
	parent  int32
	session int32
	// tty is the controlling terminal, zero when there is none. It says whether
	// a session is a terminal window or a program that made its own session.
	tty int32
}
