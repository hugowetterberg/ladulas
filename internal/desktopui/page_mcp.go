package desktopui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// MCP servers (decision BQ): what mcp.json publishes, one row a server, and
// a server's page, which edits its entry.

// The words on the MCP pages.
const (
	addServerLabel    = "Add server"
	removeServerLabel = "Remove server"
	moveToSecretLabel = "Move to secrets"
	localKindLabel    = "Local program"
	remoteKindLabel   = "Remote URL"
	readOnlyLabel     = "Every tool is read-only"
)

func (u *UI) mcpListBody(d toolsData) fyne.CanvasObject {
	add := widget.NewButtonWithIcon(addServerLabel, kit.ThemedIcon(kit.IconPlus, theme.ColorNameForeground), func() {
		u.navigate(desktop.Route{Name: desktop.RouteMCP, ID: desktop.NewEntry})
	})
	add.Importance = widget.HighImportance

	parts := []fyne.CanvasObject{titleBar(desktop.MCPTitle, add)}

	if d.ConfigErr != nil {
		return page(append(parts, kit.Wrapped(sentence(d.ConfigErr.Error())))...)
	}

	if d.Config.ServersError != "" {
		parts = append(parts, warningLabel(sentence(d.Config.ServersError), true))
	}

	for _, s := range d.Config.Servers {
		if s.PlainAuthorization {
			parts = append(parts, u.plainHeaderBanner(s))
		}
	}

	rows := make([]fyne.CanvasObject, 0, len(d.Config.Servers))

	for _, s := range d.Config.Servers {
		route := desktop.Route{Name: desktop.RouteMCP, ID: s.Name}
		n := len(desktop.RulesFor(desktop.ServerRuleKey(s.Name), d.Rules.Rules))

		status, tone := desktop.ServerStatus(s, d.Status.Sessions[s.Name], d.SessionsKnown())

		rows = append(rows, newTapRow(serverRow(s, n, status, tone), func() {
			u.navigate(route)
		}))
	}

	if len(rows) == 0 {
		rows = append(rows, note("Nothing is published."))
	}

	return page(append(parts,
		kit.Card(nil, rows...),
		kit.Muted("Agents start them with ladulas mcp serve <name>."),
	)...)
}

// serverRow is a server's row: what it is, its command line or URL, its
// secrets and its rules.
func serverRow(s frontend.MCPServer, rules int, status, tone string) fyne.CanvasObject {
	icon := kit.IconServer
	if s.Remote() {
		icon = kit.IconGlobe
	}

	name := kit.Bold(s.Name)

	head := []fyne.CanvasObject{name, container.NewCenter(kit.NewPill(desktop.ServerKind(s)))}
	if s.ReadOnly {
		head = append(head, container.NewCenter(kit.NewPill("Read-only")))
	}

	line := kit.Mono(desktop.ServerLine(s))
	line.Truncation = fyne.TextTruncateEllipsis
	line.Importance = widget.LowImportance

	secretsText, warn := desktop.ServerSecrets(s)
	secrets := kit.Muted(secretsText)

	if warn {
		secrets.Importance = widget.WarningImportance
	}

	state := kit.NewPill(status)
	state.SetTone(pillTone(tone))

	// Fixed columns, as the mockup draws them, so that the counts and the
	// pills line up from row to row.
	right := container.NewHBox(
		kit.Column(180, secrets),
		kit.Column(70, kit.Muted(desktop.RulesCount(rules))),
		kit.Column(150, state),
		container.NewCenter(widget.NewIcon(theme.NavigateNextIcon())),
	)

	return container.NewBorder(nil, nil,
		kit.InsetLeading(container.NewCenter(kit.NewIconView(icon, theme.ColorNamePrimary, 20))),
		kit.InsetTrailing(right),
		container.New(kit.HeadBody{}, container.NewHBox(head...), line))
}

// plainHeaderBanner is the one warning about a plain value: a remote
// server's Authorization header in the file as it is sent, with the way to
// move it into the store.
func (u *UI) plainHeaderBanner(s frontend.MCPServer) fyne.CanvasObject {
	header := "Authorization"

	for _, h := range s.Headers {
		if strings.EqualFold(h.Name, "Authorization") {
			header = h.Name
		}
	}

	secret := desktop.SuggestSecretName(s.Name, "authorization")

	move := widget.NewButton(moveToSecretLabel, func() {
		u.act("Moved to "+secret+".", func() error {
			_, err := u.host.Tools().MoveHeaderToSecret(s.Name, header, secret)
			if err == nil {
				u.do(func() {
					if u.route.Name == desktop.RouteMCP {
						u.navigate(u.route)
					}
				})
			}

			return err
		})
	})

	text := kit.Wrapped(s.Name + " sends an Authorization header written in plain text in mcp.json.")
	text.Importance = widget.WarningImportance

	return kit.Banner(container.NewBorder(nil, nil,
		container.NewCenter(kit.NewIconView(kit.IconAlert, theme.ColorNameWarning, 16)),
		container.NewCenter(kit.Secondary(move)), text))
}

// serverEditor is a server's page.
type serverEditor struct {
	obj fyne.CanvasObject

	previous string
	name     *widget.Entry
	kind     *widget.RadioGroup
	command  *widget.Entry
	args     *widget.Entry
	url      *widget.Entry
	env      *varsEditor
	headers  *varsEditor
	readOnly *widget.Check
	said     *widget.Label
	save     *widget.Button
}

// mcpEditor is the page of the server called id, or of a new one.
func (u *UI) mcpEditor(d toolsData, id string) *serverEditor {
	list := desktop.Route{Name: desktop.RouteMCP}
	back := u.backTo(desktop.MCPTitle, list)

	var (
		server frontend.MCPServer
		found  bool
	)

	for _, s := range d.Config.Servers {
		if s.Name == id {
			server, found = s, true
		}
	}

	e := &serverEditor{}

	if !found && id != desktop.NewEntry {
		e.obj = page(back, kit.Heading(id), kit.Wrapped(id+" is not published."))

		return e
	}

	if found {
		e.previous = server.Name
	}

	what := "the MCP server " + server.Name

	e.name = widget.NewEntry()
	e.name.SetPlaceHolder("name")
	e.name.SetText(server.Name)
	e.name.TextStyle.Monospace = true

	e.command = widget.NewEntry()
	e.command.SetText(server.Command)
	e.command.TextStyle.Monospace = true

	e.args = widget.NewEntry()
	e.args.SetText(quoteArgs(server.Args))
	e.args.TextStyle.Monospace = true

	e.url = widget.NewEntry()
	e.url.SetPlaceHolder("https://")
	e.url.SetText(server.URL)

	e.env = u.newVarsEditor(server.Name, what, "Add variable", server.Env)
	e.headers = u.newVarsEditor(server.Name, what, "Add header", server.Headers)

	local := container.NewVBox(field("Command", e.command), field("Arguments", e.args),
		kit.Subheading("Environment"), e.env.obj)
	remote := container.NewVBox(field("URL", e.url), kit.Subheading("Headers"), e.headers.obj)

	e.kind = widget.NewRadioGroup([]string{localKindLabel, remoteKindLabel}, func(choice string) {
		kit.ShowIf(local, choice != remoteKindLabel)
		kit.ShowIf(remote, choice == remoteKindLabel)
	})
	e.kind.Horizontal = true
	e.kind.Required = true

	if server.Remote() {
		e.kind.SetSelected(remoteKindLabel)
	} else {
		e.kind.SetSelected(localKindLabel)
	}

	e.readOnly = widget.NewCheck(readOnlyLabel, nil)
	e.readOnly.SetChecked(server.ReadOnly)

	e.said = newSaid()

	head := []fyne.CanvasObject{field("Name", e.name)}
	if found {
		serve := kit.Mono("ladulas mcp serve " + server.Name)
		serve.Importance = widget.LowImportance
		head = append(head, serve)
	}

	title := server.Name
	if !found {
		title = "New MCP server"
	}

	heading := fyne.CanvasObject(kit.Heading(title))

	if found {
		if status, tone := desktop.ServerStatus(server, d.Status.Sessions[server.Name], d.SessionsKnown()); status != "" {
			state := kit.NewPill(status)
			state.SetTone(pillTone(tone))
			heading = titleBar(title, state)
		}
	}

	sections := []fyne.CanvasObject{
		back,
		heading,
		kit.Card(nil, head...),
		kit.Section("How it runs", "", kit.InsetLeading(e.kind), local, remote),
		kit.Card(nil, kit.InsetLeading(e.readOnly)),
	}

	if found {
		sections = append(sections, u.rulesCard(desktop.ServerRuleKey(server.Name),
			desktop.RulesFor(desktop.ServerRuleKey(server.Name), d.Rules.Rules)))
	}

	sections = append(sections, e.said)

	var remove *widget.Button

	if found {
		remove = widget.NewButton(removeServerLabel, func() {
			u.Confirm("Remove "+server.Name+"?", "Agents can no longer start it.", "Remove", func() {
				u.Go(func() {
					_, err := u.host.Tools().DeleteMCPServer(server.Name)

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
		u.saveServer(e, list)
	})

	e.obj = editorPage(editorFooter(remove, cancel, e.save), sections...)

	return e
}

// entry is the server as the page stands.
func (e *serverEditor) entry() (frontend.MCPServer, error) {
	s := frontend.MCPServer{
		Name:     strings.TrimSpace(e.name.Text),
		Type:     "stdio",
		ReadOnly: e.readOnly.Checked,
	}

	if e.kind.Selected == remoteKindLabel {
		s.Type = "http"
		s.URL = strings.TrimSpace(e.url.Text)
		s.Headers = e.headers.values()

		return s, nil
	}

	args, err := desktop.SplitArgs(e.args.Text)
	if err != nil {
		return s, err
	}

	s.Command = strings.TrimSpace(e.command.Text)
	s.Args = args
	s.Env = e.env.values()

	return s, nil
}

func (u *UI) saveServer(e *serverEditor, list desktop.Route) {
	s, err := e.entry()
	if err != nil {
		setSaid(e.said, sentence(err.Error()))

		return
	}

	e.save.Disable()
	setSaid(e.said, "")

	u.Go(func() {
		_, err := u.host.Tools().SaveMCPServer(e.previous, s)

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

// quoteArgs is an argument list as the arguments field shows it.
func quoteArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}

	return desktop.QuoteArgs(args)
}
