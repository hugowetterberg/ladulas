package child

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Process is a started child, however it was started.
type Process struct {
	Pid int
	// In is the child's standard input, Out its standard output: the
	// channel. Err is its standard error: its log.
	In  io.WriteCloser
	Out io.ReadCloser
	Err io.ReadCloser
	// Wait blocks until the child has ended and returns its exit status;
	// -1 for one ended by a signal.
	Wait func() int
	// Kill ends it at once.
	Kill func()
}

// Launcher starts a child.
type Launcher func(ctx context.Context, spec Spec, env []string) (*Process, error)

// SelfExecutable is the executable a child is started from: this process's
// own. On Linux that is /proc/self/exe, which is the file this process was
// started from even after `make install` has replaced it on disk, so that a
// parent and a child are the same build by construction; a path would start
// whatever was installed since.
func SelfExecutable() (string, error) {
	if runtime.GOOS == "linux" {
		return "/proc/self/exe", nil
	}

	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find this executable: %w", err)
	}

	return path, nil
}

// ExecLauncher starts a child by running executable with the spec's
// arguments, its argv[0] the parent's own, and nothing open in it but the
// three pipes.
func ExecLauncher(executable string) Launcher {
	return func(_ context.Context, spec Spec, env []string) (*Process, error) {
		inR, inW, err := os.Pipe()
		if err != nil {
			return nil, fmt.Errorf("make a pipe: %w", err)
		}

		outR, outW, err := os.Pipe()
		if err != nil {
			closeAll(inR, inW)

			return nil, fmt.Errorf("make a pipe: %w", err)
		}

		errR, errW, err := os.Pipe()
		if err != nil {
			closeAll(inR, inW, outR, outW)

			return nil, fmt.Errorf("make a pipe: %w", err)
		}

		// Not CommandContext: the supervisor stops a child in order, and a
		// context that killed it would race that.
		cmd := exec.Command(executable, spec.Args...) //nolint:noctx // stopped by the supervisor
		cmd.Args[0] = argv0()
		cmd.Env = env
		cmd.Stdin = inR
		cmd.Stdout = outW
		cmd.Stderr = errW
		cmd.SysProcAttr = sysProcAttr()

		err = cmd.Start()

		// The child's ends are the child's now.
		closeAll(inR, outW, errW)

		if err != nil {
			closeAll(inW, outR, errR)

			return nil, fmt.Errorf("start %s: %w", spec.Name, err)
		}

		return &Process{
			Pid: cmd.Process.Pid,
			In:  inW,
			Out: outR,
			Err: errR,
			Wait: func() int {
				err := cmd.Wait()
				if err == nil {
					return 0
				}

				if exit, ok := errors.AsType[*exec.ExitError](err); ok {
					return exit.ExitCode()
				}

				return -1
			},
			Kill: func() {
				_ = cmd.Process.Kill()
			},
		}, nil
	}
}

func argv0() string {
	if len(os.Args) > 0 && os.Args[0] != "" {
		return os.Args[0]
	}

	return "ladulasd"
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// RunFunc is a child's work, given its link and its logger.
type RunFunc func(ctx context.Context, link *Link, log *slog.Logger) error

// InProcess starts each child as a goroutine running run over in-memory
// pipes, for tests that want ladulasd's children without building a
// binary. The goroutine is the child; Kill cancels it.
func InProcess(version string, run func(spec Spec) RunFunc) Launcher {
	return func(_ context.Context, spec Spec, _ []string) (*Process, error) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		errR, errW := io.Pipe()

		ctx, cancel := context.WithCancel(context.Background())

		done := make(chan int, 1)

		go func() {
			defer func() {
				_ = errW.Close()
			}()

			log := NewChildLogger(errW, slog.LevelDebug)

			link, err := Attach(inR, outW, LinkOptions{Name: spec.Name, Version: version, Logger: log})
			if err != nil {
				done <- 1

				return
			}

			ctx, stop := link.Context(ctx)
			err = run(spec)(ctx, link, log)

			stop()

			if err != nil {
				log.Error("the child stopped", "err", err)
			}

			_ = link.Close()

			done <- ExitStatus(err)
		}()

		return &Process{
			Pid: os.Getpid(),
			In:  inW,
			Out: outR,
			Err: errR,
			Wait: sync.OnceValue(func() int {
				return <-done
			}),
			Kill: func() {
				cancel()
				_ = inW.CloseWithError(errors.New("killed"))
				_ = outR.CloseWithError(errors.New("killed"))
			},
		}, nil
	}
}

// dropFromEnv is what a child does not inherit from ladulasd's environment:
// systemd's handles on the unit's main process, which are ladulasd's alone,
// and the journal stream, which is not the child's standard error.
var dropFromEnv = []string{
	"NOTIFY_SOCKET", "LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES",
	"WATCHDOG_PID", "WATCHDOG_USEC", "JOURNAL_STREAM", "LADULAS_UNLOCK",
}

// ChildEnv is the environment a child runs with: ladulasd's, which is the
// operator's under the unit — the broker runs published commands with it,
// as it did under a unit of its own — less systemd's handles on ladulasd,
// with extra added last so that it wins.
func ChildEnv(environ []string, extra ...string) []string {
	env := make([]string, 0, len(environ)+len(extra))

	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(dropFromEnv, name) {
			continue
		}

		if slices.ContainsFunc(extra, func(e string) bool {
			return strings.HasPrefix(e, name+"=")
		}) {
			continue
		}

		env = append(env, kv)
	}

	return append(env, extra...)
}
