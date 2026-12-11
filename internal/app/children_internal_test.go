package app

import (
	"path/filepath"
	"testing"
)

// TestScratchInstanceStartsNoSync: an instance off the default data
// directory would start its sync process on the user's real sync state,
// since that lives under $XDG_STATE_HOME whatever --data-dir says. It starts
// one only when given a sync state directory of its own, and naming the
// default one does not count.
func TestScratchInstanceStartsNoSync(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("LADULAS_SYNC_STATE_DIR", "")

	own := filepath.Join(home, "scratch-sync")

	cases := []struct {
		name     string
		dataDir  string
		syncDir  string
		wantSync bool
		wantDir  string
	}{
		{"default data directory", "", "", true, ""},
		{"default data directory named", filepath.Join(home, "data", "ladulas", "."), "", true, ""},
		{"default data directory, own sync directory", "", own, true, own},
		{"scratch data directory", t.TempDir(), "", false, ""},
		{"scratch data directory, default sync directory named",
			t.TempDir(), filepath.Join(home, "state", "ladulas", "sync"), false, ""},
		{"scratch data directory, own sync directory", t.TempDir(), own, true, own},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &App{Config: Config{DataDir: tc.dataDir, SyncStateDir: tc.syncDir}.WithDefaults()}

			dir, ok := a.syncStateDir()
			if ok != tc.wantSync || dir != tc.wantDir {
				t.Errorf("syncStateDir() = %q, %v; want %q, %v", dir, ok, tc.wantDir, tc.wantSync)
			}
		})
	}

	t.Run("from the environment", func(t *testing.T) {
		t.Setenv("LADULAS_SYNC_STATE_DIR", own)

		a := &App{Config: Config{DataDir: t.TempDir()}.WithDefaults()}

		if dir, ok := a.syncStateDir(); !ok || dir != own {
			t.Errorf("syncStateDir() = %q, %v; want %q, true", dir, ok, own)
		}
	})
}
