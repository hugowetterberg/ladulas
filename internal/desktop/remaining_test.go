package desktop_test

import (
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

func TestRemaining(t *testing.T) {
	cases := map[time.Duration]string{
		-time.Second:                    "Expired",
		0:                               "Expired",
		30 * time.Second:                "Under a minute remaining",
		42*time.Minute + 59*time.Second: "42m remaining",
		time.Hour + 5*time.Minute:       "1h 5m remaining",
		76 * time.Hour:                  "3d 4h remaining",
	}

	for left, want := range cases {
		if got := desktop.Remaining(left); got != want {
			t.Errorf("Remaining(%v) = %q, want %q", left, got, want)
		}
	}
}

func TestLeft(t *testing.T) {
	made := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	ends := made.Add(2 * time.Hour)

	if got := desktop.Left(made, ends, made.Add(30*time.Minute)); got != 0.75 {
		t.Errorf("a quarter through, %v is left", got)
	}

	if got := desktop.Left(time.Time{}, ends, made); got != 1 {
		t.Errorf("with no start, %v is left", got)
	}

	if got := desktop.Left(made, ends, ends); got != 0 {
		t.Errorf("at the end, %v is left", got)
	}
}

func TestAgo(t *testing.T) {
	cases := map[time.Duration]string{
		3 * time.Second:  "now",
		42 * time.Second: "42 s",
		5 * time.Minute:  "5 min",
		3 * time.Hour:    "3 h",
		50 * time.Hour:   "2 d",
	}

	for since, want := range cases {
		if got := desktop.Ago(since); got != want {
			t.Errorf("Ago(%v) = %q, want %q", since, got, want)
		}
	}
}
