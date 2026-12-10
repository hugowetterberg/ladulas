package gitsync

import (
	"context"
	"maps"
	"slices"
	"strings"
)

// ConflictPrefix is where the losing side of a ref conflict is kept:
// refs/ladulas-conflict/<peer>/<ref>.
const ConflictPrefix = "refs/ladulas-conflict/"

// history answers the questions about commits a merge needs.
type history interface {
	// commitOf peels an object to a commit, if it leads to one.
	commitOf(ctx context.Context, oid string) (string, bool, error)
	isAncestor(ctx context.Context, a, b string) (bool, error)
	commitTime(ctx context.Context, commit string) (int64, error)
}

// refConflict is a ref both machines moved, to commits neither of which
// contains the other.
type refConflict struct {
	Ref    string
	Winner string
	Loser  string
	// LoserPeer made the losing value.
	LoserPeer string
}

// plan is the outcome of merging a peer's refs into the local ones.
type plan struct {
	// updates are the changes to make locally, each with the local
	// value it was decided against.
	updates []refUpdate
	// base is what both machines agree on once the updates are made.
	base      map[string]string
	conflicts []refConflict
}

// order says how two values of a ref that both differ from the base
// relate.
type order int

const (
	takeRemote order = iota
	keepLocal
	conflictRemoteWins
	conflictLocalWins
)

// compare decides between a local and a remote value of a ref when both
// machines changed it. The decision depends on the two values alone, so
// that both machines make the same one.
func compare(ctx context.Context, h history, local, remote string) (order, error) {
	switch {
	case local == "":
		// An edit beats a delete.
		return takeRemote, nil
	case remote == "":
		return keepLocal, nil
	case isSymref(local) || isSymref(remote):
		// Nothing is lost whichever way a symbolic ref points, so
		// there is no conflict to keep: a symbolic ref beats a
		// detached one, and otherwise the greater name wins.
		if isSymref(remote) && (!isSymref(local) || remote > local) {
			return takeRemote, nil
		}

		return keepLocal, nil
	}

	lc, lok, err := h.commitOf(ctx, local)
	if err != nil {
		return 0, err
	}

	rc, rok, err := h.commitOf(ctx, remote)
	if err != nil {
		return 0, err
	}

	var lt, rt int64

	if lok && rok && lc != rc {
		ff, err := h.isAncestor(ctx, lc, rc)
		if err != nil {
			return 0, err
		}

		if ff {
			return takeRemote, nil
		}

		behind, err := h.isAncestor(ctx, rc, lc)
		if err != nil {
			return 0, err
		}

		if behind {
			return keepLocal, nil
		}
	}

	if lok {
		lt, err = h.commitTime(ctx, lc)
		if err != nil {
			return 0, err
		}
	}

	if rok {
		rt, err = h.commitTime(ctx, rc)
		if err != nil {
			return 0, err
		}
	}

	// A real conflict: the newer commit wins, then the greater ID.
	if rt > lt || (rt == lt && remote > local) {
		return conflictRemoteWins, nil
	}

	return conflictLocalWins, nil
}

// conflictRef is the name the loser of a conflict on ref is kept under.
// A branch keeps its short name, so that the loser of a conflict on main
// made by peer P is refs/ladulas-conflict/P/main; other refs keep their
// path below refs/.
func conflictRef(peer, ref string) string {
	short := strings.TrimPrefix(ref, "refs/heads/")
	if short == ref {
		short = strings.TrimPrefix(ref, "refs/")
	}

	return ConflictPrefix + RefPeer(peer) + "/" + short
}

// RefPeer is a peer's ID as a ref name component. A Ladulås fingerprint is
// "SHA256:" and standard base64, and git refuses a colon in a ref name and
// would read a slash as a level, so the prefix goes and the base64 becomes
// its URL-safe alphabet (decision BI).
func RefPeer(id string) string {
	id = strings.TrimPrefix(id, "SHA256:")

	return strings.NewReplacer("/", "_", "+", "-").Replace(id)
}

// PeerFromRef is RefPeer read back.
func PeerFromRef(component string) string {
	return "SHA256:" + strings.NewReplacer("_", "/", "-", "+").Replace(component)
}

// mergeRefs merges the peer's refs into the local ones, three ways. base
// holds the values the two machines last agreed on.
//
//   - A ref only the peer changed takes the peer's value.
//   - A ref only this machine changed stays; the peer takes it in turn.
//   - A ref both changed converges when the values are equal or one
//     commit contains the other. Otherwise it is a conflict: the winner
//     stays in place on both machines, and the loser goes to
//     refs/ladulas-conflict/<peer that made it>/<ref>.
func mergeRefs(
	ctx context.Context, h history, self, peer string,
	base, local, remote map[string]string,
) (*plan, error) {
	names := make(map[string]bool)

	for _, m := range []map[string]string{base, local, remote} {
		for name := range m {
			names[name] = true
		}
	}

	p := plan{base: make(map[string]string)}
	effective := maps.Clone(local)

	take := func(name string) {
		l, r := local[name], remote[name]

		p.updates = append(p.updates, refUpdate{name: name, old: l, new: r})

		if r == "" {
			delete(effective, name)
		} else {
			effective[name] = r
		}
	}

	agree := func(name, value string) {
		if value != "" {
			p.base[name] = value
		}
	}

	type loser struct {
		ref, value, peer string
	}

	var losers []loser

	for _, name := range slices.Sorted(maps.Keys(names)) {
		b, l, r := base[name], local[name], remote[name]

		switch {
		case l == r:
			agree(name, r)
		case l == b:
			take(name)
			agree(name, r)
		case r == b:
			// Only this machine changed it. The base stays until the
			// peer has taken the change.
			agree(name, b)
		default:
			o, err := compare(ctx, h, l, r)
			if err != nil {
				return nil, err
			}

			switch o {
			case takeRemote:
				take(name)
			case keepLocal:
			case conflictRemoteWins:
				take(name)

				losers = append(losers, loser{name, l, self})
				p.conflicts = append(p.conflicts, refConflict{
					Ref: name, Winner: r, Loser: l, LoserPeer: self,
				})
			case conflictLocalWins:
				losers = append(losers, loser{name, r, peer})
				p.conflicts = append(p.conflicts, refConflict{
					Ref: name, Winner: l, Loser: r, LoserPeer: peer,
				})
			}

			// Either way this machine now holds the peer's value, in
			// place or as the loser, and the peer still has it.
			agree(name, r)
		}
	}

	for _, ls := range losers {
		name := conflictRef(ls.peer, ls.ref)

		target, err := freeConflictRef(ctx, h, effective, name, ls.value)
		if err != nil {
			return nil, err
		}

		if target == "" {
			continue
		}

		p.updates = append(p.updates, refUpdate{
			name: target, old: effective[target], new: ls.value,
		})
		effective[target] = ls.value
	}

	return &p, nil
}

// freeConflictRef picks the ref a loser is written to. An earlier loser
// under the same name is only replaced by a commit that contains it;
// otherwise the new loser gets a name of its own, so that no commit
// becomes unreachable. An empty name means the loser is kept already.
func freeConflictRef(
	ctx context.Context, h history, refs map[string]string, name, value string,
) (string, error) {
	// Kept already, under whatever name: with more than two machines
	// the same loser can arrive from several peers.
	for other, v := range refs {
		if v == value && strings.HasPrefix(other, ConflictPrefix) {
			return "", nil
		}
	}

	cur := refs[name]
	if cur == "" {
		return name, nil
	}

	if cur == value {
		return "", nil
	}

	cc, cok, err := h.commitOf(ctx, cur)
	if err != nil {
		return "", err
	}

	vc, vok, err := h.commitOf(ctx, value)
	if err != nil {
		return "", err
	}

	if cok && vok {
		contained, err := h.isAncestor(ctx, vc, cc)
		if err != nil {
			return "", err
		}

		if contained {
			return "", nil
		}

		contains, err := h.isAncestor(ctx, cc, vc)
		if err != nil {
			return "", err
		}

		if contains {
			return name, nil
		}
	}

	alt := name + "-" + value[:min(len(value), 12)]
	if refs[alt] == value {
		return "", nil
	}

	return alt, nil
}
