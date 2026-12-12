package keystore

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// Strict Vault paths (decision BP, step 5).
//
// A Vault mark is the local mark's counterpart for vault:// references: a
// folder ("secret/prod/", covering every path below it) or a whole path
// ("secret/prod/db"), scoped to the Vault address it was set for. A path is
// spelled with its mount and without the scheme or a field. Ladulås holds no
// token that may list Vault, so what it can offer to mark is what it has
// seen: every successful resolution of a vault:// reference records the
// address and the path, here, sealed with the marks.

// VaultScheme is the prefix of a reference to a Vault secret.
const VaultScheme = "vault://"

// MaxSeenVaultPaths caps the seen paths. Past it the path read longest ago
// goes first; a path that drops out comes back the next time it is read.
const MaxSeenVaultPaths = 2000

// seenRefresh is how stale a seen path's time may grow before a read of it
// is written down again. Without it every resolution would rewrite the
// store, which is a re-encryption of everything in it.
const seenRefresh = time.Hour

// VaultMark is a strict mark on a Vault path.
type VaultMark struct {
	// Addr is the normalised Vault address.
	Addr string
	// Path is normalised; a folder ends in "/".
	Path string
}

// IsFolder reports whether the mark covers a folder.
func (m VaultMark) IsFolder() bool {
	return strings.HasSuffix(m.Path, "/")
}

// Ref is the mark as a reference is spelled, "vault://secret/prod/".
func (m VaultMark) Ref() string {
	return VaultScheme + m.Path
}

// Covers reports whether the mark makes path at addr strict. An empty addr
// is an address no configuration names, which every mark covers: matching it
// against one address only would let an alias of a marked server step round
// the mark.
func (m VaultMark) Covers(addr, path string) bool {
	if addr != "" && addr != m.Addr {
		return false
	}

	if m.IsFolder() {
		return strings.HasPrefix(path, m.Path)
	}

	return path == m.Path
}

// SeenVaultPath is a Vault path a resolution here has read.
type SeenVaultPath struct {
	Addr     string
	Path     string
	LastSeen time.Time
}

// NormalizeVaultAddr is the form an address is compared in: scheme and host
// lower case, no default port, no trailing slash. Something that does not
// parse as a URL is only trimmed.
func NormalizeVaultAddr(addr string) string {
	addr = strings.TrimSpace(addr)

	u, err := url.Parse(addr)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimRight(addr, "/")
	}

	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)

	switch scheme {
	case "https":
		host = strings.TrimSuffix(host, ":443")
	case "http":
		host = strings.TrimSuffix(host, ":80")
	}

	return scheme + "://" + host + strings.TrimRight(u.Path, "/")
}

// NormalizeVaultPath is a mark's target in the form it is kept: without
// braces, the scheme or a "#field", with doubled slashes collapsed and no
// leading slash. A trailing slash, which makes it a folder, is kept.
//
// A ".field" is not stripped: in a path a person types, it cannot be told
// apart from a dot in a secret's name. [VaultRefPath] strips it from a
// reference, where the resolver's rule says which dot is the field's.
func NormalizeVaultPath(target string) string {
	target = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(target), "{{"), "}}")
	target = strings.TrimPrefix(strings.TrimSpace(target), VaultScheme)

	if before, _, ok := strings.Cut(target, "#"); ok {
		target = before
	}

	for strings.Contains(target, "//") {
		target = strings.ReplaceAll(target, "//", "/")
	}

	return strings.TrimPrefix(target, "/")
}

// VaultRefPath is the path a vault:// reference reads, without its field:
// "vault://secret/prod/db.password" reads "secret/prod/db". The field is
// after a "#" when there is one, and otherwise after the last dot, which is
// how the resolver splits it. ok is false for anything but a vault://
// reference with a path.
func VaultRefPath(ref string) (string, bool) {
	ref = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(ref), "{{"), "}}")
	ref = strings.TrimSpace(ref)

	rest, ok := strings.CutPrefix(ref, VaultScheme)
	if !ok {
		return "", false
	}

	if !strings.Contains(rest, "#") {
		if i := strings.LastIndex(rest, "."); i >= 0 {
			rest = rest[:i]
		}
	}

	path := NormalizeVaultPath(rest)
	if path == "" || !strings.Contains(path, "/") || strings.HasSuffix(path, "/") {
		return "", false
	}

	return path, true
}

// VaultCoveredBy is every Vault mark that makes path at addr strict.
func (m StrictMarks) VaultCoveredBy(addr, path string) []VaultMark {
	var by []VaultMark

	for _, mark := range m.Vault {
		if mark.Covers(addr, path) {
			by = append(by, mark)
		}
	}

	return by
}

// StrictReferencesAt is StrictReferences with the Vault address the vault://
// references among refs resolve against. An empty addr is an address the
// configuration does not name, and a mark at any address covers it.
func (m StrictMarks) StrictReferencesAt(addr string, refs []string) []string {
	addr = NormalizeVaultAddr(addr)

	var strict []string

	for _, ref := range refs {
		ref = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(ref), "{{"), "}}"))

		var covered bool

		if name, ok := strings.CutPrefix(ref, LocalScheme); ok {
			covered = m.Covers(name)
		} else if path, ok := VaultRefPath(ref); ok {
			covered = len(m.VaultCoveredBy(addr, path)) > 0
		}

		if covered && !slices.Contains(strict, ref) {
			strict = append(strict, ref)
		}
	}

	return strict
}

func vaultMarksOf(doc *storepb.StoreDocument) []VaultMark {
	var out []VaultMark

	for _, m := range doc.GetStrictVaultMarks() {
		out = append(out, VaultMark{Addr: m.GetVaultAddr(), Path: m.GetPath()})
	}

	return out
}

// MarkVaultStrict marks a Vault path, or a folder when it ends in "/",
// strict at addr. Both are normalised first; a mark that is already there is
// left as it is.
func (v *Vault) MarkVaultStrict(addr, path string) error {
	mark, err := validVaultMark(addr, path)
	if err != nil {
		return err
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.doc == nil {
		return ErrSealedVault
	}

	if slices.Contains(vaultMarksOf(v.doc), mark) {
		return nil
	}

	v.doc.StrictVaultMarks = append(v.doc.StrictVaultMarks, &storepb.StrictVaultMark{
		VaultAddr: mark.Addr, Path: mark.Path,
	})

	slices.SortFunc(v.doc.StrictVaultMarks, func(a, b *storepb.StrictVaultMark) int {
		if c := strings.Compare(a.GetVaultAddr(), b.GetVaultAddr()); c != 0 {
			return c
		}

		return strings.Compare(a.GetPath(), b.GetPath())
	})

	return v.save()
}

// UnmarkVaultStrict lifts a Vault mark. The caller has had a person approve
// it, as for UnmarkStrict.
func (v *Vault) UnmarkVaultStrict(addr, path string) error {
	mark := VaultMark{Addr: NormalizeVaultAddr(addr), Path: NormalizeVaultPath(path)}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.doc == nil {
		return ErrSealedVault
	}

	i := slices.IndexFunc(v.doc.GetStrictVaultMarks(), func(m *storepb.StrictVaultMark) bool {
		return m.GetVaultAddr() == mark.Addr && m.GetPath() == mark.Path
	})
	if i < 0 {
		return ErrNotStrict
	}

	v.doc.StrictVaultMarks = slices.Delete(v.doc.StrictVaultMarks, i, i+1)

	return v.save()
}

func validVaultMark(addr, path string) (VaultMark, error) {
	mark := VaultMark{Addr: NormalizeVaultAddr(addr), Path: NormalizeVaultPath(path)}

	u, err := url.Parse(mark.Addr)

	switch {
	case mark.Addr == "":
		return mark, errors.New("a Vault mark is scoped to a Vault address, and none was given or configured")
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "":
		return mark, fmt.Errorf("%q is not a Vault address: it is an http or https URL", addr)
	case mark.Path == "" || mark.Path == "/":
		return mark, errors.New("a Vault mark names a path or a folder, starting with its mount")
	case strings.Contains(mark.Path, "{{") || strings.Contains(mark.Path, "}}"):
		return mark, errors.New("a Vault path cannot contain {{ or }}")
	case strings.TrimSpace(mark.Path) != mark.Path:
		return mark, errors.New("a Vault path has no leading or trailing space")
	}

	return mark, nil
}

// SeeVaultPaths records that a resolution read paths at addr. A path seen
// before has its time moved on only once it is an hour stale, so that a busy
// resolver does not rewrite the store on every read; past MaxSeenVaultPaths
// the path read longest ago goes. It is a no-op while sealed.
func (v *Vault) SeeVaultPaths(addr string, paths []string, now time.Time) error {
	addr = NormalizeVaultAddr(addr)
	if addr == "" || len(paths) == 0 {
		return nil
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.doc == nil {
		return nil
	}

	changed := false

	for _, raw := range paths {
		path := NormalizeVaultPath(raw)
		if path == "" || strings.HasSuffix(path, "/") {
			continue
		}

		i := slices.IndexFunc(v.doc.GetSeenVaultPaths(), func(s *storepb.SeenVaultPath) bool {
			return s.GetVaultAddr() == addr && s.GetPath() == path
		})

		if i >= 0 {
			seen := v.doc.SeenVaultPaths[i]
			if now.Sub(seen.GetLastSeen().AsTime()) >= seenRefresh {
				seen.LastSeen = timestamppb.New(now)
				changed = true
			}

			continue
		}

		v.doc.SeenVaultPaths = append(v.doc.SeenVaultPaths, &storepb.SeenVaultPath{
			VaultAddr: addr, Path: path, LastSeen: timestamppb.New(now),
		})
		changed = true
	}

	if !changed {
		return nil
	}

	if over := len(v.doc.SeenVaultPaths) - MaxSeenVaultPaths; over > 0 {
		slices.SortStableFunc(v.doc.SeenVaultPaths, func(a, b *storepb.SeenVaultPath) int {
			return a.GetLastSeen().AsTime().Compare(b.GetLastSeen().AsTime())
		})

		v.doc.SeenVaultPaths = slices.Delete(v.doc.SeenVaultPaths, 0, over)
	}

	slices.SortFunc(v.doc.SeenVaultPaths, func(a, b *storepb.SeenVaultPath) int {
		if c := strings.Compare(a.GetVaultAddr(), b.GetVaultAddr()); c != 0 {
			return c
		}

		return strings.Compare(a.GetPath(), b.GetPath())
	})

	return v.save()
}

// ForgetVaultPaths drops what has been seen at addr: the path itself, or,
// for a folder ("secret/prod/"), every path below it, or, for an empty
// path, everything seen at the address. It reports how many went. A path
// forgotten comes back the next time a resolution reads it.
//
// Forgetting leaves the marks alone. A mark covers a path whether or not
// it has been seen, so a forgotten path under one is as strict as it was;
// it is only no longer listed. Lifting a mark stays a decision a person
// makes (decision BP).
func (v *Vault) ForgetVaultPaths(addr, path string) (int, error) {
	addr = NormalizeVaultAddr(addr)
	if addr == "" {
		return 0, errors.New("forgetting a seen Vault path needs its address")
	}

	path = NormalizeVaultPath(path)

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.doc == nil {
		return 0, ErrSealedVault
	}

	before := len(v.doc.GetSeenVaultPaths())

	v.doc.SeenVaultPaths = slices.DeleteFunc(v.doc.SeenVaultPaths, func(s *storepb.SeenVaultPath) bool {
		if s.GetVaultAddr() != addr {
			return false
		}

		if path == "" || strings.HasSuffix(path, "/") {
			return strings.HasPrefix(s.GetPath(), path)
		}

		return s.GetPath() == path
	})

	gone := before - len(v.doc.SeenVaultPaths)
	if gone == 0 {
		return 0, nil
	}

	return gone, v.save()
}

// SeenVaultPaths is every path a resolution here has read, by address then
// path. Nothing while sealed.
func (v *Vault) SeenVaultPaths() []SeenVaultPath {
	v.mu.RLock()
	defer v.mu.RUnlock()

	if v.doc == nil {
		return nil
	}

	out := make([]SeenVaultPath, 0, len(v.doc.GetSeenVaultPaths()))

	for _, s := range v.doc.GetSeenVaultPaths() {
		out = append(out, SeenVaultPath{
			Addr: s.GetVaultAddr(), Path: s.GetPath(), LastSeen: s.GetLastSeen().AsTime(),
		})
	}

	return out
}
