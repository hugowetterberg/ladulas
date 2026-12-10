package replica_test

import (
	"testing"

	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/replica"
)

func TestFilterMatches(t *testing.T) {
	t.Parallel()

	md := replica.Filter{}
	full := replica.Filter{Full: true}
	txt := replica.Filter{Include: []string{"*.txt", "Makefile"}}

	for _, c := range []struct {
		f    replica.Filter
		path string
		want bool
	}{
		{md, "README.md", true},
		{md, "docs/deep/guide.md", true},
		{md, "main.go", false},
		{md, ".git/description.md", false},
		{md, "sub/.git/info/notes.md", false},
		{full, "main.go", true},
		{full, ".git/config", false},
		{full, "a/../b.go", false},
		{full, "/etc/passwd", false},
		{full, "../up.md", false},
		{full, "", false},
		{txt, "notes.txt", true},
		{txt, "x/Makefile", true},
		{txt, "README.md", false},
	} {
		if got := c.f.Matches(c.path); got != c.want {
			t.Errorf("%+v matches %q: got %v, want %v", c.f, c.path, got, c.want)
		}
	}
}

func TestFilterSendsFilesOnly(t *testing.T) {
	t.Parallel()

	f := replica.Filter{Full: true}

	for kind, want := range map[peerv1.EntryKind]bool{
		peerv1.EntryKind_ENTRY_KIND_FILE:    true,
		peerv1.EntryKind_ENTRY_KIND_DIR:     false,
		peerv1.EntryKind_ENTRY_KIND_SYMLINK: false,
	} {
		if got := f.Sends(&peerv1.Entry{Path: "x", Kind: kind}); got != want {
			t.Errorf("sends a %v: got %v, want %v", kind, got, want)
		}

		if got := f.Sends(&peerv1.Entry{Path: "x", Kind: kind, Deleted: true}); got != want {
			t.Errorf("sends a deleted %v: got %v, want %v", kind, got, want)
		}
	}
}

func TestReplicaRefusesBadNames(t *testing.T) {
	t.Parallel()

	r, err := replica.Open(t.Context(), replica.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = r.Close() })

	for _, name := range []string{"", ".", "..", "a/b"} {
		if r.SetFull(t.Context(), "folder", name, true) == nil {
			t.Errorf("SetFull took project %q", name)
		}
	}

	_, err = r.Read(t.Context(), "folder", "p", "../../etc/passwd")
	if err == nil {
		t.Error("read a path outside the tree")
	}
}
