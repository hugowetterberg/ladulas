package appui

import (
	"context"
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// foldersView is Settings' list of parent folders, with adding a folder
// and joining one that other machines have, in one column of panels.
type foldersView struct {
	u   *UI
	obj fyne.CanvasObject

	list    *fyne.Container
	folders []*localv1.Folder

	addPath   *widget.Entry
	addChoose *widget.Button
	add       *widget.Button
	result    *widget.Label

	shared     *widget.Select
	lookup     *widget.Button
	sharedNote *widget.Label
	joinID     *widget.Entry
	joinPath   *widget.Entry
	joinChoose *widget.Button
	join       *widget.Button

	// The folders the last lookup found, by their line in shared, and
	// the machine the lookup was for.
	found      map[string]app.SharedFolder
	lookedUpOn app.Target
}

func newFoldersView(u *UI) *foldersView {
	v := foldersView{u: u, list: container.NewVBox(), result: wrapped(""), sharedNote: wrapped("")}
	v.result.Selectable = true
	v.sharedNote.Importance = widget.LowImportance

	v.addPath = widget.NewEntry()
	v.addChoose = widget.NewButton("Choose…", func() { v.choose(v.addPath) })
	v.add = highButton("Add", func() {
		path := v.addPath.Text

		u.act(func(ctx context.Context, s *app.Session) error {
			f, err := s.AddFolder(ctx, path)
			if err != nil {
				return err //nolint:wrapcheck // described by app.Describe
			}

			u.do(func() {
				v.addPath.SetText("")
				v.result.SetText(fmt.Sprintf("Added %s as the parent folder %s. "+
					"Join it on the other machines with that ID.", f.GetPath(), f.GetFolderId()))
			})

			return nil
		})
	})

	v.shared = widget.NewSelect(nil, func(line string) {
		if f, ok := v.found[line]; ok {
			v.joinID.SetText(f.FolderID)
		}
	})
	v.shared.PlaceHolder = "Folders on other machines"

	v.lookup = widget.NewButton("Look up", func() { u.Go(v.lookUp) })

	v.joinID = widget.NewEntry()
	v.joinID.SetPlaceHolder("Folder ID")
	v.joinPath = widget.NewEntry()
	v.joinChoose = widget.NewButton("Choose…", func() { v.choose(v.joinPath) })
	v.join = highButton("Join", func() {
		id, path := v.joinID.Text, v.joinPath.Text

		u.act(func(ctx context.Context, s *app.Session) error {
			f, err := s.JoinFolder(ctx, id, path)
			if err != nil {
				return err //nolint:wrapcheck // described by app.Describe
			}

			u.do(func() {
				v.joinID.SetText("")
				v.joinPath.SetText("")
				v.result.SetText(fmt.Sprintf("Joined the parent folder %s at %s.", f.GetFolderId(), f.GetPath()))
			})

			return nil
		})
	})

	v.setRemote(false)

	// Each field takes the width there is; its buttons stay beside it.
	field := func(e fyne.CanvasObject, buttons ...fyne.CanvasObject) fyne.CanvasObject {
		return container.NewBorder(nil, nil, nil, container.NewHBox(buttons...),
			container.New(&shrinkable{width: 120}, e))
	}

	add := section("Add a folder", "Make a directory a new parent folder: each directory in it is a project.",
		field(v.addPath, secondary(v.addChoose), v.add))

	join := section("Join a folder", "Make a directory this machine's copy of a folder that other "+
		"machines have. It is created if it does not exist.",
		container.NewVBox(
			field(v.shared, secondary(v.lookup)),
			v.sharedNote,
			container.New(&shrinkable{width: 120}, v.joinID),
			field(v.joinPath, secondary(v.joinChoose), v.join),
		))

	// The page scrolls it.
	v.obj = container.NewVBox(v.list, gap(12), add, gap(12), join, v.result)

	return &v
}

func (v *foldersView) content() fyne.CanvasObject {
	return v.obj
}

// Len is the number of folders listed.
func (v *foldersView) Len() int {
	return len(v.folders)
}

func (v *foldersView) load(ctx context.Context, s *app.Session, _ *snapshot) (func(), error) {
	folders, err := s.Folders(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	t := s.Target()

	return func() {
		v.setRemote(t.Remote())

		// What was looked up is for another machine.
		if v.lookedUpOn != t {
			v.setFound(t, nil, "")
		}

		v.folders = folders
		v.showFolders()
	}, nil
}

// showFolders lists the folders, each with its path and a way to copy
// the ID the other machines join it with.
func (v *foldersView) showFolders() {
	rows := make([]fyne.CanvasObject, 0, len(v.folders))

	for _, f := range v.folders {
		id := f.GetFolderId()
		copyID := widget.NewButtonWithIcon("Copy ID", themedIcon("copy", theme.ColorNameForeground), func() {
			v.u.App.Clipboard().SetContent(id)
			v.u.toast("Copied the folder ID "+id, nil)
		})

		rows = append(rows, row([]fyne.CanvasObject{bold(folderName(f.GetPath())), muted(f.GetPath())},
			secondary(copyID)))
	}

	if len(rows) == 0 {
		rows = append(rows, muted("No parent folders yet. Add one below, or join one another machine has."))
	}

	v.list.Objects = []fyne.CanvasObject{section("Parent folders", "", rows...)}
	v.list.Refresh()
}

// setRemote adapts the view to a peer: paths are typed, since this
// machine's folder dialog shows this machine's directories.
func (v *foldersView) setRemote(remote bool) {
	hint := "Directory path"
	if remote {
		hint = "Directory path on the peer"
	}

	v.addPath.SetPlaceHolder(hint)
	v.joinPath.SetPlaceHolder(hint)

	enable(v.addChoose, !remote)
	enable(v.joinChoose, !remote)
}

// choose fills entry from the folder dialog. It is offered only for this
// machine.
func (v *foldersView) choose(entry *widget.Entry) {
	dialog.ShowFolderOpen(func(uri fyne.ListableURI, err error) {
		if err != nil {
			v.u.say(err)

			return
		}

		if uri != nil {
			entry.SetText(uri.Path())
		}
	}, v.u.Window)
}

// lookUp asks the machines this one administers for folders the current
// machine could join. Each peer logs the call in its audit log, so it is
// done on request, never on a refresh.
func (v *foldersView) lookUp() {
	ctx, cancel := context.WithTimeout(v.u.ctx, callTimeout)
	defer cancel()

	t := v.u.Target()

	found, err := v.u.Backend.JoinableFolders(ctx, t)
	if err != nil {
		v.u.say(err)

		return
	}

	note := ""
	if len(found) == 0 {
		note = "No machine this one administers has a folder to join. " +
			"Type the folder's ID; ladulas sync folder list shows it on a machine that has it."
	}

	v.u.do(func() { v.setFound(t, found, note) })
}

func (v *foldersView) setFound(t app.Target, found []app.SharedFolder, note string) {
	v.lookedUpOn = t
	v.found = make(map[string]app.SharedFolder, len(found))

	options := make([]string, 0, len(found))

	for _, f := range found {
		line := fmt.Sprintf("%s — %s on %s", f.FolderID, f.Path, f.Name)
		v.found[line] = f
		options = append(options, line)
	}

	v.shared.ClearSelected()
	v.shared.SetOptions(options)
	v.sharedNote.SetText(note)
}
