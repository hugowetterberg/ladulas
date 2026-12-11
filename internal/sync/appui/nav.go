package appui

import (
	"fmt"
	"image/color"
	"path/filepath"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// Keys of the places the pages can be on, which are also what OnPlace
// reports and Open takes. A folder's key is "f:" and its ID, a project's
// "p:", its folder's ID, a slash and its name.
const (
	keyHome      = "home"
	keyConflicts = "conflicts"
	keySettings  = "settings"
)

func folderKey(id string) string {
	return "f:" + id
}

func projectKey(folderID, name string) string {
	return "p:" + folderID + "/" + name
}

// parseKey splits a tree node's key into its folder ID and project name;
// the name is empty for a folder.
func parseKey(key string) (folderID, project string, ok bool) {
	switch {
	case strings.HasPrefix(key, "f:"):
		return key[2:], "", true
	case strings.HasPrefix(key, "p:"):
		folderID, project, found := strings.Cut(key[2:], "/")

		return folderID, project, found
	}

	return "", "", false
}

// hairline lays out its one object as a full-width line one pixel high.
type hairline struct{}

// Layout implements fyne.Layout.
func (hairline) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(fyne.NewSize(size.Width, 1))
	}
}

// MinSize implements fyne.Layout.
func (hairline) MinSize([]fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(0, 1)
}

// pad surrounds an object with room, in pixels: top, bottom, left, right.
func pad(top, bottom, left, right float32, o fyne.CanvasObject) fyne.CanvasObject {
	return container.New(layout.NewCustomPaddedLayout(top, bottom, left, right), o)
}

// folderName is how a parent folder is called: its directory's name.
func folderName(path string) string {
	if path == "" {
		return "folder"
	}

	return filepath.Base(path)
}

// projectDot is a project's status dot. Its ring says whether the
// project needs a person: red with conflicts, orange with large files
// waiting; otherwise blue while a peer catches up, grey when it is not
// synced, green when all is well. It is filled with the same colour while
// the project is active, and grey while it rests.
func projectDot(snap *snapshot, f *localv1.FolderStatus, p *localv1.ProjectStatus) (fill, ring color.Color) {
	ring = colorGood

	switch {
	case p.GetOpenConflicts() > 0:
		ring = colorBad
	case len(snap.largeIn(f.GetFolderId(), p.GetName())) > 0:
		ring = colorWarn
	case !f.GetPrepared(), p.GetState() == localv1.ProjectState_PROJECT_STATE_OPTED_OUT,
		p.GetState() == localv1.ProjectState_PROJECT_STATE_PAUSED:
		ring = colorIdle
	default:
		for _, pp := range p.GetPeers() {
			switch pp.GetState() {
			case localv1.ProjectPeerState_PROJECT_PEER_STATE_SYNCING,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_FIRST_SCAN:
				ring = colorAccent
			case localv1.ProjectPeerState_PROJECT_PEER_STATE_UNSPECIFIED,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_OFFLINE,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_NOT_SHARING,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_PAUSED,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_IN_SYNC:
			}
		}
	}

	if p.GetState() == localv1.ProjectState_PROJECT_STATE_ACTIVE {
		return ring, ring
	}

	return restFill(), ring
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}
