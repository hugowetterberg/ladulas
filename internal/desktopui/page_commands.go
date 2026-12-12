package desktopui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
)

// Commands (decision BQ): what commands.json publishes, one row a command,
// and a command's page, which edits its entry.

// The words on the Commands pages.
const (
	addCommandLabel   = "Add command"
	unpublishLabel    = "Stop publishing"
	addProjectLabel   = "Add a project…"
	addDirLabel       = "Choose a directory…"
	typePathLabel     = "Type a path"
	otherProjectLabel = "Another project, by name"
	descriptionLabel  = "What it is for, as agents see it"
	defaultDirLabel   = "Otherwise runs in"
	timeoutLabel      = "Stops after"
	maxOutputLabel    = "Output kept, per stream"
)

func (u *UI) commandsListBody(d toolsData) fyne.CanvasObject {
	add := widget.NewButtonWithIcon(addCommandLabel, kit.ThemedIcon(kit.IconPlus, theme.ColorNameForeground), func() {
		u.navigate(desktop.Route{Name: desktop.RouteCommands, ID: desktop.NewEntry})
	})
	add.Importance = widget.HighImportance

	parts := []fyne.CanvasObject{titleBar(desktop.CommandsTitle, add)}

	if d.ConfigErr != nil {
		return page(append(parts, kit.Wrapped(sentence(d.ConfigErr.Error())))...)
	}

	if d.Config.CommandsError != "" {
		parts = append(parts, warningLabel(sentence(d.Config.CommandsError), true))
	}

	rows := make([]fyne.CanvasObject, 0, len(d.Config.Commands))

	for _, c := range d.Config.Commands {
		route := desktop.Route{Name: desktop.RouteCommands, ID: c.Name}
		n := len(desktop.RulesFor(desktop.CommandRuleKey(c.Name), d.Rules.Rules))

		rows = append(rows, newTapRow(commandRow(c, n), func() {
			u.navigate(route)
		}))
	}

	if len(rows) == 0 {
		rows = append(rows, note("Nothing is published."))
	}

	return page(append(parts,
		kit.Card(nil, rows...),
		kit.Muted("Agents run them with ladulas exec <command> …"),
	)...)
}

// commandRow is a command's row: its name, what it is for, where it runs,
// its timeout and its rules.
func commandRow(c frontend.PublishedCommand, rules int) fyne.CanvasObject {
	name := kit.Bold(c.Name)
	name.TextStyle.Monospace = true

	head := []fyne.CanvasObject{name}
	if len(desktop.VarRefs(c.Env)) > 0 {
		head = append(head, container.NewCenter(kit.NewIconView(kit.IconLock, theme.ColorNamePlaceHolder, 14)))
	}

	desc := kit.Muted(c.Description)
	desc.Truncation = fyne.TextTruncateEllipsis

	dirs := []fyne.CanvasObject{}
	for _, dir := range desktop.CommandDirs(c) {
		dirs = append(dirs, container.NewCenter(kit.NewPill(dir)))
	}

	right := container.NewHBox(
		kit.Column(40, kit.Muted(desktop.CommandTimeout(c))),
		kit.Column(70, kit.Muted(desktop.RulesCount(rules))),
		container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())),
	)

	body := container.New(kit.HeadBody{}, container.NewHBox(head...), desc)
	if c.Description == "" {
		body = container.New(kit.HeadBody{}, container.NewHBox(head...))
	}

	return container.NewBorder(nil, nil, nil, kit.InsetTrailing(right),
		container.NewBorder(nil, nil, nil, container.NewHBox(dirs...), body))
}

// commandEditor is a command's page.
type commandEditor struct {
	obj fyne.CanvasObject

	previous    string
	name        *widget.Entry
	description *widget.Entry
	dirs        *fyne.Container
	dirEntries  []*widget.Entry
	cwdDefault  *widget.Entry
	timeout     *widget.Entry
	maxOutput   *widget.Entry
	env         *varsEditor
	said        *widget.Label
	save        *widget.Button
}

// commandEditor is the page of the command called id, or of a new one.
func (u *UI) commandEditor(d toolsData, id string) *commandEditor {
	list := desktop.Route{Name: desktop.RouteCommands}
	back := u.backTo(desktop.CommandsTitle, list)

	var (
		cmd   frontend.PublishedCommand
		found bool
	)

	for _, c := range d.Config.Commands {
		if c.Name == id {
			cmd, found = c, true
		}
	}

	e := &commandEditor{}

	if !found && id != desktop.NewEntry {
		e.obj = page(back, kit.Heading(id), kit.Wrapped(id+" is not published."))

		return e
	}

	if found {
		e.previous = cmd.Name
	}

	e.name = widget.NewEntry()
	e.name.SetPlaceHolder("gh")
	e.name.SetText(cmd.Name)
	e.name.TextStyle.Monospace = true

	e.description, _ = textField("", "", cmd.Description)

	e.dirs = container.NewVBox()
	for _, dir := range cmd.CwdAllow {
		e.addDir(dir)
	}

	addProject := widget.NewButtonWithIcon(addProjectLabel, kit.ThemedIcon(kit.IconPlus, theme.ColorNameForeground), func() {
		u.openProjectPicker(e.dirTexts(), e.addDir)
	})
	addProject.Importance = widget.LowImportance

	addDir := widget.NewButtonWithIcon(addDirLabel, kit.ThemedIcon(kit.IconFolder, theme.ColorNameForeground), func() {
		u.chooseDirectory(e.addDir)
	})
	addDir.Importance = widget.LowImportance

	typePath := widget.NewButton(typePathLabel, func() {
		e.addDir("~/")
	})
	typePath.Importance = widget.LowImportance

	e.cwdDefault = widget.NewEntry()
	e.cwdDefault.SetPlaceHolder("A scratch directory")
	e.cwdDefault.SetText(cmd.CwdDefault)

	e.timeout = widget.NewEntry()
	e.timeout.SetPlaceHolder("2m")

	if cmd.Timeout > 0 {
		e.timeout.SetText(desktop.ShortDuration(cmd.Timeout))
	}

	e.maxOutput = widget.NewEntry()
	e.maxOutput.SetPlaceHolder("256 KiB")
	e.maxOutput.SetText(desktop.FormatSize(cmd.MaxOutputBytes))

	e.env = u.newVarsEditor(cmd.Name, cmd.Name, "Add variable", cmd.Env)
	e.said = newSaid()

	head := []fyne.CanvasObject{field("Name", e.name)}

	if found {
		where := cmd.Path
		if where == "" {
			where = "Not found on this machine's PATH"
		}

		path := kit.Mono(where)
		path.Importance = widget.LowImportance
		head = append(head, path)
	}

	head = append(head, field(descriptionLabel, e.description))

	title := cmd.Name
	if !found {
		title = "New command"
	}

	sections := []fyne.CanvasObject{
		back,
		kit.Heading(title),
		kit.Card(nil, head...),
		kit.Section("Where it may run", "",
			e.dirs,
			container.NewHBox(addProject, addDir, typePath),
			container.NewGridWithColumns(3,
				field(defaultDirLabel, e.cwdDefault),
				field(timeoutLabel, e.timeout),
				field(maxOutputLabel, e.maxOutput)),
		),
		kit.Section("Environment", "", e.env.obj),
	}

	if found {
		sections = append(sections, u.rulesCard(desktop.CommandRuleKey(cmd.Name),
			desktop.RulesFor(desktop.CommandRuleKey(cmd.Name), d.Rules.Rules)))
	}

	sections = append(sections, e.said)

	var remove *widget.Button

	if found {
		remove = widget.NewButton(unpublishLabel, func() {
			u.Confirm("Stop publishing "+cmd.Name+"?", "Agents can no longer run it here.", "Stop publishing", func() {
				u.Go(func() {
					_, err := u.host.Tools().DeleteCommand(cmd.Name)

					u.do(func() {
						if err != nil {
							setSaid(e.said, sentence(err.Error()))

							return
						}

						u.navigate(list)
					})
				})
			})
		})
	}

	cancel := widget.NewButton("Cancel", func() { u.navigate(list) })

	e.save = widget.NewButton("Save", func() {
		u.saveCommand(e, list)
	})

	e.obj = editorPage(editorFooter(remove, cancel, e.save), sections...)

	return e
}

// addDir adds a row to where the command may run.
func (e *commandEditor) addDir(dir string) {
	entry := widget.NewEntry()
	entry.SetText(dir)
	entry.TextStyle.Monospace = true

	var row fyne.CanvasObject

	remove := widget.NewButtonWithIcon("", theme.ContentClearIcon(), func() {
		for i, have := range e.dirEntries {
			if have == entry {
				e.dirEntries = append(e.dirEntries[:i], e.dirEntries[i+1:]...)

				break
			}
		}

		e.dirs.Remove(row)
	})
	remove.Importance = widget.LowImportance

	row = container.NewBorder(nil, nil, nil, remove, entry)

	e.dirEntries = append(e.dirEntries, entry)
	e.dirs.Add(row)
}

// dirTexts is where the command may run, as the rows stand.
func (e *commandEditor) dirTexts() []string {
	out := make([]string, 0, len(e.dirEntries))
	for _, entry := range e.dirEntries {
		out = append(out, strings.TrimSpace(entry.Text))
	}

	return out
}

// openProjectPicker is "Add a project…": the projects this machine syncs
// (decision BK), each as the project:<name> entry the broker resolves to
// wherever this machine keeps it, and a row to type a name for a project
// not synced here yet. have is what is already listed, which is not
// offered twice. Call it on the UI goroutine.
func (u *UI) openProjectPicker(have []string, add func(string)) {
	list := container.NewVBox(kit.Muted("Reading…"))

	s := u.openSheet("Add a project", func(s *sheet) []fyne.CanvasObject {
		s.picker = true

		other := newTapRow(kit.Bold(otherProjectLabel), func() {
			s.close()
			add("project:")
		})

		return []fyne.CanvasObject{
			note("A project runs the command in this machine's copy of it, wherever that is."),
			list, widget.NewSeparator(), other,
		}
	})

	u.Go(func() {
		names, err := u.syncedProjects()

		u.do(func() {
			if s.closed {
				return
			}

			rows := []fyne.CanvasObject{}

			switch {
			case err != nil:
				rows = append(rows, note(sentence(err.Error())))
			default:
				for _, name := range names {
					entry := desktop.ProjectEntry(name)
					if slices.Contains(have, entry) {
						continue
					}

					rows = append(rows, newTapRow(kit.Mono(entry), func() {
						s.close()
						add(entry)
					}))
				}

				if len(rows) == 0 {
					rows = append(rows, note("No other project is synced here."))
				}
			}

			list.Objects = rows
			// The sheet's column has to make room for what the list
			// grew by, or the rows below it are drawn over.
			s.body.Refresh()
		})
	})
}

// syncedProjects is the names of the projects this machine syncs, sorted,
// asked of ladulas-sync. Call it off the UI goroutine.
func (u *UI) syncedProjects() ([]string, error) {
	if u.listProjects != nil {
		return u.listProjects()
	}

	if u.syncSocket == "" {
		return nil, errors.New("this window does not watch ladulas-sync, so it cannot list the projects")
	}

	ctx, cancel := context.WithTimeout(u.ctx, 5*time.Second)
	defer cancel()

	projects, err := syncapp.NewBackend(u.syncSocket).Session(syncapp.Local).Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the synced projects: %w", err)
	}

	names := make([]string, 0, len(projects))
	for _, p := range projects {
		names = append(names, p.GetName())
	}

	return desktop.ProjectNames(names), nil
}

// chooseDirectory is "Choose a directory…": the file chooser, with the
// choice written as the row, ~/ for a path under the home directory. Call
// it on the UI goroutine.
func (u *UI) chooseDirectory(add func(string)) {
	dialog.ShowFolderOpen(func(dir fyne.ListableURI, err error) {
		if err != nil || dir == nil {
			return
		}

		home, _ := os.UserHomeDir()
		add(desktop.HomeRelative(dir.Path(), home))
	}, u.Window)
}

// entry is the command as the page stands.
func (e *commandEditor) entry() (frontend.PublishedCommand, error) {
	c := frontend.PublishedCommand{
		Name:        strings.TrimSpace(e.name.Text),
		Description: strings.TrimSpace(e.description.Text),
		CwdDefault:  strings.TrimSpace(e.cwdDefault.Text),
		Env:         e.env.values(),
	}

	for _, entry := range e.dirEntries {
		dir := strings.TrimSpace(entry.Text)
		if dir != "" && dir != "project:" && dir != "~/" {
			c.CwdAllow = append(c.CwdAllow, dir)
		}
	}

	timeout, err := desktop.ParseTimeout(e.timeout.Text)
	if err != nil {
		return c, err
	}

	size, err := desktop.ParseSize(e.maxOutput.Text)
	if err != nil {
		return c, err
	}

	c.Timeout, c.MaxOutputBytes = timeout, size

	return c, nil
}

func (u *UI) saveCommand(e *commandEditor, list desktop.Route) {
	c, err := e.entry()
	if err != nil {
		setSaid(e.said, sentence(err.Error()))

		return
	}

	e.save.Disable()
	setSaid(e.said, "")

	u.Go(func() {
		_, err := u.host.Tools().SaveCommand(e.previous, c)

		u.do(func() {
			if err != nil {
				e.save.Enable()
				setSaid(e.said, sentence(err.Error()))

				return
			}

			u.navigate(list)
		})

		if err == nil {
			u.toast("Saved.")
		}
	})
}
