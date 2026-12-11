package command

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckOldUnits: doctor finds an old unit's file, and a drop-in
// directory left behind on its own, whose settings no child has any more.
func TestCheckOldUnits(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)

	if c := checkOldUnits(); c != nil {
		t.Fatalf("a clean machine has a finding: %s", c.found)
	}

	units := filepath.Join(config, "systemd", "user")

	dropIn := filepath.Join(units, "ladulas-broker.service.d")
	if err := os.MkdirAll(dropIn, 0o700); err != nil {
		t.Fatal(err)
	}

	c := checkOldUnits()
	if c == nil || !strings.Contains(c.found, dropIn) {
		t.Fatalf("a drop-in directory left behind was not found: %v", c)
	}

	unit := filepath.Join(units, "ladulas-sync.service")
	if err := os.WriteFile(unit, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	c = checkOldUnits()
	if c == nil || !strings.Contains(c.found, unit) || !strings.Contains(c.found, dropIn) {
		t.Fatalf("the unit file and the drop-in were not both found: %v", c)
	}
}
