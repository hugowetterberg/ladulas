package appui

import (
	"context"
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// sharingPanel is a folder's Sharing tab: the machines that have it, the
// ones it could be shared with, and the folder's own seed.
type sharingPanel struct {
	u   *UI
	obj *fyne.Container

	folderID string
}

func newSharingPanel(u *UI) *sharingPanel {
	return &sharingPanel{u: u, obj: container.NewVBox()}
}

func (p *sharingPanel) setFolder(folderID string) {
	p.folderID = folderID
}

func (p *sharingPanel) load(ctx context.Context, s *app.Session) (func(), error) {
	res, err := s.FolderSharing(ctx, p.folderID)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	remote := s.Target().Remote()

	return func() { p.show(res, remote) }, nil
}

func (p *sharingPanel) show(res *localv1.GetFolderSharingResponse, remote bool) {
	var objs []fyne.CanvasObject

	if seed := res.GetSeed(); seed != nil {
		objs = append(objs, p.seedBanner(seed), gap(12))
	}

	var shared, others []fyne.CanvasObject

	for _, m := range res.GetMembers() {
		if m.GetState() == localv1.ShareState_SHARE_STATE_NOT_SHARED {
			others = append(others, p.otherRow(res, m, remote))

			continue
		}

		shared = append(shared, p.memberRow(m, remote))
	}

	if len(shared) == 0 {
		shared = append(shared, muted("No other machine has this folder yet."))
	}

	objs = append(objs, section("Shared with", "", shared...))

	if len(others) > 0 {
		note := "An agent machine joins at once, at " + res.GetSuggestedPath() + " unless you choose " +
			"another path. A trusted machine is sent an invitation, and chooses where the folder goes."
		if remote {
			note = "Share this folder from its own machine's window: sharing calls other machines as the " +
				"machine that has the folder, which managing it from here does not allow."
		}

		objs = append(objs, gap(12), section("Not shared with", note, others...))
	}

	p.obj.Objects = objs
	p.obj.Refresh()
}

func (p *sharingPanel) seedBanner(seed *localv1.Seed) fyne.CanvasObject {
	from := nameOr(seed.GetFromName(), shortID(seed.GetFromPeer()))

	text := fmt.Sprintf("Seeding from %s: until this machine has caught up, %s's copy wins every "+
		"conflict, and this machine's version is kept as a conflict. Waiting for %s.",
		from, from, seed.GetWaiting())
	if seed.GetMirror() {
		text += " Files no other machine has go to the trash when the seed ends."
	}

	end := widget.NewButton("End seed now", func() {
		folderID := p.folderID

		p.u.act(func(ctx context.Context, s *app.Session) error {
			return s.EndSeed(ctx, folderID, p.u.dialogConfirm) //nolint:wrapcheck // described by app.Describe
		})
	})

	return banner(container.NewBorder(nil, nil, nil, container.NewVBox(secondary(end)), wrapped(text)))
}

func memberDetail(m *localv1.FolderMember) string {
	parts := []string{tierName(m.GetTrusted())}

	switch m.GetState() {
	case localv1.ShareState_SHARE_STATE_INVITED:
		parts = append(parts, "invited, waiting for an answer")
	case localv1.ShareState_SHARE_STATE_FIRST_SCAN:
		parts = append(parts, "scanning it for the first time")
	case localv1.ShareState_SHARE_STATE_SEEDING:
		parts = append(parts, "seeding: catching up with this copy")
	case localv1.ShareState_SHARE_STATE_SHARED,
		localv1.ShareState_SHARE_STATE_NOT_SHARED,
		localv1.ShareState_SHARE_STATE_UNSPECIFIED:
	}

	if m.GetLabel() != "" && m.GetState() != localv1.ShareState_SHARE_STATE_INVITED {
		parts = append(parts, "as "+m.GetLabel())
	}

	if !m.GetConnected() {
		parts = append(parts, "offline")
	}

	return strings.Join(parts, " · ")
}

func tierName(trusted bool) string {
	if trusted {
		return "trusted machine"
	}

	return "agent machine"
}

func (p *sharingPanel) memberRow(m *localv1.FolderMember, remote bool) fyne.CanvasObject {
	c := colorGood

	switch {
	case !m.GetConnected():
		c = colorIdle
	case m.GetState() != localv1.ShareState_SHARE_STATE_SHARED:
		c = colorAccent
	}

	left := []fyne.CanvasObject{dot(c), bold(nameOr(m.GetName(), shortID(m.GetPeerId())))}

	if m.GetState() != localv1.ShareState_SHARE_STATE_INVITED || remote {
		return row(left, muted(memberDetail(m)))
	}

	folderID, peerID := p.folderID, m.GetPeerId()

	withdraw := widget.NewButton("Withdraw", func() {
		p.u.act(func(ctx context.Context, s *app.Session) error {
			return s.WithdrawInvite(ctx, folderID, peerID) //nolint:wrapcheck // described by app.Describe
		})
	})

	return row(left, muted(memberDetail(m)), secondary(withdraw))
}

func (p *sharingPanel) otherRow(res *localv1.GetFolderSharingResponse, m *localv1.FolderMember, remote bool) fyne.CanvasObject {
	left := []fyne.CanvasObject{dot(colorIdle), bold(nameOr(m.GetName(), shortID(m.GetPeerId())))}

	detail := tierName(m.GetTrusted())
	if !m.GetConnected() {
		detail += " · offline"
	}

	share := widget.NewButton("Share…", func() { p.shareSheet(res, m) })
	enable(share, !remote)

	return row(left, muted(detail), secondary(share))
}

// shareSheet asks where the machine keeps the folder and how it starts,
// then shares it.
func (p *sharingPanel) shareSheet(res *localv1.GetFolderSharingResponse, m *localv1.FolderMember) {
	name := nameOr(m.GetName(), shortID(m.GetPeerId()))

	path := widget.NewEntry()
	path.SetText(res.GetSuggestedPath())

	mirror := widget.NewCheck("…and move files only "+name+" has to its trash", nil)
	mirror.Disable()

	seed := widget.NewCheck("This copy wins until the first sync is done", func(on bool) {
		if on {
			mirror.Enable()
		} else {
			mirror.SetChecked(false)
			mirror.Disable()
		}
	})

	pathNote := "Where " + name + " keeps the folder. ~/ is its home."
	action := "Share"
	intro := name + " is an agent machine: it joins the folder at once."

	if m.GetTrusted() {
		pathNote = "The path " + name + " is offered; it can choose another when it accepts."
		action = "Send invitation"
		intro = name + " is a trusted machine: it is sent an invitation, which is accepted there."
	}

	seedNote := muted("While it catches up, " + name + "'s own version of a file that differs is kept " +
		"as a conflict rather than winning, and a file this machine deleted is moved to its trash. " +
		"Without it, the newer edit wins, as always.")
	seedNote.Wrapping = fyne.TextWrapWord

	mirrorNote := muted("Files that are ignored, held back as large, part of a git repository, or in " +
		"a project this machine does not have are kept.")
	mirrorNote.Wrapping = fyne.TextWrapWord

	content := container.NewVBox(
		wrapped(intro),
		bold("Path"), path, muted(pathNote),
		gap(8),
		seed, seedNote,
		container.NewPadded(container.NewVBox(mirror, mirrorNote)),
	)

	folderID, peerID := p.folderID, m.GetPeerId()

	d := dialog.NewCustomConfirm("Share "+folderName(res.GetPath())+" with "+name, action, "Cancel",
		content, func(ok bool) {
			if !ok {
				return
			}

			p.share(folderID, peerID, name, path.Text, seed.Checked, mirror.Checked)
		}, p.u.Window)

	d.Resize(fyne.NewSize(520, d.MinSize().Height))
	d.Show()
}

// share shares the folder with a machine, as the sheet asked.
func (p *sharingPanel) share(folderID, peerID, name, path string, seed, mirror bool) {
	p.u.act(func(ctx context.Context, s *app.Session) error {
		out, err := s.ShareFolder(ctx, folderID, peerID, path, seed, mirror)
		if err != nil {
			return err //nolint:wrapcheck // described by app.Describe
		}

		if out.GetJoined() {
			p.u.toast(name+" joined the folder at "+out.GetPath(), nil)
		} else {
			p.u.toast("Sent "+name+" an invitation", nil)
		}

		return nil
	})
}

// inviteRows are Home's rows for the invitations the machine received.
func (h *homePage) inviteRows(snap *snapshot) []fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(snap.invites))

	for _, in := range snap.invites {
		from := nameOr(in.GetFromName(), shortID(in.GetFromPeer()))
		label := nameOr(in.GetLabel(), in.GetFolderId())

		review := widget.NewButton("Review", func() { h.u.inviteSheet(in) })

		rows = append(rows, row(
			[]fyne.CanvasObject{dot(colorAccent), bold(label)},
			muted(from+" invites this machine to share it"),
			secondary(review)))
	}

	for _, f := range snap.folders {
		seed := f.GetSeed()
		if seed == nil {
			continue
		}

		id := f.GetFolderId()

		rows = append(rows, row(
			[]fyne.CanvasObject{dot(colorAccent), bold(folderName(f.GetPath()))},
			muted("seeding from "+nameOr(seed.GetFromName(), shortID(seed.GetFromPeer()))+
				"; waiting for "+seed.GetWaiting()),
			secondary(widget.NewButton("Show", func() { h.u.ShowFolder(id) }))))
	}

	return rows
}

// inviteSheet shows an invitation, with where the folder would go, and
// accepts or declines it.
func (u *UI) inviteSheet(in *localv1.Invite) {
	from := nameOr(in.GetFromName(), shortID(in.GetFromPeer()))
	label := nameOr(in.GetLabel(), in.GetFolderId())

	path := widget.NewEntry()
	path.SetText(in.GetSuggestedPath())

	lines := []fyne.CanvasObject{
		wrapped(from + " invites this machine to share its parent folder " + label + "."),
		bold("Path"), path, muted("Where this machine keeps it. ~/ is this machine's home; the directory " +
			"is created if it does not exist."),
	}

	if in.GetSeed() {
		note := from + "'s copy wins until this machine has caught up: a file here that differs is kept " +
			"as a conflict, and a file " + from + " deleted is moved to the trash."
		if in.GetMirror() {
			note += " Files only this machine has are moved to the trash when it is done, except what is " +
				"ignored, held back as large, part of a git repository, or in a project " + from +
				" does not have."
		}

		lines = append(lines, gap(8), wrapped(note))
	}

	folderID, fromPeer := in.GetFolderId(), in.GetFromPeer()

	var d *dialog.CustomDialog

	decline := widget.NewButton("Decline", func() {
		d.Hide()

		u.act(func(ctx context.Context, s *app.Session) error {
			return s.DeclineInvite(ctx, folderID, fromPeer) //nolint:wrapcheck // described by app.Describe
		})
	})

	accept := highButton("Accept", func() {
		d.Hide()

		target := path.Text

		u.act(func(ctx context.Context, s *app.Session) error {
			f, err := s.AcceptInvite(ctx, folderID, fromPeer, target)
			if err != nil {
				return err //nolint:wrapcheck // described by app.Describe
			}

			u.toast("Joined "+label+" at "+f.GetPath(), nil)

			return nil
		})
	})

	cancel := widget.NewButton("Later", func() { d.Hide() })

	d = dialog.NewCustomWithoutButtons("Share "+label+" with "+from, container.NewVBox(lines...), u.Window)
	d.SetButtons([]fyne.CanvasObject{cancel, decline, accept})
	d.Resize(fyne.NewSize(520, d.MinSize().Height))
	d.Show()
}
