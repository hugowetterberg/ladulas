package filesync

import "testing"

// The paths an agent machine's update to is held, and the ones it is not:
// the entries that make git run something, at any depth, including the
// hooks and info directories themselves, which a symlink could replace.
func TestHoldable(t *testing.T) {
	held := []string{
		".git/config",
		".git/hooks",
		".git/hooks/pre-commit",
		".git/hooks/sub/script",
		".git/info",
		".git/info/attributes",
		"sub/repo/.git/config",
		"sub/repo/.git/hooks",
	}

	for _, p := range held {
		if !Holdable(p) {
			t.Errorf("%s is not held", p)
		}
	}

	free := []string{
		".git",
		".git/description",
		".git/config/x",
		".githooks/pre-commit",
		"hooks/pre-commit",
		"config",
		"src/.gitignore",
	}

	for _, p := range free {
		if Holdable(p) {
			t.Errorf("%s is held", p)
		}
	}
}
