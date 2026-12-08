package desktop

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// One desktop application per session, and a second launch handing over.
//
// A second one is worse than a duplicate. It registers a second approver on
// the control socket, so every prompt arrives twice; and under Wails it was a
// remote GApplication whose window could never be created at all — a tray icon
// whose every item did nothing. So the first process listens on a socket in
// the session's runtime directory, and a second one that finds it there asks
// the first to show its window and exits.

// SingleSocket is the socket's name under $XDG_RUNTIME_DIR.
const SingleSocket = "ladulas/desktop.sock"

// singleDial bounds the second process's whole conversation with the first.
const singleDial = 2 * time.Second

// ErrNoRuntimeDir is returned when the session has no runtime directory to
// put the socket in.
var ErrNoRuntimeDir = errors.New("XDG_RUNTIME_DIR is not set")

// SinglePath is where the socket lives in this session.
func SinglePath() (string, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return "", ErrNoRuntimeDir
	}

	return filepath.Join(dir, SingleSocket), nil
}

// Single is the first process's claim on the session.
type Single struct {
	listener net.Listener
	show     func(Route)
	log      *slog.Logger
	wg       sync.WaitGroup
}

// Claim makes this process the session's desktop application, or hands over
// to the one that already is.
//
// When another answers, it is asked to show route and Claim returns nil and
// false: this process has nothing left to do. Otherwise it returns the claim,
// and show is called with every route a later launch asks for, from the
// claim's own goroutine. A nil logger is slog.Default.
func Claim(
	path string, route Route, show func(Route), log *slog.Logger,
) (*Single, bool, error) {
	if log == nil {
		log = slog.Default()
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, fmt.Errorf("make the socket's directory: %w", err)
	}

	// Twice, because two launches at once can both find nothing and race to
	// listen: the loser finds the winner on its second look.
	for range 2 {
		handed, err := handOver(path, route, log)
		if err != nil {
			return nil, false, err
		}

		if handed {
			return nil, false, nil
		}

		single, err := listen(path, show, log)
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}

		if err != nil {
			return nil, false, err
		}

		return single, true, nil
	}

	return nil, false, fmt.Errorf("claim %s: another process holds it and does not answer", path)
}

// handOver asks the process at path to show route, and reports whether there
// was one. A socket file nobody is listening on is what a process that died
// leaves behind, and is taken away.
func handOver(path string, route Route, log *slog.Logger) (bool, error) {
	conn, err := net.DialTimeout("unix", path, singleDial)

	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case errors.Is(err, syscall.ECONNREFUSED):
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("remove the stale socket: %w", err)
		}

		return false, nil
	case err != nil:
		return false, fmt.Errorf("ask the running desktop to show itself: %w", err)
	}

	defer closeConn(conn, log)

	if err := conn.SetDeadline(time.Now().Add(singleDial)); err != nil {
		return false, fmt.Errorf("set the handover's deadline: %w", err)
	}

	if _, err := io.WriteString(conn, "show "+encodeRoute(route)+"\n"); err != nil {
		return false, fmt.Errorf("ask the running desktop to show itself: %w", err)
	}

	answer, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false, fmt.Errorf("read the running desktop's answer: %w", err)
	}

	if strings.TrimSpace(answer) != "ok" {
		return false, fmt.Errorf("the running desktop answered %q", strings.TrimSpace(answer))
	}

	return true, nil
}

func listen(path string, show func(Route), log *slog.Logger) (*Single, error) {
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen for later launches: %w", err)
	}

	single := &Single{listener: listener, show: show, log: log}

	single.wg.Go(single.serve)

	return single, nil
}

func (s *Single) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}

		s.answer(conn)
	}
}

// answer is one later launch. It is answered before the window is shown, so
// that the launch can exit without waiting on the toolkit.
func (s *Single) answer(conn net.Conn) {
	defer closeConn(conn, s.log)

	if err := conn.SetDeadline(time.Now().Add(singleDial)); err != nil {
		s.log.Debug("could not set a handover's deadline", "error", err.Error())

		return
	}

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		s.log.Debug("a later launch said nothing", "error", err.Error())

		return
	}

	name, ok := strings.CutPrefix(strings.TrimSpace(line), "show ")
	if !ok {
		if _, err := io.WriteString(conn, "unknown\n"); err != nil {
			s.log.Debug("could not refuse a launch that spoke nonsense",
				"error", err.Error())
		}

		return
	}

	if _, err := io.WriteString(conn, "ok\n"); err != nil {
		s.log.Debug("could not answer a later launch", "error", err.Error())

		return
	}

	s.show(decodeRoute(name))
}

// Close gives the session up: no more handovers, and the socket gone.
func (s *Single) Close() error {
	err := s.listener.Close()

	s.wg.Wait()

	if err != nil {
		return fmt.Errorf("stop listening for later launches: %w", err)
	}

	return nil
}

// A route travels as name and id separated by a space, which neither has
// trouble with: names are the constants above and ids are base64,
// hexadecimal or UUIDs.
func encodeRoute(route Route) string {
	if route.ID == "" {
		return route.Name
	}

	return route.Name + " " + route.ID
}

func decodeRoute(text string) Route {
	name, id, _ := strings.Cut(text, " ")
	if name == "" {
		return Home
	}

	return Route{Name: name, ID: id}
}

// closeConn closes a connection that is done with either way, so a close
// that fails has nothing left to lose and is only worth a debug line.
func closeConn(conn net.Conn, log *slog.Logger) {
	if err := conn.Close(); err != nil {
		log.Debug("could not close a handover connection", "error", err.Error())
	}
}
