package desktop

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

// The Secrets page's Vault view (decision BP, step 5): the Vault paths this
// instance has read, by address and then folder by folder from the mount
// down, each with its Strict check. Ladulås cannot list Vault, so a path is
// here because a resolution read it, or because a mark names it.

// RouteVault is the Vault view. Its ID is VaultRouteID's: empty for the
// list of addresses, otherwise an address and a folder below it.
const RouteVault = "secrets-vault"

// The Vault view's words.
const (
	VaultTitle = "Vault paths"
	// VaultNone is what the view says before any resolution has read a
	// Vault path.
	VaultNone = "No Vault path has been read here yet. A path shows up " +
		"the first time a resolution reads it; a mark set with `ladulas " +
		"secrets strict vault://…` shows up at once."
)

// vaultIDSep parts an address from a folder in a route ID. A URL holds no
// space, so the first one is the parting.
const vaultIDSep = " "

// VaultRouteID is the route ID of a folder at a Vault address; folder has no
// trailing slash and is empty for the address's top, where its mounts are.
func VaultRouteID(addr, folder string) string {
	if addr == "" {
		return ""
	}

	return addr + vaultIDSep + folder
}

// ParseVaultRouteID is VaultRouteID read back.
func ParseVaultRouteID(id string) (addr, folder string) {
	addr, folder, _ = strings.Cut(id, vaultIDSep)

	return addr, folder
}

// VaultAddress is one Vault address as a row: how many paths have been read
// there and how many marks are set at it.
type VaultAddress struct {
	Addr  string
	Paths int
	Marks int
}

// VaultAddresses is every address with a path read or a mark set, sorted.
func VaultAddresses(seen []frontend.SeenVaultPath, marks frontend.StrictMarks) []VaultAddress {
	by := map[string]*VaultAddress{}

	get := func(addr string) *VaultAddress {
		a, ok := by[addr]
		if !ok {
			a = &VaultAddress{Addr: addr}
			by[addr] = a
		}

		return a
	}

	for _, s := range seen {
		get(s.Addr).Paths++
	}

	for _, m := range marks.Vault {
		get(m.Addr).Marks++
	}

	out := make([]VaultAddress, 0, len(by))
	for _, a := range by {
		out = append(out, *a)
	}

	slices.SortFunc(out, func(a, b VaultAddress) int { return cmp.Compare(a.Addr, b.Addr) })

	return out
}

// Summary is the line beside an address.
func (a VaultAddress) Summary() string {
	parts := []string{plural(a.Paths, "path read", "paths read")}

	if a.Marks > 0 {
		parts = append(parts, plural(a.Marks, "strict mark", "strict marks"))
	}

	return strings.Join(parts, ", ")
}

// VaultIn is one folder at an address: the folders directly in it, the
// first level being the mounts, then its paths. A path that is marked but
// has not been read is listed too, and so is a marked folder with nothing
// read below it, so that every mark can be found to be lifted.
func VaultIn(
	seen []frontend.SeenVaultPath, marks frontend.StrictMarks, addr, folder string,
) ([]SecretFolder, []SecretRow) {
	var names []string

	for _, s := range seen {
		if s.Addr == addr && !slices.Contains(names, s.Path) {
			names = append(names, s.Path)
		}
	}

	for _, m := range marks.Vault {
		if m.Addr == addr && !m.IsFolder() && !slices.Contains(names, m.Path) {
			names = append(names, m.Path)
		}
	}

	folders, paths := SecretsIn(names, folder)

	prefix := ""
	if folder != "" {
		prefix = folder + "/"
	}

	for _, m := range marks.Vault {
		if m.Addr != addr || !m.IsFolder() {
			continue
		}

		rest, ok := strings.CutPrefix(strings.TrimSuffix(m.Path, "/"), prefix)
		if !ok || rest == "" {
			continue
		}

		head, _, _ := strings.Cut(rest, "/")
		if !slices.ContainsFunc(folders, func(f SecretFolder) bool { return f.Name == head }) {
			folders = append(folders, SecretFolder{Name: head, Path: prefix + head})
		}
	}

	slices.SortFunc(folders, func(a, b SecretFolder) int { return cmp.Compare(a.Name, b.Name) })

	return folders, paths
}

// VaultCrumb is one step of the Vault view's breadcrumb.
type VaultCrumb struct {
	Label string
	Route Route
}

// VaultBreadcrumb is the way from the Secrets page to a folder at an
// address: Secrets, Vault paths, the address, then each folder.
func VaultBreadcrumb(addr, folder string) []VaultCrumb {
	crumbs := []VaultCrumb{
		{Label: SecretsTitle, Route: Route{Name: RouteSecrets}},
		{Label: VaultTitle, Route: Route{Name: RouteVault}},
	}

	if addr == "" {
		return crumbs
	}

	crumbs = append(crumbs, VaultCrumb{Label: addr, Route: Route{Name: RouteVault, ID: VaultRouteID(addr, "")}})

	if folder == "" {
		return crumbs
	}

	parts := strings.Split(folder, "/")

	for i, part := range parts {
		crumbs = append(crumbs, VaultCrumb{
			Label: part,
			Route: Route{Name: RouteVault, ID: VaultRouteID(addr, strings.Join(parts[:i+1], "/"))},
		})
	}

	return crumbs
}

// VaultPathStrict is a Vault path's standing at an address. Its Target is
// the path as a mark spells it, and Addr the address.
func VaultPathStrict(marks frontend.StrictMarks, addr, path string) StrictState {
	return vaultStrictState(marks, addr, path)
}

// VaultFolderStrict is a Vault folder's standing; folder has no trailing
// slash.
func VaultFolderStrict(marks frontend.StrictMarks, addr, folder string) StrictState {
	return vaultStrictState(marks, addr, folder+"/")
}

func vaultStrictState(marks frontend.StrictMarks, addr, target string) StrictState {
	st := StrictState{Target: target, Addr: addr}

	st.Own = slices.Contains(marks.Vault, keystore.VaultMark{Addr: addr, Path: target})

	for _, by := range marks.VaultCoveredBy(addr, target) {
		if by.Path != target && by.IsFolder() && (st.Via == "" || len(by.Path) < len(st.Via)) {
			st.Via = by.Path
		}
	}

	return st
}

// VaultSummary is the line on the Secrets page that leads to the Vault view.
func VaultSummary(seen []frontend.SeenVaultPath, marks frontend.StrictMarks) string {
	parts := []string{plural(len(seen), "path read", "paths read")}

	if n := len(marks.Vault); n > 0 {
		parts = append(parts, plural(n, "strict mark", "strict marks"))
	}

	return strings.Join(parts, ", ")
}

// StrictOffer is one mark a card offers to set: a local secret or folder of
// them, or a Vault path or folder at Addr. It is keystore's, so that the
// instance a phone asks to mark works the offers out exactly as the card did
// (decision BS).
type StrictOffer = keystore.StrictOffer

// MakeStrictLabel is the link on a card that offers its marks.
const MakeStrictLabel = "Make strict…"

// StrictOffersFor is what a card offers to mark from the references a request
// hands over: each one not strict already, and the folder it is in. Only the
// instance that resolves the references keeps their marks, so a desktop card
// offers these only for its own instance's requests; a Vault reference is
// offered only with the address it resolves against, since a mark is scoped to
// one.
func StrictOffersFor(refs, strict []string, vaultAddr string) []StrictOffer {
	return keystore.StrictOffers(refs, strict, vaultAddr)
}

// ForgetLabel is the action on a Vault view row that drops what has been
// seen there from the list.
const ForgetLabel = "Forget"

// VaultSeenUnder is how many seen paths at addr a Forget on target would
// drop: target itself, every path below a folder ("secret/prod/"), or, for
// an empty target, everything seen at the address.
func VaultSeenUnder(seen []frontend.SeenVaultPath, addr, target string) int {
	n := 0

	for _, s := range seen {
		if s.Addr != addr {
			continue
		}

		if target == "" || (keystore.IsFolderMark(target) && strings.HasPrefix(s.Path, target)) || s.Path == target {
			n++
		}
	}

	return n
}

// VaultForgetQuestion is what a Forget asks before it drops the paths seen
// at target (as VaultSeenUnder's). Forgetting leaves the marks alone, so
// when a mark covers what goes, or one is set below a folder that goes, it
// says that the paths stay strict and only leave the list: the one thing a
// person might fear the button does.
func VaultForgetQuestion(
	seen []frontend.SeenVaultPath, marks frontend.StrictMarks, addr, target string,
) (title, body string) {
	n := VaultSeenUnder(seen, addr, target)
	whole := target == "" || keystore.IsFolderMark(target)

	title = "Forget " + keystore.VaultScheme + target + "?"
	if target == "" {
		title = "Forget everything read at " + addr + "?"
	}

	switch {
	case !whole:
		body = "It leaves this list until a resolution reads it again."
	case n == 1:
		body = "1 path leaves this list until a resolution reads it again."
	default:
		body = plural(n, "path", "paths") + " leave this list until a resolution reads them again."
	}

	marked := slices.ContainsFunc(marks.Vault, func(m keystore.VaultMark) bool {
		return m.Addr == addr && (m.Covers(addr, target) || (whole && strings.HasPrefix(m.Path, target)))
	})

	if marked {
		body += " Strict marks are not touched: what a mark covers stays strict, read or not, " +
			"and lifting one is still a decision."
	}

	return title, body
}

// StrictThrough is the note on a row made strict by a folder mark above
// it, whose own check is then shown ticked and cannot be changed.
func StrictThrough(via string) string {
	return "Strict through " + via
}

// VaultReadLine is the note under a Vault path: when a resolution last read
// it, or, for a path only a mark names, that nothing here has.
func VaultReadLine(seen []frontend.SeenVaultPath, addr, path string, now time.Time) string {
	i := slices.IndexFunc(seen, func(s frontend.SeenVaultPath) bool { return s.Addr == addr && s.Path == path })
	if i < 0 {
		return "Marked, not read here yet"
	}

	at := seen[i].LastSeen.Local()
	now = now.Local()

	switch {
	case seen[i].LastSeen.IsZero():
		return "Read here"
	case at.Year() == now.Year() && at.YearDay() == now.YearDay():
		return "Read " + at.Format("15:04")
	case at.Year() == now.Year():
		return "Read " + at.Format("Jan 2")
	default:
		return "Read " + at.Format("Jan 2, 2006")
	}
}
