package keystore

import (
	"errors"
	"slices"
	"sort"
	"strings"
)

// Strict secrets (decision BP).
//
// A strict local:// secret is one a person decides every resolution of: an
// allow rule does not answer a request that names it, and deny rules still
// do. A mark is on a folder ("prod/", covering every secret below it at any
// depth) or on one secret by name. The marks are in the store beside the
// secrets, sealed with them.
//
// Marking takes effect at once and needs nobody, since it only ever sends
// more to a person. Lifting a mark is a decided request (REQUEST_KIND_STRICT_LIFT)
// that the daemon puts to a person before calling UnmarkStrict; this package
// does not decide, it keeps the marks.

// LocalScheme is the prefix of a reference to a local:// secret.
const LocalScheme = "local://"

// ErrNotStrict is UnmarkStrict asked to lift a mark that is not there.
var ErrNotStrict = errors.New("keystore: no such strict mark")

// StrictMarks are the strict folders and names.
type StrictMarks struct {
	// Folders end in "/".
	Folders []string
	Names   []string
}

// IsFolderMark reports whether a mark names a folder: it ends in "/".
func IsFolderMark(target string) bool {
	return strings.HasSuffix(target, "/")
}

// Covers reports whether name is strict under these marks.
func (m StrictMarks) Covers(name string) bool {
	return len(m.CoveredBy(name)) > 0
}

// CoveredBy is every mark that makes name strict: its own, and each folder
// above it.
func (m StrictMarks) CoveredBy(name string) []string {
	var by []string

	for _, folder := range m.Folders {
		if strings.HasPrefix(name, folder) {
			by = append(by, folder)
		}
	}

	if slices.Contains(m.Names, name) {
		by = append(by, name)
	}

	return by
}

// StrictReferences is the references among refs that name a strict local://
// secret. A reference is as an env file spells it inside the braces,
// "local://prod/db", or with them; anything but local:// is never strict here
// (strict Vault paths are not decided yet).
//
// It is the check both a secret resolution and anything else that hands
// over configured secrets — an MCP session, a command's env — make before
// letting a rule answer.
func (m StrictMarks) StrictReferences(refs []string) []string {
	var strict []string

	for _, ref := range refs {
		ref = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(ref), "{{"), "}}")

		name, ok := strings.CutPrefix(strings.TrimSpace(ref), LocalScheme)
		if !ok {
			continue
		}

		if m.Covers(name) && !slices.Contains(strict, ref) {
			strict = append(strict, ref)
		}
	}

	return strict
}

// StrictMarks returns the marks.
func (v *Vault) StrictMarks() StrictMarks {
	v.mu.RLock()
	defer v.mu.RUnlock()

	if v.doc == nil {
		return StrictMarks{}
	}

	return StrictMarks{
		Folders: slices.Clone(v.doc.GetStrictFolders()),
		Names:   slices.Clone(v.doc.GetStrictNames()),
	}
}

// IncludesStrict reports whether any of refs names a strict local:// secret.
func (v *Vault) IncludesStrict(refs []string) bool {
	return len(v.StrictMarks().StrictReferences(refs)) > 0
}

// MarkStrict marks a secret, or a folder when target ends in "/", strict. A
// mark that is already there is left as it is.
func (v *Vault) MarkStrict(target string) error {
	if err := validStrictTarget(target); err != nil {
		return err
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.doc == nil {
		return ErrSealedVault
	}

	list := &v.doc.StrictNames
	if IsFolderMark(target) {
		list = &v.doc.StrictFolders
	}

	if slices.Contains(*list, target) {
		return nil
	}

	*list = append(*list, target)
	sort.Strings(*list)

	return v.save()
}

// UnmarkStrict lifts a mark. The caller has had a person approve it; see the
// package comment above.
func (v *Vault) UnmarkStrict(target string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.doc == nil {
		return ErrSealedVault
	}

	list := &v.doc.StrictNames
	if IsFolderMark(target) {
		list = &v.doc.StrictFolders
	}

	i := slices.Index(*list, target)
	if i < 0 {
		return ErrNotStrict
	}

	*list = slices.Delete(*list, i, i+1)

	return v.save()
}

func validStrictTarget(target string) error {
	switch {
	case target == "" || target == "/":
		return errors.New("a strict mark names a secret or a folder")
	case strings.HasPrefix(target, "/"):
		return errors.New("a secret's name does not start with /")
	case strings.Contains(target, "{{") || strings.Contains(target, "}}"):
		return errors.New("a secret's name cannot contain {{ or }}")
	case strings.TrimSpace(target) != target:
		return errors.New("a secret's name has no leading or trailing space")
	}

	return nil
}
