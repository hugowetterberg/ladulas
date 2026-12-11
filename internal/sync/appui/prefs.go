package appui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"fyne.io/fyne/v2"
)

// PsyncAppID was psync's desktop application's Fyne ID, which named the
// directory its preferences were kept in.
const PsyncAppID = "se.wetterberg.psync"

// PrefPsyncImported is set once psync's preferences have been looked for,
// whether or not there were any, so they are brought across once.
const PrefPsyncImported = "sync-psync-preferences-imported"

// prefAppearance is the appearance, psync's key and Ladulås's alike
// (kit.PrefAppearance).
const prefAppearance = "appearance"

// PsyncPreferencesPath is where psync's desktop application kept its
// preferences: Fyne's per-app directory under the user's configuration
// directory.
func PsyncPreferencesPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the configuration directory: %w", err)
	}

	return filepath.Join(dir, "fyne", PsyncAppID, "preferences.json"), nil
}

// psyncKey is one of psync's preferences and where it goes.
type psyncKey struct {
	from, to string
	kind     string
}

// psyncKeys are the preferences brought across. The sync pages' own keys
// gained a "sync-" prefix, since they now share the app's preferences with
// Ladulås's screens. psync's sidebar width is not brought across: the
// pages have no sidebar of their own.
var psyncKeys = []psyncKey{
	{"activity-files", prefActivityFiles, "bool"},
	{"activity-day", prefActivityDay, "bool"},
	{"activity-direction", prefActivityDirection, "int"},
}

// ImportPsyncPreferences brings psync's desktop preferences, read from the
// file at path, into to, once: it does nothing when PrefPsyncImported is
// set, and sets it after looking, so a missing file is looked for only
// once. It reports whether anything was copied. It only reads path.
//
// psync's appearance becomes the application's only when Ladulås has none
// of its own: the window is Ladulås's, and a choice made there wins.
func ImportPsyncPreferences(path string, to fyne.Preferences) (bool, error) {
	if to.Bool(PrefPsyncImported) {
		return false, nil
	}

	raw, err := os.ReadFile(path) //nolint:gosec // A path this process chose.
	if errors.Is(err, fs.ErrNotExist) {
		to.SetBool(PrefPsyncImported, true)

		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read psync's preferences: %w", err)
	}

	var from map[string]any

	if err := json.Unmarshal(raw, &from); err != nil {
		return false, fmt.Errorf("parse psync's preferences: %w", err)
	}

	copied := false

	if ap, ok := from[prefAppearance].(string); ok && to.String(prefAppearance) == "" {
		to.SetString(prefAppearance, ap)

		copied = true
	}

	for _, k := range psyncKeys {
		switch v := from[k.from].(type) {
		case float64:
			if k.kind == "int" {
				to.SetInt(k.to, int(v))
			} else {
				to.SetFloat(k.to, v)
			}

			copied = true
		case bool:
			to.SetBool(k.to, v)

			copied = true
		}
	}

	to.SetBool(PrefPsyncImported, true)

	return copied, nil
}
