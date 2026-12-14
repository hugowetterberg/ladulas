package appui

import (
	"context"
	"fmt"
	"image/color"
	"path"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

// projectPage is one project: how it and each peer are doing, its rules
// with the large files waiting for an approval, and what was deleted
// from it recently. Opting out is in its menu.
type projectPage struct {
	u   *UI
	obj fyne.CanvasObject

	folderID, name string

	folderLink *tapLabel
	title      *widget.Label
	status     *widget.Label
	statusDot  *dotView
	more       *widget.Button
	pause      *fyne.MenuItem
	resume     *fyne.MenuItem
	optOut     *fyne.MenuItem
	optIn      *fyne.MenuItem

	tabs     *tabs
	activity *activityPanel
	overview *fyne.Container
	large    *fyne.Container
	rules    *rulesPanel
	trash    *trashView

	// peers are the peers' lines on the overview, for tests.
	peers []string
	state string
}

func newProjectPage(u *UI) *projectPage {
	p := projectPage{
		u: u, title: heading(""), status: muted(""), overview: container.NewVBox(), large: container.NewVBox(),
		rules: newRulesPanel(u, localv1.RuleTier_RULE_TIER_PROJECT),
		trash: newTrashView(u, "Files peers deleted or overwrote in this project, kept for 30 days. "+
			"A restored file syncs to every peer."),
	}

	p.folderLink = newTapLabel("", fyne.TextStyle{}, func() { u.ShowFolder(p.folderID) })
	p.folderLink.Importance = widget.LowImportance
	p.folderLink.SizeName = theme.SizeNameCaptionText
	p.statusDot = newDotView()

	p.pause = fyne.NewMenuItem("Pause", func() {
		folderID, name := p.folderID, p.name

		u.act(func(ctx context.Context, s *app.Session) error {
			return s.PauseProject(ctx, folderID, name)
		})
	})

	p.resume = fyne.NewMenuItem("Resume", func() {
		folderID, name := p.folderID, p.name

		u.act(func(ctx context.Context, s *app.Session) error {
			return s.ResumeProject(ctx, folderID, name)
		})
	})

	p.optOut = fyne.NewMenuItem("Opt out…", func() {
		folderID, name := p.folderID, p.name

		u.act(func(ctx context.Context, s *app.Session) error {
			return s.OptOutProject(ctx, folderID, name, u.Confirm)
		})
	})

	p.optIn = fyne.NewMenuItem("Opt in", func() {
		folderID, name := p.folderID, p.name

		u.act(func(ctx context.Context, s *app.Session) error {
			return s.OptInProject(ctx, folderID, name)
		})
	})

	p.more = u.iconButton("more", "", func() {
		items := []*fyne.MenuItem{p.pause, p.resume, fyne.NewMenuItemSeparator()}

		// The folder's own files cannot be opted out of: that would take
		// every one of them out of the folder. Pausing keeps them local.
		if !pathsafe.IsRoot(p.name) {
			items = append(items, p.optOut, p.optIn, fyne.NewMenuItemSeparator())
		}

		items = append(items, fyne.NewMenuItem("Show the folder", func() { u.ShowFolder(p.folderID) }))
		menu := fyne.NewMenu("", items...)
		widget.ShowPopUpMenuAtRelativePosition(menu, u.Window.Canvas(), fyne.NewPos(0, p.more.Size().Height), p.more)
	})

	history := u.iconButton("history", "History", func() {
		folderID, name := p.folderID, p.name

		u.showHistory([]historyScope{
			{label: "This project", match: func(c *localv1.RuleChange) bool {
				return changeIn(c, localv1.RuleTier_RULE_TIER_PROJECT, folderID, name)
			}},
			{label: "Its folder", match: func(c *localv1.RuleChange) bool {
				return changeIn(c, localv1.RuleTier_RULE_TIER_PROJECT, folderID, name) ||
					changeIn(c, localv1.RuleTier_RULE_TIER_PARENT, folderID, "")
			}},
			everything(),
		})
	})

	p.activity = newActivityPanel(u, "Sync activity")

	p.tabs = newTabs(
		&tabItem{tabOverview, pageScroll(container.NewVBox(p.activity.obj, gap(12), p.overview))},
		&tabItem{tabRules, pageScroll(container.NewVBox(p.large, p.rules.obj))},
		&tabItem{tabDeleted, pageInset(p.trash.content())},
	)
	p.tabs.OnSelected = func(*tabItem) { u.Go(u.Refresh) }

	status := container.NewBorder(nil, nil, pad(0, 0, 8, 0, p.statusDot), nil, p.status)
	// The buttons at the top right, the time to reconcile under them; all
	// of it under the title when the page is too narrow for both.
	header := newAdaptive(false, 16, 0,
		container.NewVBox(p.folderLink, titleBlock(p.title, status)),
		container.NewVBox(container.NewHBox(spacer(), secondary(history), secondary(p.more)), p.activity.tile))

	p.obj = container.NewBorder(pad(24, 12, pageMargin, pageMargin, header), nil, nil, nil, p.tabs.obj)

	return &p
}

// set points the page at a project, on its rules when rules is set.
func (p *projectPage) set(folderID, name string, rules bool) {
	if p.folderID != folderID || p.name != name {
		p.tabs.SelectIndex(0)
	}

	if rules {
		p.tabs.SelectIndex(1)
	}

	p.folderID, p.name = folderID, name
	p.activity.setScope(folderID, name)
	p.rules.setScope(folderID, name)
	p.trash.folderID, p.trash.project = folderID, name
}

func (p *projectPage) content() fyne.CanvasObject {
	return p.obj
}

func (p *projectPage) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	var (
		more func()
		err  error
	)

	switch p.tabs.Selected().Text {
	case tabRules:
		more, err = p.rules.load(ctx, s, snap)
	case tabDeleted:
		more, err = p.trash.load(ctx, s, snap)
	}

	if err != nil {
		return nil, err
	}

	return func() {
		p.show(snap)

		if more != nil {
			more()
		}
	}, nil
}

// PeerLines lists the peers' lines on the overview, for tests.
func (p *projectPage) PeerLines() []string {
	return p.peers
}

// State is the project's state on the overview, for tests.
func (p *projectPage) State() string {
	return p.state
}

func (p *projectPage) show(snap *snapshot) {
	folder := snap.folder(p.folderID)
	proj := snap.project(p.folderID, p.name)

	p.folderLink.SetText(folderName(folder.GetPath()))
	p.title.SetText(app.ProjectLabel(p.name))

	if proj == nil {
		p.status.SetText("This machine has no project of that name.")
		p.overview.Objects = nil
		p.overview.Refresh()

		return
	}

	p.state = app.ProjectStateName(proj.GetState())

	p.optOut.Disabled = proj.GetState() == localv1.ProjectState_PROJECT_STATE_OPTED_OUT
	p.optIn.Disabled = !p.optOut.Disabled
	p.resume.Disabled = proj.GetState() != localv1.ProjectState_PROJECT_STATE_PAUSED
	p.pause.Disabled = !p.resume.Disabled || !p.optIn.Disabled

	p.peers = nil
	peerRows := make([]fyne.CanvasObject, 0, len(proj.GetPeers()))

	for _, pp := range proj.GetPeers() {
		name := nameOr(pp.GetName(), shortID(pp.GetId()))
		state := app.PeerSyncState(pp)

		p.peers = append(p.peers, name+" ("+state+")")
		peerRows = append(peerRows, row([]fyne.CanvasObject{dot(peerColor(state)), bold(name)}, muted(state)))
	}

	p.status.SetText(projectSummary(snap, proj) + peerLine(p.peers))
	p.statusDot.set(projectDot(snap, folder, proj))

	rows := []fyne.CanvasObject{row([]fyne.CanvasObject{muted("State")}, widget.NewLabel(stateLine(snap, proj)))}
	rows = append(rows, peerRows...)

	if len(peerRows) == 0 {
		rows = append(rows, muted("No peer shares this project yet."))
	}

	p.overview.Objects = []fyne.CanvasObject{section("Sync", "", rows...)}

	if n := proj.GetOpenConflicts(); n > 0 {
		p.overview.Add(section("Conflicts", "", row(
			[]fyne.CanvasObject{dot(colorBad), bold(plural(int(n), "conflict", "conflicts"))},
			widget.NewButton("Resolve", func() { p.u.Show(PageConflicts) }))))
	}

	if demoted := proj.GetDemoted(); len(demoted) > 0 {
		lines := make([]fyne.CanvasObject, 0, len(demoted))
		for _, d := range demoted {
			lines = append(lines, fill(mono(d.GetPath()), muted(demotedWhy(d))))
		}

		item := widget.NewAccordionItem(plural(len(demoted), "directory is polled", "directories are polled")+
			" instead of watched", container.NewVBox(lines...))
		p.overview.Add(panel(widget.NewAccordion(item)))
	}

	p.overview.Refresh()
	p.showLarge(snap)
}

func peerLine(peers []string) string {
	if len(peers) == 0 {
		return ""
	}

	return " · " + strings.Join(peers, ", ")
}

// stateLine is what the project is doing, and when it is next scanned
// if it rests.
func stateLine(snap *snapshot, proj *localv1.ProjectStatus) string {
	ap := app.Project{ProjectStatus: proj}
	state := app.ProjectStateName(proj.GetState())

	if since := ap.Since(snap.now); since != "-" {
		state += " for " + strings.TrimSuffix(since, " ago")
	}

	if next := ap.NextScan(snap.now); next != "-" {
		state += ", next scan " + next
	}

	return state
}

func peerColor(state string) color.Color {
	switch state {
	case "in sync":
		return colorGood
	case "syncing", "first scan":
		return colorAccent
	}

	return colorIdle
}

func demotedWhy(d *localv1.DemotedDirectory) string {
	switch d.GetReason() {
	case "rule":
		return "rule " + d.GetRule()
	case "data-files":
		return fmt.Sprintf("%d data files", d.GetDataFiles())
	case "watch-limit":
		return "the watch limit was reached"
	}

	return d.GetReason()
}

// showLarge lists the project's large files waiting for an approval,
// above its rules.
func (p *projectPage) showLarge(snap *snapshot) {
	files := snap.largeIn(p.folderID, p.name)

	p.large.Objects = nil

	if len(files) > 0 {
		rows := []fyne.CanvasObject{
			subheading(plural(len(files), "large file is", "large files are") + " waiting for approval"),
			wrapped(fmt.Sprintf("Files over %s sync only once approved. An approval also covers later "+
				"versions of the file.", size(snap.limit))),
		}

		for _, f := range files {
			rows = append(rows, fill(mono(f.GetPath()), muted(size(f.GetSize())),
				widget.NewButton("Ignore", func() { p.ignoreLarge(f) }),
				highButton("Approve", func() { p.approveLarge(f) })))
		}

		rows = append(rows, hyperlink("Approve a pattern…", p.approvePattern))

		p.large.Objects = []fyne.CanvasObject{banner(container.NewVBox(rows...))}
	}

	p.large.Refresh()
}

func highButton(text string, tapped func()) *widget.Button {
	b := widget.NewButton(text, tapped)
	b.Importance = widget.HighImportance

	return b
}

func (p *projectPage) approveLarge(f *localv1.PendingLargeFile) {
	p.u.act(func(ctx context.Context, s *app.Session) error {
		rule, err := s.ApproveLargeFile(ctx, f)
		if err != nil {
			return err //nolint:wrapcheck // described by app.Describe
		}

		p.u.ruleChanged(ctx, s, rule.GetId(),
			fmt.Sprintf("Approved %s (%s); it syncs now", path.Base(f.GetPath()), size(f.GetSize())))

		return nil
	})
}

func (p *projectPage) ignoreLarge(f *localv1.PendingLargeFile) {
	p.u.act(func(ctx context.Context, s *app.Session) error {
		rule, err := s.IgnoreLargeFile(ctx, f)
		if err != nil {
			return err //nolint:wrapcheck // described by app.Describe
		}

		p.u.ruleChanged(ctx, s, rule.GetId(), "Ignoring "+f.GetPath())

		return nil
	})
}

func (p *projectPage) approvePattern() {
	entry := widget.NewEntry()
	entry.SetPlaceHolder("data/*.parquet")

	folderID, name := p.folderID, p.name

	dialog.ShowForm("Approve large files", "Approve", "Cancel",
		[]*widget.FormItem{{
			Text: "Pattern", Widget: entry,
			HintText: "Approves the large files the pattern matches in " + name + ", now and later.",
		}},
		func(ok bool) {
			if !ok {
				return
			}

			pattern := entry.Text

			p.u.act(func(ctx context.Context, s *app.Session) error {
				rule, err := s.ApproveLargeFiles(ctx, folderID, name, pattern)
				if err != nil {
					return err //nolint:wrapcheck // described by app.Describe
				}

				p.u.ruleChanged(ctx, s, rule.GetId(), "Approved large files matching "+pattern)

				return nil
			})
		}, p.u.Window)
}

func (p *projectPage) startLive() {
	p.activity.startLive()
}

func (p *projectPage) stopLive() {
	p.activity.stopLive()
}
