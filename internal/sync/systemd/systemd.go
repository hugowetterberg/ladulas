// Package systemd holds psync's systemd integration: the user unit it ships,
// and readiness notification for Type=notify units.
package systemd

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"text/template"
)

//go:embed psync.service
var unitTemplate string

// ExitIncompatibleState is the exit status the daemon uses when it refuses
// its state, such as a database schema newer than it knows. The unit stops
// restarting on it.
const ExitIncompatibleState = 3

// UnitOptions fills in the user unit.
type UnitOptions struct {
	// Exec is the absolute path of the psync binary.
	Exec string
	// GlobalArgs are passed before the "daemon" subcommand, as in
	// "--state-dir=/x".
	GlobalArgs []string
	// Environment holds KEY=value assignments for the service.
	Environment []string
}

// WriteUnit writes the systemd user unit for the daemon.
func WriteUnit(w io.Writer, opts UnitOptions) error {
	if opts.Exec == "" {
		return errors.New("no executable path for the unit")
	}

	words := append([]string{opts.Exec}, opts.GlobalArgs...)

	words = append(words, "daemon")
	for i, word := range words {
		words[i] = quote(word)
	}

	env := make([]string, len(opts.Environment))
	for i, e := range opts.Environment {
		env[i] = quote(e)
	}

	t := template.Must(template.New("unit").Parse(unitTemplate))

	err := t.Execute(w, map[string]any{
		"ExecStart":   strings.Join(words, " "),
		"Environment": env,
	})
	if err != nil {
		return fmt.Errorf("render unit: %w", err)
	}

	return nil
}

// quote quotes a word for a unit file when it needs it. Percent signs are
// doubled so that systemd does not expand them as specifiers.
func quote(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")

	if s != "" && !strings.ContainsAny(s, " \t\"'\\$;") {
		return s
	}

	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`)

	return `"` + r.Replace(s) + `"`
}

// Notify sends a state such as "READY=1" to the service manager. Outside a
// Type=notify unit (no NOTIFY_SOCKET) it does nothing.
func Notify(state string) error {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return nil
	}

	// A leading @ names a socket in the abstract namespace.
	if strings.HasPrefix(socket, "@") {
		socket = "\x00" + socket[1:]
	}

	conn, err := net.DialUnix("unixgram", nil,
		&net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return fmt.Errorf("connect to notify socket: %w", err)
	}

	defer func() { _ = conn.Close() }()

	_, err = conn.Write([]byte(state))
	if err != nil {
		return fmt.Errorf("notify service manager: %w", err)
	}

	return nil
}
