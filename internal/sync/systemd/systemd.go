// Package systemd holds ladulas-sync's systemd integration: readiness
// notification for a Type=notify unit, and the exit status that stops it
// restarting. The unit itself is contrib/ladulas-sync.service.
package systemd

import (
	_ "embed"
	"fmt"
	"net"
	"os"
	"strings"
)

// ExitIncompatibleState is the exit status the daemon uses when it refuses
// its state, such as a database schema newer than it knows. The unit stops
// restarting on it.
const ExitIncompatibleState = 3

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
