package desktopui

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/godbus/dbus/v5"
)

// Which glyph the tray gets: dark for a light bar, inverted for a dark one.
//
// The bar's colour is not something a StatusNotifierItem can ask about, so
// this is a guess from what the desktop declares, and the freedesktop
// `color-scheme` is the declaration made for exactly this — Fyne reads it,
// and so do GTK 4, Firefox and Chromium. But it is new, and a desktop set
// up before it existed is dark by its GTK theme alone: on 2026-12-15 a box
// with Arc-Dark, Qogir-Dark icons and a dark Waybar reported "no preference",
// and the tray drew a navy glyph on a dark brown bar. The other tray icons
// on that bar were right without knowing anything — they are named theme
// icons the bar looks up, which Fyne's tray cannot send (fyne.io/systray
// hardcodes IconName to ""), or pixmaps drawn light for every bar.
//
// So when color-scheme says nothing, the GTK theme's name is the answer —
// the same thing the named icons were keyed on. Only an explicit preference
// overrides it, and only GTK_THEME, which overrides it for GTK itself,
// overrides that.

const (
	portalDest      = "org.freedesktop.portal.Desktop"
	portalPath      = "/org/freedesktop/portal/desktop"
	portalSettings  = "org.freedesktop.portal.Settings"
	appearanceSpace = "org.freedesktop.appearance"
	interfaceSpace  = "org.gnome.desktop.interface"
)

// Values of org.freedesktop.appearance color-scheme.
const (
	schemeNoPreference uint32 = 0
	schemeDark         uint32 = 1
	schemeLight        uint32 = 2
)

// barShade is what the desktop said, for darkBarFrom.
type barShade struct {
	// envTheme is GTK_THEME, empty when unset.
	envTheme string
	// scheme is color-scheme, and haveScheme whether it could be read.
	scheme     uint32
	haveScheme bool
	// gtkTheme is the GTK theme's name, empty when none could be read.
	gtkTheme string
	// fyneDark is Fyne's own answer, for a desktop with no portal at all.
	fyneDark bool
}

// darkBarFrom decides. It is a function of what was read so that the order
// of the evidence can be tested without a desktop.
func darkBarFrom(s barShade) bool {
	if s.envTheme != "" {
		return darkThemeName(s.envTheme)
	}

	if s.haveScheme {
		switch s.scheme {
		case schemeDark:
			return true
		case schemeLight:
			return false
		}
	}

	if s.gtkTheme != "" {
		return darkThemeName(s.gtkTheme)
	}

	return s.fyneDark
}

// darkThemeName says whether a GTK theme's name declares it dark:
// Adwaita-dark, Arc-Dark, Nordic-darker, or GTK_THEME's Adwaita:dark.
func darkThemeName(name string) bool {
	return strings.Contains(strings.ToLower(name), "dark")
}

// readBarShade gathers the evidence. A missing session bus or portal is not
// an error: it leaves the fields empty and Fyne's answer stands.
func readBarShade(fyneDark bool) barShade {
	s := barShade{envTheme: os.Getenv("GTK_THEME"), fyneDark: fyneDark}

	if conn, err := dbus.ConnectSessionBus(); err == nil {
		defer func() { _ = conn.Close() }()

		portal := conn.Object(portalDest, portalPath)

		var scheme dbus.Variant
		if portal.Call(portalSettings+".ReadOne", 0, appearanceSpace, "color-scheme").Store(&scheme) == nil {
			s.scheme, s.haveScheme = scheme.Value().(uint32)
		}

		var theme dbus.Variant
		if portal.Call(portalSettings+".ReadOne", 0, interfaceSpace, "gtk-theme").Store(&theme) == nil {
			s.gtkTheme, _ = theme.Value().(string)
		}
	}

	if s.gtkTheme == "" {
		s.gtkTheme = settingsIniTheme()
	}

	return s
}

// settingsIniTheme is gtk-theme-name from the user's GTK settings, GTK 4's
// first, for a desktop whose portal does not carry the GTK settings.
func settingsIniTheme() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}

	for _, version := range []string{"gtk-4.0", "gtk-3.0"} {
		if name := iniValue(filepath.Join(dir, version, "settings.ini"), "gtk-theme-name"); name != "" {
			return name
		}
	}

	return ""
}

func iniValue(path, key string) string {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return ""
	}

	defer func() { _ = f.Close() }()

	lines := bufio.NewScanner(f)

	for lines.Scan() {
		k, v, ok := strings.Cut(lines.Text(), "=")
		if ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}

	return ""
}

// watchBarShade calls changed whenever the portal says the colour scheme or
// the GTK theme moved, until ctx is done. Without a session bus it watches
// nothing, and Fyne's own settings listener is what is left.
func watchBarShade(ctx context.Context, changed func()) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return
	}

	err = conn.AddMatchSignal(
		dbus.WithMatchObjectPath(portalPath),
		dbus.WithMatchInterface(portalSettings),
		dbus.WithMatchMember("SettingChanged"),
	)
	if err != nil {
		_ = conn.Close()

		return
	}

	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)

	go func() {
		defer func() { _ = conn.Close() }()

		for {
			select {
			case <-ctx.Done():
				return
			case sig, ok := <-signals:
				if !ok {
					return
				}

				if len(sig.Body) < 2 {
					continue
				}

				space, _ := sig.Body[0].(string)
				key, _ := sig.Body[1].(string)

				if (space == appearanceSpace && key == "color-scheme") ||
					(space == interfaceSpace && key == "gtk-theme") {
					changed()
				}
			}
		}
	}()
}
