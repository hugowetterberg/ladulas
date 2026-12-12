package desktopui

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

// fakeTools is what the daemon publishes and keeps, as a front end would
// hand it over.
type fakeTools struct {
	mu      sync.Mutex
	cfg     frontend.ToolsConfig
	names   []string
	values  map[string]string
	moved   []string
	deleted []string
	saved   []string
	secrets frontend.SecretsConfig
	strict  frontend.StrictMarks
	seen    []frontend.SeenVaultPath
	// lift is the person's answer to a lift.
	lift bool
	// vault is what sys/health says.
	vault frontend.VaultHealth
	// status is what runs and what was handed out.
	status frontend.ToolsStatus
}

func (f *fakeTools) SeenVaultPaths() ([]frontend.SeenVaultPath, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.seen), nil
}

func (f *fakeTools) ForgetSeenVaultPaths(addr, path string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	before := len(f.seen)
	f.seen = slices.DeleteFunc(f.seen, func(s frontend.SeenVaultPath) bool {
		if s.Addr != addr {
			return false
		}

		if path == "" || strings.HasSuffix(path, "/") {
			return strings.HasPrefix(s.Path, path)
		}

		return s.Path == path
	})

	return before - len(f.seen), nil
}

func (f *fakeTools) SetVaultStrict(addr, path string, strict bool) (frontend.StrictMarks, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	mark := keystore.VaultMark{Addr: addr, Path: path}

	switch {
	case strict && !slices.Contains(f.strict.Vault, mark):
		f.strict.Vault = append(f.strict.Vault, mark)
	case !strict && f.lift:
		f.strict.Vault = slices.DeleteFunc(f.strict.Vault, func(m keystore.VaultMark) bool { return m == mark })
	}

	return f.strict, !strict && f.lift, nil
}

func (f *fakeTools) StrictMarks() (frontend.StrictMarks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.strict, nil
}

func (f *fakeTools) SetStrict(target string, strict bool) (frontend.StrictMarks, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	list := &f.strict.Names
	if strings.HasSuffix(target, "/") {
		list = &f.strict.Folders
	}

	switch {
	case strict && !slices.Contains(*list, target):
		*list = append(*list, target)
	case !strict && f.lift:
		*list = slices.DeleteFunc(*list, func(s string) bool { return s == target })
	}

	return f.strict, !strict && f.lift, nil
}

func (f *fakeTools) ToolsConfig() (frontend.ToolsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.cfg, nil
}

func (f *fakeTools) SaveMCPServer(previous string, server frontend.MCPServer) (frontend.ToolsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.saved = append(f.saved, previous+">"+server.Name)

	f.cfg.Servers = slices.DeleteFunc(f.cfg.Servers, func(s frontend.MCPServer) bool { return s.Name == previous })
	f.cfg.Servers = append(f.cfg.Servers, server)

	return f.cfg, nil
}

func (f *fakeTools) DeleteMCPServer(name string) (frontend.ToolsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleted = append(f.deleted, name)

	return f.cfg, nil
}

func (f *fakeTools) SaveCommand(previous string, cmd frontend.PublishedCommand) (frontend.ToolsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.saved = append(f.saved, previous+">"+cmd.Name)

	f.cfg.Commands = slices.DeleteFunc(f.cfg.Commands, func(c frontend.PublishedCommand) bool { return c.Name == previous })
	f.cfg.Commands = append(f.cfg.Commands, cmd)

	return f.cfg, nil
}

func (f *fakeTools) DeleteCommand(name string) (frontend.ToolsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleted = append(f.deleted, name)

	return f.cfg, nil
}

func (f *fakeTools) MoveHeaderToSecret(server, header, secret string) (frontend.ToolsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.moved = append(f.moved, server+" "+header+" "+secret)

	return f.cfg, nil
}

func (f *fakeTools) SecretNames() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.names), nil
}

func (f *fakeTools) SetSecret(name, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.values == nil {
		f.values = map[string]string{}
	}

	f.values[name] = value

	if !slices.Contains(f.names, name) {
		f.names = append(f.names, name)
	}

	return nil
}

func (f *fakeTools) DeleteSecret(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleted = append(f.deleted, name)

	return nil
}

func (f *fakeTools) SecretsConfig() (frontend.SecretsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.secrets, nil
}

func (f *fakeTools) SetSecretsConfig(vaultAddr string, cache bool, apiTemplate string) (frontend.SecretsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.secrets.VaultAddr, f.secrets.Cache, f.secrets.APITemplate = vaultAddr, cache, apiTemplate

	return f.secrets, nil
}

func (f *fakeTools) SaveSecretsProfile(previous string, p frontend.SecretsProfile) (frontend.SecretsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.saved = append(f.saved, "profile "+previous+">"+p.Name)
	f.secrets.Profiles = slices.DeleteFunc(f.secrets.Profiles, func(have frontend.SecretsProfile) bool {
		return have.Name == previous
	})
	f.secrets.Profiles = append(f.secrets.Profiles, p)

	return f.secrets, nil
}

func (f *fakeTools) DeleteSecretsProfile(name string) (frontend.SecretsConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleted = append(f.deleted, "profile "+name)
	f.secrets.Profiles = slices.DeleteFunc(f.secrets.Profiles, func(have frontend.SecretsProfile) bool {
		return have.Name == name
	})

	return f.secrets, nil
}

func (f *fakeTools) profile(name string) (frontend.SecretsProfile, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, p := range f.secrets.Profiles {
		if p.Name == name {
			return p, true
		}
	}

	return frontend.SecretsProfile{}, false
}

func (f *fakeTools) VaultHealth() (frontend.VaultHealth, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.vault.State == "" {
		return frontend.VaultHealth{State: frontend.VaultNotSet}, nil
	}

	return f.vault, nil
}

func (f *fakeTools) ToolsStatus() (frontend.ToolsStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.status, nil
}

func (f *fakeTools) lastSaved() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.saved)
}

func (f *fakeTools) server(name string) (frontend.MCPServer, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, s := range f.cfg.Servers {
		if s.Name == name {
			return s, true
		}
	}

	return frontend.MCPServer{}, false
}

func sampleTools() *fakeTools {
	return &fakeTools{
		cfg: frontend.ToolsConfig{
			Servers: []frontend.MCPServer{
				{
					Name: "grafana", Type: "stdio", Command: "mcp-grafana", Args: []string{"-t", "stdio"},
					Env: []frontend.ConfigVar{
						{Name: "GRAFANA_URL", Value: "https://grafana.example"},
						{
							Name: "GRAFANA_TOKEN", Value: "{{local://grafana/token}}",
							Refs: []string{"local://grafana/token"},
						},
					},
				},
				{
					Name: "sentry", Type: "http", URL: "https://mcp.sentry.dev/mcp",
					Headers:            []frontend.ConfigVar{{Name: "Authorization", Value: "Bearer x"}},
					PlainAuthorization: true,
				},
			},
			Commands: []frontend.PublishedCommand{{
				Name: "gh", Description: "GitHub", CwdAllow: []string{"project:ladulas"},
				Timeout: 2 * time.Minute,
			}},
		},
		names: []string{"grafana/token", "grafana/loki-token", "tt/elephant/stage/relay", "tt/elephant/key", "top"},
	}
}

// allTexts is texts with what the Tools pages draw beside labels: pills,
// buttons, links and what is typed in the fields.
func allTexts(o fyne.CanvasObject) string {
	out := []string{texts(o)}

	walk(o, func(o fyne.CanvasObject) {
		switch w := o.(type) {
		case *kit.Pill:
			out = append(out, w.Text())
		case *widget.Button:
			out = append(out, w.Text)
		case interface{ Base() *widget.Button }:
			out = append(out, w.Base().Text)
		case *widget.Hyperlink:
			out = append(out, w.Text)
		case *widget.Entry:
			if !w.Password {
				out = append(out, w.Text)
			}
		}
	})

	return strings.Join(out, "\n")
}

// openTools puts the window on a Tools route and waits for it to be read.
func openTools(t *testing.T, u *UI, onUI func(func()), route desktop.Route, want string) {
	t.Helper()

	onUI(func() {
		u.navigate(route)
	})

	eventually(t, "the page says "+want, func() bool {
		return strings.Contains(read(onUI, func() string { return allTexts(u.page) }), want)
	})
}

func TestToolsSidebarCountsAndList(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	poll(u)

	eventually(t, "the sidebar counts what is published", func() bool {
		return read(onUI, func() bool {
			return u.nav.mcp.Badge() == "2" && u.nav.commands.Badge() == "1" && u.nav.secrets.Badge() == "5"
		})
	})

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteMCP}, "grafana")

	page := read(onUI, func() string { return allTexts(u.page) })

	for _, want := range []string{
		"mcp-grafana -t stdio", "1 secret", "Local program", "Remote",
		"Plain Authorization header", "sentry sends an Authorization header",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the MCP list does not say %q:\n%s", want, page)
		}
	}

	if !read(onUI, func() bool { return u.nav.mcp.Selected() }) {
		t.Error("the sidebar does not highlight MCP servers")
	}

	// Move to secrets asks the daemon to move the header, value unseen.
	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, moveToSecretLabel) }))

	eventually(t, "the header is moved", func() bool {
		tools.mu.Lock()
		defer tools.mu.Unlock()

		return slices.Equal(tools.moved, []string{"sentry Authorization sentry/authorization"})
	})
}

func TestMCPEditorPicksASecretAndSaves(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteMCP, ID: "grafana"}, "Environment")

	if desktop.SlideOf(desktop.Route{Name: desktop.RouteMCP}, desktop.Route{Name: desktop.RouteMCP, ID: "grafana"}) != desktop.SlideIn {
		t.Error("opening a server does not slide in")
	}

	page := read(onUI, func() string { return allTexts(u.page) })

	// The reference is drawn as the secret it names, not as its text.
	drawn := read(onUI, func() string {
		row := u.serverEdit.env.vars[1]
		if row.value.Visible() || !row.secret.Visible() {
			return ""
		}

		return row.secret.Text
	})

	if drawn != "grafana/token" {
		t.Errorf("the referenced variable is drawn as %q:\n%s", drawn, page)
	}

	// A new variable, its secret picked from the list.
	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, "Add variable") }))

	onUI(func() {
		editor := u.serverEdit.env
		last := editor.vars[len(editor.vars)-1]
		last.name.SetText("LOKI_TOKEN")
		u.openSecretPicker("grafana", "the MCP server grafana", "LOKI_TOKEN", last.setValue)
	})

	eventually(t, "the picker lists the folder's secrets", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.sheet.body) }), "grafana/token")
	})

	onUI(func() {
		var row *kit.NavRow

		walk(u.sheet.body, func(o fyne.CanvasObject) {
			if r, ok := o.(*kit.NavRow); ok && row == nil {
				if strings.Contains(texts(r), "grafana/loki-token") {
					row = r
				}
			}
		})

		test.Tap(row)
	})

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, "Save") }))

	eventually(t, "the server is saved", func() bool {
		return slices.Contains(tools.lastSaved(), "grafana>grafana")
	})

	saved, _ := tools.server("grafana")

	var loki string

	for _, v := range saved.Env {
		if v.Name == "LOKI_TOKEN" {
			loki = v.Value
		}
	}

	if loki != "{{local://grafana/loki-token}}" {
		t.Errorf("LOKI_TOKEN was saved as %q", loki)
	}

	if !slices.Equal(saved.Args, []string{"-t", "stdio"}) {
		t.Errorf("args were saved as %q", saved.Args)
	}

	if got := read(onUI, func() desktop.Route { return u.route }); got != (desktop.Route{Name: desktop.RouteMCP}) {
		t.Errorf("after saving the route is %+v", got)
	}
}

func TestNewSecretFromAVariable(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	poll(u)

	var got string

	onUI(func() {
		u.openSecretPicker("grafana", "the MCP server grafana", "LOKI_TOKEN", func(v string) { got = v })
	})

	eventually(t, "the picker lists the folder's secrets", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.sheet.body) }), "grafana/token")
	})

	onUI(func() {
		var row *kit.NavRow

		walk(u.sheet.body, func(o fyne.CanvasObject) {
			if r, ok := o.(*kit.NavRow); ok && strings.HasPrefix(texts(r), "New secret") {
				row = r
			}
		})

		test.Tap(row)
	})

	sheetText := read(onUI, func() string { return texts(u.sheet.body) })
	if !strings.Contains(sheetText, "For LOKI_TOKEN on the MCP server grafana.") ||
		!strings.Contains(sheetText, "{{local://grafana/loki-token}}") {
		t.Errorf("the new secret sheet:\n%s", sheetText)
	}

	onUI(func() {
		walk(u.sheet.body, func(o fyne.CanvasObject) {
			if e, ok := o.(*widget.Entry); ok && e.Password {
				e.SetText("s3cret")
			}
		})
	})

	tap(t, u, onUI, read(onUI, func() *kit.Button { return u.sheet.primary }))

	eventually(t, "the reference is handed back", func() bool {
		return read(onUI, func() string { return got }) == "{{local://grafana/loki-token}}"
	})

	tools.mu.Lock()
	value := tools.values["grafana/loki-token"]
	tools.mu.Unlock()

	if value != "s3cret" {
		t.Errorf("the secret was stored as %q", value)
	}
}

func TestCommandEditorSaves(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteCommands}, "project:ladulas")
	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteCommands, ID: "gh"}, descriptionLabel)

	onUI(func() {
		walk(u.page, func(o fyne.CanvasObject) {
			if e, ok := o.(*widget.Entry); ok && e.Text == "2m" {
				e.SetText("5m")
			}
		})
	})

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, "Save") }))

	eventually(t, "the command is saved", func() bool {
		return slices.Contains(tools.lastSaved(), "gh>gh")
	})

	tools.mu.Lock()
	saved := tools.cfg.Commands[len(tools.cfg.Commands)-1]
	tools.mu.Unlock()

	if saved.Timeout != 5*time.Minute || !slices.Equal(saved.CwdAllow, []string{"project:ladulas"}) {
		t.Errorf("gh was saved as %+v", saved)
	}
}

func TestSecretsBrowseOneFolderAtATime(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets}, "tt")

	page := read(onUI, func() string { return allTexts(u.page) })

	for _, want := range []string{"grafana", "2 secrets", "top", desktop.NotUsed} {
		if !strings.Contains(page, want) {
			t.Errorf("the top folder does not say %q:\n%s", want, page)
		}
	}

	if strings.Contains(page, "relay") {
		t.Errorf("the top folder shows a secret from deeper down:\n%s", page)
	}

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets, ID: "tt/elephant"}, "stage")

	page = read(onUI, func() string { return allTexts(u.page) })
	if !strings.Contains(page, "key") || !strings.Contains(page, "1 secret") {
		t.Errorf("tt/elephant:\n%s", page)
	}

	// grafana/token is used by the grafana server.
	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets, ID: "grafana"}, "MCP grafana")
}

// locks are the Strict locks on the page, in the order drawn.
func locks(o fyne.CanvasObject) []*kit.StrictLock {
	var out []*kit.StrictLock

	walk(o, func(o fyne.CanvasObject) {
		if l, ok := o.(*kit.StrictLock); ok {
			out = append(out, l)
		}
	})

	return out
}

func TestSecretsStrictMarksAndAsksToLift(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets}, "tt")

	// The top folder: grafana, tt, then the secret top.
	boxes := read(onUI, func() []*kit.StrictLock { return locks(u.page) })
	if len(boxes) != 3 {
		t.Fatalf("want three Strict locks at the top, got %d", len(boxes))
	}

	onUI(func() { test.Tap(boxes[1]) })
	u.Wait()

	eventually(t, "tt/ is marked", func() bool {
		m, _ := tools.StrictMarks()
		return slices.Contains(m.Folders, "tt/")
	})

	// Below a strict folder a row says where its strictness comes from.
	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets, ID: "tt/elephant"}, desktop.StrictThrough("tt/"))

	// A lift nobody approves leaves the mark.
	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets}, "tt")

	eventually(t, "the tt lock is drawn shut", func() bool {
		b := read(onUI, func() []*kit.StrictLock { return locks(u.page) })
		return len(b) == 3 && read(onUI, func() bool { return b[1].State() == kit.LockStrict })
	})

	boxes = read(onUI, func() []*kit.StrictLock { return locks(u.page) })
	onUI(func() { test.Tap(boxes[1]) })
	u.Wait()

	if m, _ := tools.StrictMarks(); !slices.Contains(m.Folders, "tt/") {
		t.Errorf("a refused lift cleared the mark: %+v", m)
	}

	tools.mu.Lock()
	tools.lift = true
	tools.mu.Unlock()

	eventually(t, "the tt lock is drawn shut again", func() bool {
		b := read(onUI, func() []*kit.StrictLock { return locks(u.page) })
		return len(b) == 3 && read(onUI, func() bool { return b[1].State() == kit.LockStrict })
	})

	boxes = read(onUI, func() []*kit.StrictLock { return locks(u.page) })
	onUI(func() { test.Tap(boxes[1]) })
	u.Wait()

	if m, _ := tools.StrictMarks(); slices.Contains(m.Folders, "tt/") {
		t.Errorf("an approved lift left the mark: %+v", m)
	}
}

// The Vault view lists the addresses, then browses one folder at a time
// from the mounts down, and its Strict lock marks at the row's address.
func TestVaultPathsBrowseAndMark(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	tools.seen = []frontend.SeenVaultPath{
		{Addr: "https://vault.example", Path: "secret/prod/db"},
		{Addr: "https://vault.example", Path: "secret/dev/db"},
		{Addr: "https://other.example", Path: "kv/ci"},
	}
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets}, desktop.VaultTitle)

	if page := read(onUI, func() string { return allTexts(u.page) }); !strings.Contains(page, "3 paths read") {
		t.Errorf("the Secrets page does not lead to the Vault view:\n%s", page)
	}

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteVault}, "https://vault.example")

	if !read(onUI, func() bool { return u.nav.secrets.Selected() }) {
		t.Error("the sidebar does not highlight Secrets on the Vault view")
	}

	at := desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID("https://vault.example", "secret")}
	openTools(t, u, onUI, at, "prod")

	page := read(onUI, func() string { return allTexts(u.page) })
	if strings.Contains(page, "kv") || !strings.Contains(page, "dev") {
		t.Errorf("secret/ at vault.example:\n%s", page)
	}

	// dev, then prod.
	boxes := read(onUI, func() []*kit.StrictLock { return locks(u.page) })
	if len(boxes) != 2 {
		t.Fatalf("want two Strict locks, got %d", len(boxes))
	}

	onUI(func() { test.Tap(boxes[1]) })
	u.Wait()

	eventually(t, "secret/prod/ is marked at its address", func() bool {
		m, _ := tools.StrictMarks()
		return slices.Contains(m.Vault, keystore.VaultMark{Addr: "https://vault.example", Path: "secret/prod/"})
	})

	openTools(t, u, onUI, desktop.Route{
		Name: desktop.RouteVault, ID: desktop.VaultRouteID("https://vault.example", "secret/prod"),
	}, desktop.StrictThrough("secret/prod/"))
}

// A card offers to mark what it hands over strict, beside its references,
// and marking happens at once at the reference's Vault address.
func TestCardMakesAPathStrict(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	card := desktop.Card{ID: "r1", Kind: "secret-resolution", StrictOffers: desktop.StrictOffersFor(
		[]string{"vault://secret/prod/db.password"}, nil, "https://vault.example")}

	var obj fyne.CanvasObject

	onUI(func() { obj = newCardView(u, card, cardOptions{}).obj })

	var link *widget.Hyperlink

	walk(obj, func(o fyne.CanvasObject) {
		if l, ok := o.(*widget.Hyperlink); ok && l.Text == desktop.MakeStrictLabel {
			link = l
		}
	})

	if link == nil {
		t.Fatal("the card offers no mark")
	}

	onUI(func() { test.Tap(link) })

	tap(t, u, onUI, read(onUI, func() *widget.Button {
		return button(obj, "vault://secret/prod/ and everything in it")
	}))

	if m, _ := tools.StrictMarks(); !slices.Contains(m.Vault,
		keystore.VaultMark{Addr: "https://vault.example", Path: "secret/prod/"}) {
		t.Errorf("the folder was not marked: %+v", m.Vault)
	}
}

// A profile opens from the Secrets page as a page of its own, and saves its
// variables and endpoints as written.
func TestProfileEditorSaves(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	tools.secrets.Profiles = []frontend.SecretsProfile{{
		Name: "stage", VaultAddr: "https://vault.stage.example",
		Variables: []string{"PREFIX"},
		Vars:      []frontend.ConfigVar{{Name: "PREFIX", Value: "tt/stage"}},
		Endpoints: []frontend.ConfigVar{{Name: "repository", Value: "https://repo.stage.example"}},
	}}
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets}, "stage")

	onUI(func() {
		var row *kit.NavRow

		walk(u.page, func(o fyne.CanvasObject) {
			if r, ok := o.(*kit.NavRow); ok && strings.Contains(allTexts(r.Content), "stage") {
				row = r
			}
		})

		if row == nil {
			t.Fatal("no profile row")
		}

		test.Tap(row)
	})

	eventually(t, "the profile's page is drawn", func() bool {
		return strings.Contains(read(onUI, func() string { return allTexts(u.page) }), "https://repo.stage.example")
	})

	page := read(onUI, func() string { return allTexts(u.page) })
	for _, want := range []string{"tt/stage", "Vault at https://vault.stage.example", "Profile stage"} {
		if !strings.Contains(page, want) {
			t.Errorf("the profile page does not say %q:\n%s", want, page)
		}
	}

	if !read(onUI, func() bool { return u.nav.secrets.Selected() }) {
		t.Error("the sidebar does not highlight Secrets on a profile")
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, "Add variable") }))

	onUI(func() {
		var entries []*widget.Entry

		walk(u.page, func(o fyne.CanvasObject) {
			if e, ok := o.(*widget.Entry); ok && e.Text == "" && e.PlaceHolder == "NAME" {
				entries = append(entries, e)
			}
		})

		if len(entries) != 1 {
			t.Fatalf("%d empty variable rows", len(entries))
		}

		entries[0].SetText("TOKEN")
	})

	onUI(func() {
		var values []*widget.Entry

		walk(u.page, func(o fyne.CanvasObject) {
			if e, ok := o.(*widget.Entry); ok && e.Text == "" && e.PlaceHolder == "Value, or pick a secret" {
				values = append(values, e)
			}
		})

		if len(values) != 1 {
			t.Fatalf("%d empty values", len(values))
		}

		values[0].SetText("{{local://stage/token}}")
	})

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, "Save") }))

	eventually(t, "the profile is saved", func() bool {
		p, ok := tools.profile("stage")

		return ok && len(p.Vars) == 2 && p.Vars[1].Value == "{{local://stage/token}}" && len(p.Endpoints) == 1 && p.Endpoints[0].Value == "https://repo.stage.example"
	})

	if got := tools.lastSaved(); !slices.Equal(got, []string{"profile stage>stage"}) {
		t.Errorf("saved %v", got)
	}
}

func TestSecretsVaultCardSaysWhetherVaultAnswers(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	tools.secrets.VaultAddr = "https://vault.example"
	tools.vault = frontend.VaultHealth{Address: "https://vault.example", State: frontend.VaultSealed}
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets}, "https://vault.example")

	eventually(t, "the Vault card says it is sealed", func() bool {
		return strings.Contains(read(onUI, func() string { return allTexts(u.page) }), "Sealed")
	})
}

// The MCP list says which servers run and for whom, and a secret's row when
// it was last handed out.
func TestToolsPagesSayWhatRunsAndWhatWasHandedOut(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	tools.status = frontend.ToolsStatus{
		Sessions: map[string][]frontend.RunningSession{
			"grafana": {{Server: "grafana", Machine: "horatio"}},
		},
		HandedOut: map[string]time.Time{"local://grafana/token": time.Now()},
	}
	h.tools = tools

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteMCP}, "grafana")

	page := read(onUI, func() string { return allTexts(u.page) })
	for _, want := range []string{"Running for horatio", "Action needed"} {
		if !strings.Contains(page, want) {
			t.Errorf("the MCP list does not say %q:\n%s", want, page)
		}
	}

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets, ID: "grafana"}, "loki-token")

	page = read(onUI, func() string { return allTexts(u.page) })
	for _, want := range []string{"Handed out " + time.Now().Format("15:04"), "Never"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Secrets page does not say %q:\n%s", want, page)
		}
	}
}

// Add a project offers the synced projects as project: entries, leaving
// out the ones already listed.
func TestCommandEditorPicksAProject(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	h.tools = tools

	onUI(func() {
		u.listProjects = func() ([]string, error) {
			return []string{"elephant-repository", "ladulas"}, nil
		}
	})

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteCommands, ID: "gh"}, descriptionLabel)

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, addProjectLabel) }))

	eventually(t, "the projects are offered", func() bool {
		return read(onUI, func() bool {
			return u.sheet != nil && strings.Contains(allTexts(u.sheet.body), "project:elephant-repository")
		})
	})

	if read(onUI, func() bool { return strings.Contains(allTexts(u.sheet.body), "project:ladulas") }) {
		t.Error("a project already listed is offered again")
	}

	onUI(func() {
		walk(u.sheet.body, func(o fyne.CanvasObject) {
			if r, ok := o.(*kit.NavRow); ok && strings.Contains(allTexts(r.Content), "project:elephant-repository") {
				test.Tap(r)
			}
		})
	})

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, "Save") }))

	eventually(t, "the command is saved", func() bool {
		return slices.Contains(tools.lastSaved(), "gh>gh")
	})

	tools.mu.Lock()
	saved := tools.cfg.Commands[len(tools.cfg.Commands)-1]
	tools.mu.Unlock()

	if !slices.Equal(saved.CwdAllow, []string{"project:ladulas", "project:elephant-repository"}) {
		t.Errorf("gh may run in %v", saved.CwdAllow)
	}
}

// Forget drops what was seen under a row after asking, says that the marks
// stay when one covers it, and leaves the marks alone.
func TestVaultForgetKeepsMarks(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	tools := sampleTools()
	tools.seen = []frontend.SeenVaultPath{
		{Addr: "https://vault.example", Path: "secret/prod/db"},
		{Addr: "https://vault.example", Path: "secret/prod/kafka"},
		{Addr: "https://vault.example", Path: "secret/dev/db"},
	}
	marks := []keystore.VaultMark{{Addr: "https://vault.example", Path: "secret/prod/"}}
	tools.strict.Vault = slices.Clone(marks)
	h.tools = tools

	var asked []string

	onUI(func() {
		u.Confirm = func(title, message, _ string, yes func()) {
			asked = append(asked, title+"\n"+message)
			yes()
		}
	})

	poll(u)

	// secret/ holds dev, then prod: forget the prod folder, which is
	// strict.
	openTools(t, u, onUI, desktop.Route{
		Name: desktop.RouteVault, ID: desktop.VaultRouteID("https://vault.example", "secret"),
	}, "prod")

	var forget []*widget.Button

	onUI(func() {
		walk(u.page, func(o fyne.CanvasObject) {
			if b, ok := asButton(o); ok && b.Text == desktop.ForgetLabel {
				forget = append(forget, b)
			}
		})
	})

	if len(forget) != 2 {
		t.Fatalf("want a Forget on dev and prod, got %d", len(forget))
	}

	tap(t, u, onUI, forget[1])

	eventually(t, "secret/prod/ is forgotten", func() bool {
		seen, _ := tools.SeenVaultPaths()
		return len(seen) == 1 && seen[0].Path == "secret/dev/db"
	})

	if len(asked) != 1 || !strings.Contains(asked[0], "vault://secret/prod/") ||
		!strings.Contains(asked[0], "2 paths") || !strings.Contains(asked[0], "Strict marks are not touched") {
		t.Errorf("asked %q", asked)
	}

	if m, _ := tools.StrictMarks(); !slices.Equal(m.Vault, marks) {
		t.Errorf("forgetting changed the marks: %+v", m.Vault)
	}

	// The mark is still listed, to be found and lifted; nothing seen is
	// under it, so it has no Forget.
	eventually(t, "prod is drawn without a Forget", func() bool {
		return read(onUI, func() bool {
			n := 0

			walk(u.page, func(o fyne.CanvasObject) {
				if b, ok := asButton(o); ok && b.Text == desktop.ForgetLabel {
					n++
				}
			})

			return n == 1 && strings.Contains(allTexts(u.page), "prod")
		})
	})

	// dev is not strict: its question does not talk about marks.
	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, desktop.ForgetLabel) }))

	if len(asked) != 2 || strings.Contains(asked[1], "Strict marks") {
		t.Errorf("asked %q", asked)
	}
}

// The Strict locks and the actions line up from a folder row to a secret
// row, and the configuration sits beside the list at a desktop window's
// width and goes under it only when the window is narrow.
func TestSecretsColumnsAndAside(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	h.tools = sampleTools()

	onUI(func() {
		u.Window.Resize(fyne.NewSize(1120, 760))
		u.Window.Show()
	})

	poll(u)

	openTools(t, u, onUI, desktop.Route{Name: desktop.RouteSecrets}, "top")

	abs := func(o fyne.CanvasObject) fyne.Position {
		return fyne.CurrentApp().Driver().AbsolutePositionForObject(o)
	}

	eventually(t, "the Strict locks line up", func() bool {
		return read(onUI, func() bool {
			boxes := locks(u.page)
			if len(boxes) < 3 {
				return false
			}

			for _, b := range boxes {
				if abs(b).X != abs(boxes[0]).X || b.Size().Width != boxes[0].Size().Width {
					return false
				}
			}

			return true
		})
	})

	// The chevrons of the folders and the way into the Vault view, and
	// the edge of the secret's Delete, all end at one column's edge.
	onUI(func() {
		del := drawnButton(u.page, "Delete")
		folder := locks(u.page)[0]

		if right, strictRight := abs(del).X+del.Size().Width, abs(folder).X+folder.Size().Width; right <= strictRight {
			t.Errorf("Delete ends at %v, left of the Strict column at %v", right, strictRight)
		}
	})

	vaultHeading := func() *widget.Label {
		var found *widget.Label

		walk(u.page, func(o fyne.CanvasObject) {
			if l, ok := o.(*widget.Label); ok && l.Text == "Vault" && found == nil {
				found = l
			}
		})

		return found
	}

	beside := func() bool {
		return read(onUI, func() bool {
			l := vaultHeading()
			b := locks(u.page)

			return l != nil && len(b) > 0 && abs(l).X > abs(b[0]).X+b[0].Size().Width
		})
	}

	eventually(t, "the cards sit beside the list at 1120 px", beside)

	onUI(func() { u.Window.Resize(fyne.NewSize(760, 760)) })

	eventually(t, "the cards go under the list at 760 px", func() bool {
		return !beside() && read(onUI, func() bool {
			l := vaultHeading()
			b := locks(u.page)

			return l != nil && len(b) > 0 && abs(l).Y > abs(b[len(b)-1]).Y
		})
	})
}
