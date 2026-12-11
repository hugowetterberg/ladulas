package appui

import (
	"context"
	"fmt"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// trashView lists what ladulas-sync moved to the trash, with Restore: all of
// it in Settings, or one project's on the project's page.
type trashView struct {
	u       *UI
	obj     fyne.CanvasObject
	list    *picker[*localv1.TrashItem]
	restore *widget.Button

	// folderID and project narrow the list to a project when set.
	folderID, project string

	names map[string]string
	snap  *snapshot
}

func newTrashView(u *UI, note string) *trashView {
	v := trashView{u: u, names: map[string]string{}}

	v.list = newPicker(v.line, (*localv1.TrashItem).GetId, func(_ *localv1.TrashItem, ok bool) {
		enable(v.restore, ok)
	})

	// Two lines a file, which keep to any width: the path, cut short if
	// it must be, and what happened to it.
	v.list.List.HideSeparators = true
	v.list.template(func() fyne.CanvasObject {
		path := mono("")
		meta := muted("")
		meta.SizeName = theme.SizeNameCaptionText
		meta.Truncation = fyne.TextTruncateEllipsis

		return container.New(tightVBox{}, path, pad(-10, 0, 0, 0, meta))
	}, func(t *localv1.TrashItem, o fyne.CanvasObject) {
		c := o.(*fyne.Container)
		path, what := v.parts(t)
		c.Objects[0].(*widget.Label).SetText(path)
		c.Objects[1].(*fyne.Container).Objects[0].(*widget.Label).SetText(what)
	})

	v.restore = widget.NewButton("Restore", func() {
		t, ok := v.list.Selected()
		if !ok {
			return
		}

		u.act(func(ctx context.Context, s *app.Session) error {
			path, err := s.RestoreTrash(ctx, t.GetId())
			if err != nil {
				return err //nolint:wrapcheck // described by app.Describe
			}

			u.toast("Restored "+path, nil)

			return nil
		})
	})
	v.restore.Disable()

	hint := muted(note)
	hint.Wrapping = fyne.TextWrapWord

	v.obj = container.NewBorder(hint, pad(8, 0, 0, 0, container.NewHBox(secondary(v.restore))), nil, nil,
		framed(pad(4, 4, 4, 4, v.list.List)))

	return &v
}

func (v *trashView) line(t *localv1.TrashItem) string {
	path, what := v.parts(t)

	return path + " — " + what
}

// parts are what a trash item's two lines say: its path, and what
// happened to it and until when it is kept.
func (v *trashView) parts(t *localv1.TrashItem) (path, what string) {
	path = t.GetPath()
	if v.project == "" {
		path = t.GetProject()
		if t.GetPath() != "" {
			path += "/" + t.GetPath()
		}
	}

	if path == "" {
		path = "the whole project"
	}

	by := ""
	if t.GetPeer() != "" {
		by = " by " + nameOr(v.names[t.GetPeer()], shortID(t.GetPeer()))
	}

	now := time.Now()
	if v.snap != nil {
		now = v.snap.now
	}

	what = fmt.Sprintf("%s%s, %s · kept until %s", t.GetReason(), by,
		clock(t.GetTrashed().AsTime(), now), t.GetExpires().AsTime().Local().Format("2 Jan"))

	return path, what
}

func (v *trashView) content() fyne.CanvasObject {
	return v.obj
}

func (v *trashView) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	items, err := s.Trash(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	if v.project != "" {
		var mine []*localv1.TrashItem

		for _, t := range items {
			if t.GetFolderId() == v.folderID && t.GetProject() == v.project {
				mine = append(mine, t)
			}
		}

		items = mine
	}

	return func() {
		v.names, v.snap = snap.names(), snap
		v.list.set(items)
	}, nil
}
