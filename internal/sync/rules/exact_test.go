package rules_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/rules"
)

func TestExactPattern(t *testing.T) {
	for _, p := range []string{"data/big.bin", "odd [1]/a*b?.bin", `back\slash`, "trailing  "} {
		pat, err := rules.ParsePattern(rules.ExactPattern(p))
		if err != nil {
			t.Errorf("%q: %v", p, err)

			continue
		}

		if !pat.Match(p, false) {
			t.Errorf("pattern for %q does not match it", p)
		}

		if pat.Match(p+"x", false) || pat.Match("x"+p, false) {
			t.Errorf("pattern for %q matches more", p)
		}
	}
}
