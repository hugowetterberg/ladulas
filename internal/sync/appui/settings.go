package appui

import (
	"context"
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// settingsPage holds what is rarely needed, a tab each: devices, parent
// folders, global rules, the trash, the rule history and diagnostics. The
// appearance is Ladulås's, chosen in its own Settings.
type settingsPage struct {
	u   *UI
	obj fyne.CanvasObject

	tabs    *tabs
	loaders map[string]loader

	peers   *peersView
	folders *foldersView
	rules   *rulesPanel
	trash   *trashView
	history *historyPanel
	diag    *diagnosticsView
}

func newSettingsPage(u *UI) *settingsPage {
	p := settingsPage{
		u: u, peers: newPeersView(u), folders: newFoldersView(u),
		rules: newRulesPanel(u, localv1.RuleTier_RULE_TIER_GLOBAL),
		trash: newTrashView(u, "Files peers deleted or overwrote, versions a resolved conflict replaced, "+
			"and opted-out projects, kept for 30 days. A restored file syncs to every peer."),
		history: newHistoryPanel(u, []historyScope{everything()}),
		diag:    newDiagnosticsView(),
	}

	p.loaders = map[string]loader{
		PageDevices: p.peers, PageFolders: p.folders, PageGlobalRules: p.rules,
		PageTrash: p.trash, PageHistory: p.history, PageDiagnostics: p.diag,
	}

	p.tabs = newTabs(
		&tabItem{PageDevices, pageInset(p.peers.content())},
		&tabItem{PageFolders, pageScroll(p.folders.content())},
		&tabItem{PageGlobalRules, pageScroll(p.rules.obj)},
		&tabItem{PageTrash, pageInset(p.trash.content())},
		&tabItem{PageHistory, pageInset(p.history.obj)},
		&tabItem{PageDiagnostics, pageScroll(p.diag.obj)},
	)
	p.tabs.OnSelected = func(*tabItem) { u.Go(u.Refresh) }

	p.obj = container.NewBorder(pad(24, 12, pageMargin, pageMargin, heading("Settings")), nil, nil, nil, p.tabs.obj)

	return &p
}

func (p *settingsPage) selectTab(name string) {
	for _, it := range p.tabs.Items {
		if it.Text == name && p.tabs.Selected() != it {
			// Without the callback, which would load again.
			on := p.tabs.OnSelected
			p.tabs.OnSelected = nil
			p.tabs.Select(it)
			p.tabs.OnSelected = on
		}
	}
}

func (p *settingsPage) content() fyne.CanvasObject {
	return p.obj
}

func (p *settingsPage) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	var tab string

	p.u.doWait(func() { tab = p.tabs.Selected().Text })

	l, ok := p.loaders[tab]
	if !ok {
		return func() {}, nil
	}

	return l.load(ctx, s, snap)
}

// diagnosticsView shows what is there for working out what ladulas-sync is
// doing: the daemon, the directories it polls instead of watching, and
// stale git locks.
type diagnosticsView struct {
	obj     fyne.CanvasObject
	daemon  *widget.Label
	demoted *fyne.Container
	locks   *fyne.Container
}

func newDiagnosticsView() *diagnosticsView {
	v := diagnosticsView{daemon: wrapped(""), demoted: container.NewVBox(), locks: container.NewVBox()}
	v.daemon.Selectable = true

	v.obj = container.NewVBox(
		panel(container.NewVBox(subheading("Daemon"), v.daemon)),
		v.demoted,
		v.locks,
	)

	return &v
}

func (v *diagnosticsView) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	where := "this machine"
	if s.Target().Remote() {
		where = "a peer, through remote admin"
	}

	// Only here are the stale locks looked for: it walks every project's
	// .git directory.
	st, err := s.Status(ctx, true)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	return func() {
		r := snap.report

		v.daemon.SetText(fmt.Sprintf("%s, version %s, on %s\nID: %s",
			r.GetName(), r.GetVersion(), where, r.GetId()))

		rows := make([]fyne.CanvasObject, 0, len(snap.demoted))
		for _, d := range snap.demoted {
			rows = append(rows, fill(mono(folderName(d.FolderPath)+"/"+d.Project+"/"+d.GetPath()),
				muted(demotedWhy(d.DemotedDirectory))))
		}

		if len(rows) == 0 {
			rows = append(rows, muted("None: every directory is watched."))
		}

		v.demoted.Objects = []fyne.CanvasObject{section("Polled directories",
			"Polled every 5 minutes instead of watched, because of a rule, many data files, "+
				"or the watch limit.", rows...)}
		v.demoted.Refresh()

		rows = nil

		for _, l := range st.StaleLocks {
			path := folderName(snap.folder(l.GetFolderId()).GetPath()) + "/" + l.GetProject() + "/" + l.GetPath()
			rows = append(rows, fill(mono(path), muted("since "+clock(l.GetModified().AsTime(), snap.now))))
		}

		if len(rows) == 0 {
			rows = append(rows, muted("None."))
		}

		v.locks.Objects = []fyne.CanvasObject{section("Stale git locks",
			"ladulas-sync never removes a lock; remove it once no git command runs.", rows...)}
		v.locks.Refresh()
	}, nil
}
