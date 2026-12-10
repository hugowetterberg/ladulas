package appui

import (
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2/test"
)

// TestImportPsyncPreferences: psync's desktop preferences come across once,
// under the sync pages' prefixed keys, and psync's appearance does not
// override one Ladulås already has.
func TestImportPsyncPreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fyne", PsyncAppID, "preferences.json")
	must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	must(t, os.WriteFile(path, []byte(`{
		"appearance": "dark",
		"sidebar-width": 312.5,
		"activity-files": true,
		"activity-day": false,
		"activity-direction": 2
	}`), 0o600))

	a := test.NewTempApp(t)
	prefs := a.Preferences()

	copied, err := ImportPsyncPreferences(path, prefs)
	must(t, err)

	if !copied {
		t.Fatal("nothing was copied")
	}

	if got := prefs.String(prefAppearance); got != "dark" {
		t.Errorf("appearance = %q", got)
	}

	if got := prefs.Float(prefSidebarSize); got != 312.5 {
		t.Errorf("sidebar width = %v", got)
	}

	if !prefs.Bool(prefActivityFiles) || prefs.Bool(prefActivityDay) {
		t.Error("activity toggles not copied")
	}

	if got := prefs.Int(prefActivityDirection); got != 2 {
		t.Errorf("activity direction = %d", got)
	}

	if prefs.Float("sidebar-width") != 0 {
		t.Error("psync's unprefixed key was written")
	}

	// Once: a later change in psync's file is not brought across again.
	must(t, os.WriteFile(path, []byte(`{"sidebar-width": 200}`), 0o600))

	copied, err = ImportPsyncPreferences(path, prefs)
	must(t, err)

	if copied || prefs.Float(prefSidebarSize) != 312.5 {
		t.Error("imported a second time")
	}
}

// TestImportPsyncPreferencesKeepsLadulas: an appearance Ladulås already has
// wins, and a missing file is looked for once.
func TestImportPsyncPreferencesKeepsLadulas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preferences.json")

	a := test.NewTempApp(t)
	prefs := a.Preferences()

	copied, err := ImportPsyncPreferences(path, prefs)
	must(t, err)

	if copied || !prefs.Bool(PrefPsyncImported) {
		t.Fatalf("missing file: copied %v, recorded %v", copied, prefs.Bool(PrefPsyncImported))
	}

	prefs.SetBool(PrefPsyncImported, false)
	prefs.SetString(prefAppearance, "light")
	must(t, os.WriteFile(path, []byte(`{"appearance": "dark"}`), 0o600))

	_, err = ImportPsyncPreferences(path, prefs)
	must(t, err)

	if got := prefs.String(prefAppearance); got != "light" {
		t.Errorf("appearance = %q, want Ladulås's own", got)
	}
}
