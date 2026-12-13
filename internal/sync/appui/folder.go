package appui

import (
	"context"
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// Tabs of the folder and project pages.
const (
	tabProjects = "Projects"
	tabSharing  = "Sharing"
	tabRules    = "Rules"
	tabDetails  = "Details"
	tabOverview = "Overview"
	tabDeleted  = "Recently deleted"
)

// folderPage is a parent folder: its projects, the rules for all of
// them, and its ID and path.
type folderPage struct {
	u   *UI
	obj fyne.CanvasObject

	folderID string

	title, path *widget.Label
	tabs        *tabs
	projects    *fyne.Container
	sharing     *sharingPanel
	rules       *rulesPanel
	details     *fyne.Container
}

func newFolderPage(u *UI) *folderPage {
	f := folderPage{
		u: u, title: heading(""), path: muted(""), projects: container.NewVBox(), details: container.NewVBox(),
		rules:   newRulesPanel(u, localv1.RuleTier_RULE_TIER_PARENT),
		sharing: newSharingPanel(u),
	}

	history := u.iconButton("history", "History", func() {
		folderID := f.folderID

		u.showHistory([]historyScope{
			{label: "This folder", match: func(c *localv1.RuleChange) bool {
				return changeIn(c, localv1.RuleTier_RULE_TIER_PARENT, folderID, "")
			}},
			everything(),
		})
	})

	f.tabs = newTabs(
		&tabItem{tabProjects, pageScroll(f.projects)},
		&tabItem{tabSharing, pageScroll(f.sharing.obj)},
		&tabItem{tabRules, pageScroll(f.rules.obj)},
		&tabItem{tabDetails, pageScroll(f.details)},
	)
	f.tabs.OnSelected = func(*tabItem) { u.Go(u.Refresh) }

	header := container.NewBorder(nil, nil, nil, container.NewVBox(secondary(history)),
		container.NewVBox(f.title, f.path))

	f.obj = container.NewBorder(pad(24, 12, pageMargin, pageMargin, header), nil, nil, nil, f.tabs.obj)

	return &f
}

// set points the page at a folder.
func (f *folderPage) set(folderID string) {
	if f.folderID != folderID {
		f.tabs.SelectIndex(0)
	}

	f.folderID = folderID
	f.rules.setScope(folderID, "")
	f.sharing.setFolder(folderID)
}

func (f *folderPage) content() fyne.CanvasObject {
	return f.obj
}

func (f *folderPage) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	var applyTab func()

	switch f.tabs.Selected().Text {
	case tabRules:
		var err error

		applyTab, err = f.rules.load(ctx, s, snap)
		if err != nil {
			return nil, err
		}
	case tabSharing:
		var err error

		applyTab, err = f.sharing.load(ctx, s)
		if err != nil {
			return nil, err
		}
	}

	return func() {
		f.show(snap)

		if applyTab != nil {
			applyTab()
		}
	}, nil
}

func (f *folderPage) show(snap *snapshot) {
	folder := snap.folder(f.folderID)
	if folder == nil {
		f.title.SetText("Folder not found")
		f.path.SetText("")

		return
	}

	f.title.SetText(folderName(folder.GetPath()))
	f.path.SetText(folder.GetPath())

	f.projects.Objects = nil

	if !folder.GetPrepared() {
		f.projects.Add(banner(wrapped("The folder has no .ladulas-sync directory, as when its disk is not " +
			"mounted: nothing in it is scanned or synced.")))
	}

	var rows []fyne.CanvasObject

	for _, p := range folder.GetProjects() {
		// The folder's own files are listed only while there are any.
		if p.GetEmpty() {
			continue
		}

		name := p.GetName()

		rows = append(rows, row(
			[]fyne.CanvasObject{
				ringDot(projectDot(snap, folder, p)),
				newTapLabel(app.ProjectLabel(name), fyne.TextStyle{Bold: true},
					func() { f.u.ShowProject(f.folderID, name, false) }),
			},
			muted(projectSummary(snap, p))))
	}

	if len(rows) == 0 {
		rows = append(rows, muted("No projects yet: each directory in the folder is a project."))
	}

	f.projects.Add(card(nil, rows...))

	f.projects.Refresh()

	id := folder.GetFolderId()

	copyID := widget.NewButtonWithIcon("Copy", themedIcon("copy", theme.ColorNameForeground), func() {
		f.u.App.Clipboard().SetContent(id)
		f.u.toast("Copied the folder ID", nil)
	})

	f.details.Objects = []fyne.CanvasObject{
		card(nil,
			row([]fyne.CanvasObject{muted("Path")}, widget.NewLabel(folder.GetPath())),
			row([]fyne.CanvasObject{muted("Folder ID")},
				widget.NewLabelWithStyle(id, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true}), secondary(copyID)),
			wrapped("Share the folder with another machine under Sharing, or with ladulas sync folder share. "+
				"A machine can also join it with its ID, with ladulas sync folder join."),
		),
	}
	f.details.Refresh()
}

// projectSummary is a project's state in a few words: what it is doing
// and how its peers are.
func projectSummary(snap *snapshot, p *localv1.ProjectStatus) string {
	state := app.ProjectStateName(p.GetState())

	if p.GetState() == localv1.ProjectState_PROJECT_STATE_ACTIVE && p.GetLastActivity() != nil {
		state = "changed " + clock(p.GetLastActivity().AsTime(), snap.now)
	}

	behind := 0

	for _, pp := range p.GetPeers() {
		switch app.PeerSyncState(pp) {
		case "syncing", "first scan":
			behind++
		}
	}

	if behind > 0 {
		return fmt.Sprintf("%s · %s catching up", state, plural(behind, "peer", "peers"))
	}

	return state
}
