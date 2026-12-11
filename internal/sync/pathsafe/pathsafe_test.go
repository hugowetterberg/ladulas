package pathsafe_test

import (
	"errors"
	"io/fs"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

func TestCheckPathRejections(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		reason error
	}{
		{"empty", "", pathsafe.ErrEmpty},
		{"empty component", "a//b", pathsafe.ErrEmpty},
		{"absolute", "/etc/passwd", pathsafe.ErrAbsolute},
		{"trailing slash", "a/b/", pathsafe.ErrTrailingSlash},
		{"dotdot", "../x", pathsafe.ErrDotDot},
		{"inner dotdot", "a/../../x", pathsafe.ErrDotDot},
		{"dot", "a/./b", pathsafe.ErrDotDot},
		{"NUL", "a/b\x00c", pathsafe.ErrNUL},
		{"invalid UTF-8", "a/\xff\xfe", pathsafe.ErrInvalidUTF8},
		{"upper .GIT", ".GIT/hooks/pre-commit", pathsafe.ErrGitVariant},
		{"mixed .Git", "sub/.Git/config", pathsafe.ErrGitVariant},
		{"zero-width .git", ".gi\u200ct/hooks", pathsafe.ErrGitVariant},
		{"BOM .git", "\ufeff.git/config", pathsafe.ErrGitVariant},
		{"trailing ZWJ .git", ".git\u200d", pathsafe.ErrGitVariant},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := pathsafe.CheckPath(c.path)
			if err == nil {
				t.Fatalf("CheckPath(%q) accepted an unsafe path", c.path)
			}

			if !errors.Is(err, pathsafe.ErrUnsafe) {
				t.Errorf("error %v does not wrap ErrUnsafe", err)
			}

			if !errors.Is(err, c.reason) {
				t.Errorf("error %v is not %v", err, c.reason)
			}
		})
	}
}

func TestCheckPathAccepts(t *testing.T) {
	for _, p := range []string{
		"a",
		".git/config",
		".git/hooks/pre-commit",
		"src/main.go",
		"weird name with spaces/and\\backslash",
		"r\u00e4ksm\u00f6rg\u00e5s/\u00c4",
		".gitignore",
		".github/workflows/ci.yml",
		"..foo",
		"git",
	} {
		err := pathsafe.CheckPath(p)
		if err != nil {
			t.Errorf("CheckPath(%q): %v", p, err)
		}
	}
}

func TestCheckProjectName(t *testing.T) {
	bad := map[string]error{
		"":              pathsafe.ErrEmpty,
		"a/b":           pathsafe.ErrSeparator,
		"..":            pathsafe.ErrDotDot,
		".ladulas-sync": pathsafe.ErrReserved,
		".LADULAS-SYNC": pathsafe.ErrReserved,
		".psync":        pathsafe.ErrReserved,
		".PSYNC":        pathsafe.ErrReserved,
		".stfolder":     pathsafe.ErrReserved,
		".stversions":   pathsafe.ErrReserved,
		"x\x00":         pathsafe.ErrNUL,
		".GIT":          pathsafe.ErrGitVariant,
	}

	for name, reason := range bad {
		err := pathsafe.CheckProjectName(name)
		if !errors.Is(err, reason) {
			t.Errorf("CheckProjectName(%q) = %v, want %v", name, err, reason)
		}
	}

	for _, name := range []string{"psync", "photo-archive", "Notes"} {
		err := pathsafe.CheckProjectName(name)
		if err != nil {
			t.Errorf("CheckProjectName(%q): %v", name, err)
		}
	}
}

func TestCheckMode(t *testing.T) {
	for _, m := range []fs.FileMode{0, fs.ModeDir, fs.ModeSymlink} {
		err := pathsafe.CheckMode("x", m)
		if err != nil {
			t.Errorf("mode %v refused: %v", m, err)
		}
	}

	for _, m := range []fs.FileMode{
		fs.ModeSocket, fs.ModeNamedPipe, fs.ModeDevice,
		fs.ModeDevice | fs.ModeCharDevice, fs.ModeIrregular,
	} {
		err := pathsafe.CheckMode("x", m)
		if !errors.Is(err, pathsafe.ErrNotRegular) {
			t.Errorf("mode %v: got %v, want ErrNotRegular", m, err)
		}
	}
}

func TestFoldKey(t *testing.T) {
	nfc := "caf\u00e9"
	nfd := "cafe\u0301"

	if nfc == nfd {
		t.Fatal("test strings should differ byte-wise")
	}

	if pathsafe.FoldKey(nfc) != pathsafe.FoldKey(nfd) {
		t.Error("NFC and NFD spellings do not share a fold key")
	}

	if pathsafe.FoldKey("README.md") != pathsafe.FoldKey("readme.MD") {
		t.Error("case variants do not share a fold key")
	}

	if pathsafe.FoldKey("a") == pathsafe.FoldKey("b") {
		t.Error("distinct names share a fold key")
	}
}
