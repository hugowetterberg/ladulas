package desktopui

import "testing"

// The order of the evidence is the point: GTK_THEME, then an explicit
// color-scheme, then the GTK theme's name, then Fyne. The case that started
// it is a dark GTK theme with no color-scheme set.
func TestDarkBarFromWeighsTheEvidenceInOrder(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		shade barShade
		dark  bool
	}{
		{"no preference, dark GTK theme", barShade{haveScheme: true, scheme: schemeNoPreference, gtkTheme: "Arc-Dark"}, true},
		{"no preference, light GTK theme", barShade{haveScheme: true, scheme: schemeNoPreference, gtkTheme: "Adwaita"}, false},
		{"explicit dark over a light theme", barShade{haveScheme: true, scheme: schemeDark, gtkTheme: "Adwaita"}, true},
		{"explicit light over a dark theme", barShade{haveScheme: true, scheme: schemeLight, gtkTheme: "Arc-Dark"}, false},
		{"GTK_THEME over everything", barShade{envTheme: "Adwaita:dark", haveScheme: true, scheme: schemeLight}, true},
		{"GTK_THEME light over a dark scheme", barShade{envTheme: "Adwaita", haveScheme: true, scheme: schemeDark}, false},
		{"no portal, theme from settings.ini", barShade{gtkTheme: "Nordic-darker"}, true},
		{"nothing at all, Fyne decides", barShade{fyneDark: true}, true},
		{"nothing at all, Fyne says light", barShade{}, false},
	}

	for _, c := range cases {
		if got := darkBarFrom(c.shade); got != c.dark {
			t.Errorf("%s: dark = %v, want %v", c.name, got, c.dark)
		}
	}
}
