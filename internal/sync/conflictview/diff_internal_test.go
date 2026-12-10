package conflictview

import (
	"strings"
	"testing"
)

func TestUnifiedDiff(t *testing.T) {
	cases := []struct {
		name, a, b, want string
	}{
		{"equal", "x\ny\n", "x\ny\n", ""},
		{
			"change", "1\n2\n3\n", "1\ntwo\n3\n",
			"--- a\n+++ b\n@@ -1,3 +1,3 @@\n 1\n-2\n+two\n 3\n",
		},
		{
			"from nothing", "", "new\n",
			"--- a\n+++ b\n@@ -0,0 +1 @@\n+new\n",
		},
		{
			"to nothing", "old\n", "",
			"--- a\n+++ b\n@@ -1 +0,0 @@\n-old\n",
		},
		{
			"no final newline", "a\nb", "a\nc",
			"--- a\n+++ b\n@@ -1,2 +1,2 @@\n a\n-b\n\\ No newline at end of file\n+c\n\\ No newline at end of file\n",
		},
		{
			"two hunks",
			"1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n", "x\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\ny\n",
			"--- a\n+++ b\n@@ -1,4 +1,4 @@\n-1\n+x\n 2\n 3\n 4\n@@ -9,4 +9,4 @@\n 9\n 10\n 11\n-12\n+y\n",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := UnifiedDiff("a", c.a, "b", c.b); got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

// A diff beyond the edit-distance bound still says what changed.
func TestUnifiedDiffGivesUp(t *testing.T) {
	var a, b strings.Builder

	for i := range 3 * maxEditDistance {
		a.WriteString("a" + strings.Repeat("x", i%7) + "\n")
		b.WriteString("b" + strings.Repeat("y", i%5) + "\n")
	}

	got := UnifiedDiff("a", a.String(), "b", b.String())
	if strings.Count(got, "\n-a") != 3*maxEditDistance || strings.Count(got, "\n+b") != 3*maxEditDistance {
		t.Errorf("replacement diff: %d removed, %d added:\n%.300s",
			strings.Count(got, "\n-a"), strings.Count(got, "\n+b"), got)
	}
}

func TestIsBinary(t *testing.T) {
	for in, want := range map[string]bool{
		"plain text\n":       false,
		"utf-8: åäö ✓":       false,
		"nul\x00byte":        true,
		"\xff\xfe\xfd\xfcxx": true,
		// A rune cut off at the end of what was read.
		"cut " + string([]byte("✓")[:2]): false,
	} {
		if got := IsBinary([]byte(in)); got != want {
			t.Errorf("IsBinary(%q) = %v", in, got)
		}
	}
}
