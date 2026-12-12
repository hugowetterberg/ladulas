package broker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
)

// The runner's defaults for a command that publishes no limit of its own.
const (
	DefaultCommandTimeout = 2 * time.Minute
	DefaultMaxOutputBytes = 256 << 10
)

// Stream names an output stream.
type Stream int

// The output streams.
const (
	Stdout Stream = iota + 1
	Stderr
)

// Sink receives a command's output as it is produced.
type Sink func(stream Stream, data []byte) error

// RunSpec is one run, its directory already resolved.
type RunSpec struct {
	Command string
	Args    []string
	// Cwd is where it runs; empty runs it in a scratch directory that is
	// removed when it exits.
	Cwd   string
	Stdin []byte
	// Timeout and MaxOutputBytes are the published limits; zero takes the
	// defaults.
	Timeout        time.Duration
	MaxOutputBytes int
	// Env is set over this process's environment: the command's
	// configured variables, secrets already resolved.
	Env map[string]string
}

// Exit is how a run ended.
type Exit struct {
	Code      int
	Truncated bool
	// Error is set when the command could not run or was killed. A non-zero
	// exit on its own is the command's answer and leaves it empty.
	Error string
}

// Run runs a command as this user, with this process's environment, writing
// its output to sink. There is no sandbox: the approval is the control, which
// is why the published set has to be curated — publishing bash would make
// every rule meaningless.
func Run(ctx context.Context, spec RunSpec, sink Sink) (Exit, error) {
	if spec.Command == "" {
		return Exit{}, errors.New("a run names no command")
	}

	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}

	maxOutput := spec.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = DefaultMaxOutputBytes
	}

	cwd := spec.Cwd

	// A command with nowhere to run gets a fresh, empty directory of its own.
	// The broker's own directory, or the home directory, would hand a command
	// run on an agent's behalf whatever happens to be lying there.
	if cwd == "" {
		scratch, err := os.MkdirTemp("", "ladulas-run-")
		if err != nil {
			return Exit{}, fmt.Errorf("create a scratch directory for %s: %w", spec.Command, err)
		}

		defer func() { _ = os.RemoveAll(scratch) }()

		cwd = scratch
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	//nolint:gosec // the command is a published one, approved for this run.
	cmd := exec.CommandContext(runCtx, spec.Command, spec.Args...)
	cmd.Dir = cwd
	cmd.Env = childEnv(spec.Env)
	cmd.WaitDelay = 5 * time.Second

	if len(spec.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(spec.Stdin)
	}

	guard := &sinkGuard{sink: sink, cancel: cancel}
	stdout := &cappedWriter{guard: guard, stream: Stdout, max: maxOutput}
	stderr := &cappedWriter{guard: guard, stream: Stderr, max: maxOutput}

	cmd.Stdout = stdout
	cmd.Stderr = stderr

	waitErr := cmd.Run()

	exit := Exit{Truncated: stdout.truncatedNow() || stderr.truncatedNow()}

	if err := guard.failure(); err != nil {
		return exit, fmt.Errorf("forward the output of %s: %w", spec.Command, err)
	}

	if waitErr == nil {
		return exit, nil
	}

	exit.Code = -1

	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		exit.Code = ee.ExitCode()
	}

	switch {
	case ctx.Err() != nil:
		exit.Error = fmt.Sprintf("%s was cancelled: %v", spec.Command, ctx.Err())
	case runCtx.Err() != nil:
		exit.Error = fmt.Sprintf("%s timed out after %s", spec.Command, timeout)
	case ee != nil:
	default:
		exit.Error = fmt.Sprintf("%s could not be run: %v", spec.Command, waitErr)
	}

	return exit, nil
}

// sinkGuard serialises both streams onto the sink and remembers the first
// failure, which means the caller is gone and the run is stopped.
type sinkGuard struct {
	sink   Sink
	cancel context.CancelFunc

	mu  sync.Mutex
	err error
}

func (g *sinkGuard) chunk(stream Stream, data []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.err != nil || g.sink == nil {
		return
	}

	if err := g.sink(stream, data); err != nil {
		g.err = err

		g.cancel()
	}
}

func (g *sinkGuard) failure() error {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.err
}

// cappedWriter forwards output until the cap and drops the rest with a flag.
// It always reports the whole write, so the command never sees a short one.
type cappedWriter struct {
	guard  *sinkGuard
	stream Stream
	max    int

	mu        sync.Mutex
	written   int
	truncated bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()

	room := min(w.max-w.written, len(p))
	if room < len(p) {
		w.truncated = true
	}

	room = max(room, 0)
	w.written += room

	w.mu.Unlock()

	if room > 0 {
		w.guard.chunk(w.stream, bytes.Clone(p[:room]))
	}

	return len(p), nil
}

func (w *cappedWriter) truncatedNow() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.truncated
}
