package appui

import (
	"context"
	"fmt"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// PlaceSettings is Settings' place, as OnPlace reports it, whichever of its
// tabs is open.
const PlaceSettings = keySettings

// FolderPlace is the place of a parent folder's page, as Open takes it and
// OnPlace reports it.
func FolderPlace(folderID string) string {
	return folderKey(folderID)
}

// PlaceFolder is the parent folder a place is in: the folder's own page or
// one of its projects'. ok is false for every other place.
func PlaceFolder(place string) (folderID string, ok bool) {
	folderID, _, ok = parseKey(place)

	return folderID, ok
}

// Open shows a place: one of the Page constants, or a key OnPlace reported.
// An empty place is Home. Call it on the UI goroutine.
func (u *UI) Open(place string) {
	folderID, project, ok := parseKey(place)

	switch {
	case ok && project != "":
		u.ShowProject(folderID, project, false)
	case ok:
		u.ShowFolder(folderID)
	case place == "", place == keyHome:
		u.Show(PageHome)
	case place == keyConflicts:
		u.Show(PageConflicts)
	case place == keySettings:
		u.showPage(u.settings, keySettings, true)
	default:
		u.Show(place)
	}
}

// Folder is one of this machine's parent folders, as Ladulås's sidebar
// lists it.
type Folder struct {
	ID   string
	Name string
	Path string
	// Note says in a word or two what needs doing or is going on:
	// conflicts, a missing disk, a first scan, active projects.
	Note string
}

// Machine is how sync stands with one paired machine, for that machine's
// page in Ladulås's window. Sync lists no machines of its own: they are
// Ladulås's (decision BI).
type Machine struct {
	// State is a few words: online, offline since…, not answering sync,
	// needs an upgrade.
	State string
	// Online says a sync stream with the machine is open.
	Online bool
	// Detail is what State means, in a sentence or two.
	Detail string
	// Advanced is the fingerprint, the addresses and when the machine was
	// last seen, for working out a problem.
	Advanced string
	// Manageable says this machine may administer the other's sync
	// (Manage).
	Manageable bool
}

// overview is what Folders and Machine are read from: this machine's
// snapshot and the machines it may administer.
type overview struct {
	folders  []Folder
	machines map[string]Machine
	targets  []app.TargetInfo
}

func newOverview(snap *snapshot, targets []app.TargetInfo) *overview {
	o := overview{machines: make(map[string]Machine), targets: targets}

	for _, f := range snap.report.GetFolders() {
		o.folders = append(o.folders, Folder{
			ID:   f.GetFolderId(),
			Name: folderName(f.GetPath()),
			Path: f.GetPath(),
			Note: folderNote(f),
		})
	}

	for _, p := range snap.peers {
		o.machines[p.GetId()] = machineOf(snap, p)
	}

	return &o
}

// folderNote is what a folder's entry in the sidebar says beside its name.
func folderNote(f *localv1.FolderStatus) string {
	conflicts, active := 0, 0

	for _, p := range f.GetProjects() {
		conflicts += int(p.GetOpenConflicts())

		if p.GetState() == localv1.ProjectState_PROJECT_STATE_ACTIVE {
			active++
		}
	}

	switch {
	case conflicts > 0:
		return plural(conflicts, "conflict", "conflicts")
	case !f.GetPrepared():
		return "missing"
	case f.GetFirstScan():
		return "first scan"
	case active > 0:
		return fmt.Sprintf("%d active", active)
	}

	return ""
}

// machineOf is how sync stands with a peer.
func machineOf(snap *snapshot, p *localv1.Peer) Machine {
	m := Machine{State: peerState(snap, p), Online: snap.connected[p.GetId()]}

	text := strings.ToUpper(m.State[:1]) + m.State[1:] + "."

	switch p.GetState() {
	case localv1.PeerState_PEER_STATE_PAIRED:
		if p.GetAdmin() {
			text += " Its tier lets it administer this machine's sync."
		}
	case localv1.PeerState_PEER_STATE_REQUESTED:
		text += " It runs no sync, or has not answered yet; a phone keeps a replica of its own instead."
	case localv1.PeerState_PEER_STATE_PENDING, localv1.PeerState_PEER_STATE_UNSPECIFIED:
	}

	if p.GetNeedsUpgrade() {
		text += fmt.Sprintf(" It speaks sync protocol %d–%d, which this machine does not.",
			p.GetProtocolMin(), p.GetProtocolMax())
	}

	if p.GetLastError() != "" {
		text += "\nLast error: " + p.GetLastError()
	}

	m.Detail = text

	addrs := strings.Join(p.GetAddresses(), ", ")
	if addrs == "" {
		addrs = "none known"
	}

	seen := "never"
	if p.GetLastSeen() != nil {
		seen = when(p.GetLastSeen().AsTime())
	}

	m.Advanced = fmt.Sprintf("Fingerprint: %s\nAddresses: %s\nLast seen: %s", p.GetId(), addrs, seen)

	return m
}

// peerState is a peer's state in a few words.
func peerState(snap *snapshot, p *localv1.Peer) string {
	switch p.GetState() {
	case localv1.PeerState_PEER_STATE_PENDING:
		return "waiting for approval here"
	case localv1.PeerState_PEER_STATE_REQUESTED:
		return "not answering sync"
	case localv1.PeerState_PEER_STATE_PAIRED:
		if p.GetNeedsUpgrade() {
			return "needs an upgrade"
		}

		return onlineState(snap, p)
	case localv1.PeerState_PEER_STATE_UNSPECIFIED:
	}

	return "unknown"
}

// setOverview keeps a new overview and says so. A nil targets list is one
// that could not be loaded, and the last one stands. Call it off the UI
// goroutine.
func (u *UI) setOverview(o *overview) {
	u.mu.Lock()
	if o.targets == nil && u.overview != nil {
		o.targets = u.overview.targets
	}

	u.overview = o
	u.mu.Unlock()

	if u.OnChange != nil {
		u.do(u.OnChange)
	}
}

// LoadOverview reads this machine's folders and peers for Folders and
// Machine, whichever machine the pages manage, and calls OnChange. Call it
// off the UI goroutine.
func (u *UI) LoadOverview() {
	ctx, cancel := context.WithTimeout(u.ctx, callTimeout)
	defer cancel()

	targets, _ := u.Backend.Targets(ctx)

	snap, err := loadSnapshot(ctx, u.Backend.Session(app.Local))
	if err != nil {
		// Sync not running is no folders and no machines, rather than
		// whatever was there before.
		u.setOverview(&overview{machines: map[string]Machine{}})

		return
	}

	u.setOverview(newOverview(snap, targets))
}

// Folders is this machine's parent folders, as last loaded.
func (u *UI) Folders() []Folder {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.overview == nil {
		return nil
	}

	return u.overview.folders
}

// Machine is how sync stands with a paired machine, by its fingerprint, as
// last loaded. ok is false for a machine sync does not know.
func (u *UI) Machine(id string) (Machine, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.overview == nil {
		return Machine{}, false
	}

	m, ok := u.overview.machines[id]
	if !ok {
		return Machine{}, false
	}

	for _, t := range u.overview.targets {
		if string(t.Target) == id {
			m.Manageable = true
		}
	}

	return m, true
}

// Manage switches the pages to a paired machine's sync, by its
// fingerprint, through remote admin, without loading anything: Open shows
// it. Call it on the UI goroutine.
func (u *UI) Manage(id string) {
	u.mu.Lock()
	u.target = app.Target(id)
	u.mu.Unlock()

	u.showRemote()
}

// openMachine opens a paired machine's page in the window around the
// pages, where there is one.
func (u *UI) openMachine(id string) {
	if u.OpenMachine != nil {
		u.OpenMachine(id)
	}
}
