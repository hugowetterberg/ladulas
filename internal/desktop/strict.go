package desktop

import (
	"slices"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

// Strict marks on the Secrets page (decision BP). A folder's mark is
// spelled with a trailing slash, "tt/prod/", and covers every secret below
// it; a secret's is its name.

// The words on a strict toggle, which is a lock (kit.StrictLock): strict,
// not strict, and strict with a lift asked for and waiting for a person.
// The waiting one is short because it sits in a row's column; the toast
// that goes with it (StrictLiftAsked) says the rest.
const (
	StrictLabel        = "Strict"
	NotStrictLabel     = "Not strict"
	StrictLiftingLabel = "Waiting…"
)

// StrictState is how one row stands under the marks.
type StrictState struct {
	// Target is what the toggle marks: the secret's name, or the folder's
	// path with a trailing slash.
	Target string
	// Own: the row carries a mark of its own, which the toggle shows and
	// can ask to lift.
	Own bool
	// Via is the folder mark above the row that makes it strict whatever
	// its own toggle says, empty when there is none.
	Via string
	// Addr is the Vault address for a row of the Vault view, whose Target
	// is then a Vault path; empty for a local:// secret's row.
	Addr string
}

// Strict reports whether the row is strict by any mark.
func (s StrictState) Strict() bool {
	return s.Own || s.Via != ""
}

// SecretStrict is a secret's standing.
func SecretStrict(marks frontend.StrictMarks, name string) StrictState {
	return strictState(marks, name)
}

// FolderStrict is a folder's standing; path has no trailing slash.
func FolderStrict(marks frontend.StrictMarks, path string) StrictState {
	return strictState(marks, path+"/")
}

func strictState(marks frontend.StrictMarks, target string) StrictState {
	st := StrictState{Target: target}

	if keystore.IsFolderMark(target) {
		st.Own = slices.Contains(marks.Folders, target)
	} else {
		st.Own = slices.Contains(marks.Names, target)
	}

	for _, by := range marks.CoveredBy(target) {
		if by != target && keystore.IsFolderMark(by) && (st.Via == "" || len(by) < len(st.Via)) {
			st.Via = by
		}
	}

	return st
}

// StrictLiftAsked is said when a lift goes to a person.
const StrictLiftAsked = "Lifting a strict mark is a decision: asked."

// StrictLiftRefused is said when a person did not approve a lift.
const StrictLiftRefused = "The strict mark stays: the lift was not approved."
