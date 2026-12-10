package identity_test

import (
	"errors"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/identity"
)

func TestParseID(t *testing.T) {
	for in, want := range map[string]string{
		"SHA256:abc/def+g": "SHA256:abc/def+g",
		"abc/def+g":        "SHA256:abc/def+g",
		" SHA256:abc ":     "SHA256:abc",
	} {
		got, err := identity.ParseID(in)
		if err != nil || got != want {
			t.Errorf("ParseID(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	for _, bad := range []string{"", "SHA256:", "a b", "SHA256:a:b"} {
		_, err := identity.ParseID(bad)
		if !errors.Is(err, identity.ErrInvalidID) {
			t.Errorf("ParseID(%q) = %v, want ErrInvalidID", bad, err)
		}
	}
}

func TestShort(t *testing.T) {
	if got := identity.Short("SHA256:ab/c+defgh", 6); got != "ab_c-d" {
		t.Errorf("Short = %q", got)
	}
}
