package psyncimport

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Systemctl disables user units with `systemctl --user`.
type Systemctl struct {
	// Command is the systemctl binary; empty is "systemctl".
	Command string
}

// Disable stops and disables a user unit. A unit systemd does not know is
// not an error: the machine never ran that daemon.
func (s Systemctl) Disable(ctx context.Context, unit string) (bool, error) {
	bin := s.Command
	if bin == "" {
		bin = "systemctl"
	}

	var out bytes.Buffer

	list := exec.CommandContext(ctx, bin, "--user", "list-unit-files", "--no-legend", unit)
	list.Stdout = &out

	// list-unit-files exits 1 when nothing matches, which is the answer
	// rather than a failure; an empty listing says the same.
	_ = list.Run()

	if strings.TrimSpace(out.String()) == "" {
		return false, nil
	}

	disable := exec.CommandContext(ctx, bin, "--user", "disable", "--now", unit)

	msg, err := disable.CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("systemctl --user disable --now %s: %w: %s",
			unit, err, strings.TrimSpace(string(msg)))
	}

	return true, nil
}
