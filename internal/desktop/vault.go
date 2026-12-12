package desktop

import (
	"cmp"
	"slices"
	"strings"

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
// them, or a Vault path or folder at Addr.
type StrictOffer struct {
	// Label is the mark as a person reads it: "vault://secret/prod/db",
	// "local://prod/" and "everything in it".
	Label string
	// Addr is the Vault address for a Vault mark, empty for a local one.
	Addr string
	// Target is what SetStrict or SetVaultStrict takes: a secret's name or a
	// Vault path, a folder ending in "/".
	Target string
	Folder bool
}

// MakeStrictLabel is the link on a card that offers its marks.
const MakeStrictLabel = "Make strict…"

// StrictOffersFor is what a card offers to mark from the references a request
// hands over: each one not strict already, and the folder it is in. Only the
// instance that resolves the references keeps their marks, so a card offers
// these only for its own instance's requests; a Vault reference is offered
// only with the address it resolves against, since a mark is scoped to one.
func StrictOffersFor(refs, strict []string, vaultAddr string) []StrictOffer {
	var out []StrictOffer

	add := func(o StrictOffer) {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}

	for _, ref := range refs {
		if slices.Contains(strict, ref) {
			continue
		}

		if name, ok := strings.CutPrefix(ref, keystore.LocalScheme); ok {
			add(StrictOffer{Label: ref, Target: name})

			if i := strings.LastIndex(name, "/"); i > 0 {
				folder := name[:i+1]
				add(StrictOffer{Label: keystore.LocalScheme + folder, Target: folder, Folder: true})
			}

			continue
		}

		path, ok := keystore.VaultRefPath(ref)
		if !ok || vaultAddr == "" {
			continue
		}

		add(StrictOffer{Label: keystore.VaultScheme + path, Addr: vaultAddr, Target: path})

		if i := strings.LastIndex(path, "/"); i > 0 {
			folder := path[:i+1]
			add(StrictOffer{Label: keystore.VaultScheme + folder, Addr: vaultAddr, Target: folder, Folder: true})
		}
	}

	return out
}
