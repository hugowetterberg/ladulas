package keystore

import (
	"slices"
	"strings"
)

// StrictOffer is one mark a card offers to set from a request (decision BP,
// step 5, and decision BS): a local secret or the folder it is in, or a
// Vault path or its folder at Addr.
//
// It is worked out from the request itself, the same way wherever it is
// worked out, which is what lets a remote approver name an offer by its
// Label alone: the instance that owns the request works the offers out
// again from its own copy and marks only one of those.
type StrictOffer struct {
	// Label is the mark as a person reads it and as an approver names it:
	// "vault://secret/prod/db", "local://prod/".
	Label string
	// Addr is the Vault address for a Vault mark, empty for a local one.
	Addr string
	// Target is what MarkStrict or MarkVaultStrict takes: a secret's name or
	// a Vault path, a folder ending in "/".
	Target string
	Folder bool
}

// StrictOffers is what a card may offer to mark from the references a request
// hands over: each one not strict already, and the folder it is in. A Vault
// reference is offered only with the address it resolves against, since a
// mark is scoped to one. Only the instance that resolves the references keeps
// their marks, so the offers are that instance's to set — at once on its own
// card, or on a paired approver's word (decision BS).
func StrictOffers(refs, strict []string, vaultAddr string) []StrictOffer {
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

		if name, ok := strings.CutPrefix(ref, LocalScheme); ok {
			add(StrictOffer{Label: ref, Target: name})

			if i := strings.LastIndex(name, "/"); i > 0 {
				folder := name[:i+1]
				add(StrictOffer{Label: LocalScheme + folder, Target: folder, Folder: true})
			}

			continue
		}

		path, ok := VaultRefPath(ref)
		if !ok || vaultAddr == "" {
			continue
		}

		add(StrictOffer{Label: VaultScheme + path, Addr: vaultAddr, Target: path})

		if i := strings.LastIndex(path, "/"); i > 0 {
			folder := path[:i+1]
			add(StrictOffer{Label: VaultScheme + folder, Addr: vaultAddr, Target: folder, Folder: true})
		}
	}

	return out
}
