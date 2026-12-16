package desktop_test

import (
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

func TestDoNotDisturbEndsOnItsOwn(t *testing.T) {
	screen, desk := runDesktop(t, startDaemon(t))

	waitFor(t, "the desktop to attach", desk.Attached)

	desk.SetQuiet(time.Hour)

	quiet := desk.Tray().Quiet
	if !quiet.On || time.Until(quiet.Until) < 59*time.Minute {
		t.Fatalf("the tray says %+v after an hour was asked for", quiet)
	}

	desk.EndQuiet()

	if desk.Tray().Quiet.On {
		t.Fatal("do not disturb was still on after it was turned off")
	}

	desk.SetQuiet(50 * time.Millisecond)

	waitFor(t, "do not disturb to run out", func() bool {
		return !desk.Tray().Quiet.On
	})

	screen.mu.Lock()
	defer screen.mu.Unlock()

	if last := screen.trays[len(screen.trays)-1].v; last.Quiet.On {
		t.Error("the screen was last told do not disturb is on")
	}
}

func TestQuietLabels(t *testing.T) {
	want := []string{"For 30 minutes", "For an hour", "For 2 hours", "Until turned off"}

	for i, span := range desktop.QuietSpans {
		if got := desktop.QuietLabel(span); got != want[i] {
			t.Errorf("span %v is labelled %q, want %q", span, got, want[i])
		}
	}

	until := time.Date(2026, 12, 16, 14, 30, 0, 0, time.Local)

	if got := desktop.QuietTitle(desktop.Quiet{On: true, Until: until}); got != "Do not disturb — until 14:30" {
		t.Errorf("the title is %q", got)
	}
}
