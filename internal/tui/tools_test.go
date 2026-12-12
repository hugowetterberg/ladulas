package tui

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

// What the Tools pages have to get right: that what is published and what
// it hands over can be read off the screen, that a secret is found where its
// name says it is, and that a strict mark goes on at once and comes off only
// through a person — here, if the person is here.

// toolsDaemon is the control socket's side of the Tools pages: the files,
// the store's names and marks, and the lift that waits for a person. A lift
// blocks until the test answers it, as the daemon's does.
type toolsDaemon struct {
	mu sync.Mutex

	cfg     frontend.ToolsConfig
	names   []string
	marks   frontend.StrictMarks
	seen    []frontend.SeenVaultPath
	status  frontend.ToolsStatus
	secrets frontend.SecretsConfig
	health  frontend.VaultHealth
	values  map[string]string

	// lift is where a lift waits for its answer; nil lifts nothing.
	lift chan bool
	// lifts are the marks a lift was asked for.
	lifts []string

	saved   []string
	deleted []string
}

var _ desktop.Tools = (*toolsDaemon)(nil)

func (d *toolsDaemon) ToolsConfig() (frontend.ToolsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.cfg, nil
}

func (d *toolsDaemon) SaveMCPServer(previous string, server frontend.MCPServer) (frontend.ToolsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if server.Name == "" {
		return frontend.ToolsConfig{}, errors.New("a server needs a name")
	}

	server.Env = withRefs(server.Env)
	server.Headers = withRefs(server.Headers)

	i := slices.IndexFunc(d.cfg.Servers, func(s frontend.MCPServer) bool { return s.Name == previous })
	if previous != "" && i >= 0 {
		d.cfg.Servers[i] = server
	} else {
		d.cfg.Servers = append(d.cfg.Servers, server)
	}

	d.saved = append(d.saved, "server "+server.Name)

	return d.cfg, nil
}

func (d *toolsDaemon) DeleteMCPServer(name string) (frontend.ToolsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.cfg.Servers = slices.DeleteFunc(d.cfg.Servers, func(s frontend.MCPServer) bool { return s.Name == name })
	d.deleted = append(d.deleted, "server "+name)

	return d.cfg, nil
}

func (d *toolsDaemon) SaveCommand(previous string, cmd frontend.PublishedCommand) (frontend.ToolsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	cmd.Env = withRefs(cmd.Env)

	i := slices.IndexFunc(d.cfg.Commands, func(c frontend.PublishedCommand) bool { return c.Name == previous })
	if previous != "" && i >= 0 {
		d.cfg.Commands[i] = cmd
	} else {
		d.cfg.Commands = append(d.cfg.Commands, cmd)
	}

	d.saved = append(d.saved, "command "+cmd.Name)

	return d.cfg, nil
}

func (d *toolsDaemon) DeleteCommand(name string) (frontend.ToolsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.cfg.Commands = slices.DeleteFunc(d.cfg.Commands, func(c frontend.PublishedCommand) bool { return c.Name == name })
	d.deleted = append(d.deleted, "command "+name)

	return d.cfg, nil
}

func (d *toolsDaemon) MoveHeaderToSecret(server, header, secret string) (frontend.ToolsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for i, s := range d.cfg.Servers {
		if s.Name != server {
			continue
		}

		for j, h := range s.Headers {
			if h.Name == header {
				d.values[secret] = h.Value
				d.cfg.Servers[i].Headers[j] = frontend.ConfigVar{
					Name: h.Name, Value: desktop.Ref(secret), Refs: []string{"local://" + secret},
				}
			}
		}

		d.cfg.Servers[i].PlainAuthorization = false
	}

	d.names = append(d.names, secret)

	return d.cfg, nil
}

func (d *toolsDaemon) SecretNames() ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return slices.Clone(d.names), nil
}

func (d *toolsDaemon) SetSecret(name, value string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if !slices.Contains(d.names, name) {
		d.names = append(d.names, name)
	}

	d.values[name] = value

	return nil
}

func (d *toolsDaemon) DeleteSecret(name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.names = slices.DeleteFunc(d.names, func(n string) bool { return n == name })
	delete(d.values, name)

	return nil
}

func (d *toolsDaemon) SecretsConfig() (frontend.SecretsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.secrets, nil
}

func (d *toolsDaemon) SetSecretsConfig(vaultAddr string, cache bool, apiTemplate string) (frontend.SecretsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.secrets.VaultAddr, d.secrets.Cache, d.secrets.APITemplate = vaultAddr, cache, apiTemplate
	d.saved = append(d.saved, "resolver")

	return d.secrets, nil
}

func (d *toolsDaemon) StrictMarks() (frontend.StrictMarks, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.marks, nil
}

func (d *toolsDaemon) SetStrict(target string, strict bool) (frontend.StrictMarks, bool, error) {
	if strict {
		d.mu.Lock()
		defer d.mu.Unlock()

		if strings.HasSuffix(target, "/") {
			d.marks.Folders = append(d.marks.Folders, target)
		} else {
			d.marks.Names = append(d.marks.Names, target)
		}

		return d.marks, false, nil
	}

	return d.waitForLift(target, func() {
		d.marks.Folders = slices.DeleteFunc(d.marks.Folders, func(f string) bool { return f == target })
		d.marks.Names = slices.DeleteFunc(d.marks.Names, func(n string) bool { return n == target })
	})
}

func (d *toolsDaemon) SetVaultStrict(addr, path string, strict bool) (frontend.StrictMarks, bool, error) {
	mark := keystore.VaultMark{Addr: addr, Path: path}

	if strict {
		d.mu.Lock()
		defer d.mu.Unlock()

		d.marks.Vault = append(d.marks.Vault, mark)

		return d.marks, false, nil
	}

	return d.waitForLift("vault://"+path, func() {
		d.marks.Vault = slices.DeleteFunc(d.marks.Vault, func(v keystore.VaultMark) bool { return v == mark })
	})
}

// waitForLift is the daemon putting a STRICT_LIFT request to a person and
// waiting for the answer.
func (d *toolsDaemon) waitForLift(target string, lift func()) (frontend.StrictMarks, bool, error) {
	d.mu.Lock()
	d.lifts = append(d.lifts, target)
	answer := d.lift
	d.mu.Unlock()

	if answer == nil {
		return d.marks, false, errors.New("no person to ask")
	}

	approved := <-answer

	d.mu.Lock()
	defer d.mu.Unlock()

	if approved {
		lift()
	}

	return d.marks, approved, nil
}

func (d *toolsDaemon) SeenVaultPaths() ([]frontend.SeenVaultPath, error) {
	return d.seen, nil
}

// ForgetSeenVaultPaths is not reached from the terminal's pages.
func (d *toolsDaemon) ForgetSeenVaultPaths(_, _ string) (int, error) {
	return 0, nil
}

func (d *toolsDaemon) SaveSecretsProfile(previous string, p frontend.SecretsProfile) (frontend.SecretsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	p.Variables, p.APIEndpoints = nil, nil
	for _, v := range p.Vars {
		p.Variables = append(p.Variables, v.Name)
	}

	for _, v := range p.Endpoints {
		p.APIEndpoints = append(p.APIEndpoints, v.Name)
	}

	i := slices.IndexFunc(d.secrets.Profiles, func(have frontend.SecretsProfile) bool { return have.Name == previous })
	if previous != "" && i >= 0 {
		d.secrets.Profiles[i] = p
	} else {
		d.secrets.Profiles = append(d.secrets.Profiles, p)
	}

	d.saved = append(d.saved, "profile "+p.Name)

	return d.secrets, nil
}

func (d *toolsDaemon) DeleteSecretsProfile(name string) (frontend.SecretsConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.secrets.Profiles = slices.DeleteFunc(d.secrets.Profiles, func(p frontend.SecretsProfile) bool { return p.Name == name })
	d.deleted = append(d.deleted, "profile "+name)

	return d.secrets, nil
}

func (d *toolsDaemon) VaultHealth() (frontend.VaultHealth, error) {
	return d.health, nil
}

func (d *toolsDaemon) ToolsStatus() (frontend.ToolsStatus, error) {
	return d.status, nil
}

// withRefs is what the daemon does to a saved variable: reads the
// references out of its value.
func withRefs(vars []frontend.ConfigVar) []frontend.ConfigVar {
	out := make([]frontend.ConfigVar, 0, len(vars))

	for _, v := range vars {
		v.Refs = nil

		rest := v.Value
		for {
			start := strings.Index(rest, "{{")
			end := strings.Index(rest, "}}")

			if start < 0 || end < start {
				break
			}

			v.Refs = append(v.Refs, strings.TrimSpace(rest[start+2:end]))
			rest = rest[end+2:]
		}

		out = append(out, v)
	}

	return out
}

// sampleTools is a machine that publishes a little of everything: a local
// server running for an agent machine with a strict secret, a remote one
// with its token written in the file, two commands, secrets two folders
// deep, and Vault paths read at one address.
func sampleTools() *toolsDaemon {
	today := time.Now().Add(-time.Hour)

	return &toolsDaemon{
		values: map[string]string{},
		cfg: frontend.ToolsConfig{
			ServersPath:  "/home/hugo/.config/ladulas/broker/mcp.json",
			CommandsPath: "/home/hugo/.config/ladulas/broker/commands.json",
			Servers: []frontend.MCPServer{
				{
					Name: "grafana", Type: "stdio", Command: "npx",
					Args: []string{"-y", "@grafana/mcp-grafana"}, ReadOnly: true,
					Env: []frontend.ConfigVar{
						{Name: "GRAFANA_URL", Value: "https://grafana.example"},
						{Name: "GRAFANA_TOKEN", Value: "{{local://tt/grafana/token}}", Refs: []string{"local://tt/grafana/token"}},
					},
				},
				{
					Name: "sentry", Type: "http", URL: "https://mcp.sentry.dev/mcp",
					Headers: []frontend.ConfigVar{
						{Name: "Authorization", Value: "Bearer abc123"},
					},
					PlainAuthorization: true,
				},
			},
			Commands: []frontend.PublishedCommand{
				{
					Name: "gh", Description: "GitHub's CLI, as this machine is logged in",
					CwdAllow: []string{"project:ladulas", "~/src"}, Path: "/usr/bin/gh",
					Env: []frontend.ConfigVar{
						{Name: "GH_TOKEN", Value: "{{local://tt/github/token}}", Refs: []string{"local://tt/github/token"}},
					},
				},
				{
					Name: "kubectl", Timeout: 5 * time.Minute,
					Env: []frontend.ConfigVar{
						{Name: "KUBECONFIG_DATA", Value: "{{vault://secret/prod/kube.config}}", Refs: []string{"vault://secret/prod/kube.config"}},
					},
				},
			},
		},
		names: []string{
			"tt/grafana/token", "tt/github/token", "tt/prod/db-password",
			"tt/prod/relay", "personal/npm",
		},
		marks: frontend.StrictMarks{
			Folders: []string{"tt/prod/"},
			Names:   []string{"tt/grafana/token"},
			Vault:   []keystore.VaultMark{{Addr: "https://vault.example", Path: "secret/prod/"}},
		},
		seen: []frontend.SeenVaultPath{
			{Addr: "https://vault.example", Path: "secret/prod/kube", LastSeen: today},
			{Addr: "https://vault.example", Path: "secret/prod/db", LastSeen: today},
			{Addr: "https://vault.example", Path: "secret/stage/db", LastSeen: today},
			{Addr: "https://vault.example", Path: "kv/team/api", LastSeen: today},
		},
		status: frontend.ToolsStatus{
			Sessions: map[string][]frontend.RunningSession{
				"grafana": {{Server: "grafana", Machine: "horatio", Started: today}},
			},
			HandedOut: map[string]time.Time{
				"local://tt/grafana/token": today,
				"local://tt/github/token":  today.AddDate(0, 0, -40),
			},
		},
		secrets: frontend.SecretsConfig{
			VaultAddr: "https://vault.example", Cache: true,
			APITemplate: "https://{name}.api.example",
			Profiles: []frontend.SecretsProfile{
				{Name: "stage", Variables: []string{"API_URL", "TOKEN"},
					Vars: []frontend.ConfigVar{
						{Name: "API_URL", Value: "https://stage.example"},
						{Name: "TOKEN", Value: "{{local://tt/stage/token}}"},
					}},
			},
		},
		health: frontend.VaultHealth{Address: "https://vault.example", State: frontend.VaultReachable},
	}
}

// toolsFixture is a terminal with nothing waiting and the Tools pages a key
// away.
func toolsFixture(t *testing.T) (*model, *stub, *toolsDaemon) {
	t.Helper()

	host := &stub{view: gitView()}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")
	daemon := sampleTools()

	m.tools = daemon
	m.rules = &ruleDaemon{rules: nil}
	m.width, m.height, m.attached = 100, 30, true

	return m, host, daemon
}

// plain is the screen without its colours, which is what every assertion
// here reads: what the words say, since the colours only repeat them.
func plain(m *model) string {
	return ansi.Strip(m.render())
}

// render writes the screen to the renders directory when one is named, for
// a person reading what the pages look like.
func saveRender(t *testing.T, m *model, name string) {
	t.Helper()

	dir := os.Getenv("LADULAS_TUI_RENDERS")
	if dir == "" {
		return
	}

	if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(plain(m)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func lineWith(screen, needle string) string {
	for line := range strings.SplitSeq(screen, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}

	return ""
}

// The MCP page says what each server is, how it runs, what it hands over
// and whether it is running, and flags the token written in the file.
func TestTheMCPPageSaysWhatRunsAndWhatItHandsOver(t *testing.T) {
	m, _, _ := toolsFixture(t)

	press(t, m, "t")

	screen := plain(m)
	saveRender(t, m, "01-mcp")

	for _, want := range []string{
		"[MCP servers 2]",
		"grafana  Local program · read-only",
		"Running for horatio",
		"npx -y @grafana/mcp-grafana",
		"local://tt/grafana/token strict",
		"sentry  Remote",
		"Action needed",
		"Plain Authorization header",
		"sentry sends an Authorization header written in plain text",
		"ladulas mcp serve <name>",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("the MCP page does not say %q:\n%s", want, screen)
		}
	}
}

// The Commands page says where each command may run, whether it is on this
// machine at all, and which secrets it is handed — a Vault one marked
// strict at the configuration's address.
func TestTheCommandsPageSaysWhereEachRuns(t *testing.T) {
	m, _, _ := toolsFixture(t)

	press(t, m, "t", "tab")

	screen := plain(m)
	saveRender(t, m, "02-commands")

	for _, want := range []string{
		"[Commands 2]",
		"runs in project:ladulas, ~/src",
		"/usr/bin/gh",
		"stops after 5m",
		"not on this machine's PATH",
		"vault://secret/prod/kube.config strict",
		"local://tt/github/token",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("the Commands page does not say %q:\n%s", want, screen)
		}
	}
}

// Secrets are browsed a folder at a time, and each says where it is
// configured, when it was last handed out, and how it stands.
func TestSecretsAreBrowsedAFolderAtATime(t *testing.T) {
	m, _, _ := toolsFixture(t)

	press(t, m, "t", "tab", "tab")

	screen := plain(m)
	saveRender(t, m, "03-secrets-top")

	for _, want := range []string{"personal/", "tt/", "Vault paths/", "Resolver", "Reachable", "stage"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the top of Secrets does not say %q:\n%s", want, screen)
		}
	}

	if strings.Contains(screen, "db-password") {
		t.Errorf("a secret two folders down is on the top level:\n%s", screen)
	}

	// tt is the second folder; into it, and into prod.
	press(t, m, "j", "enter")

	screen = plain(m)
	saveRender(t, m, "04-secrets-tt")

	if !strings.Contains(screen, "Secrets / tt") {
		t.Errorf("the breadcrumb does not say where this is:\n%s", screen)
	}

	if line := lineWith(screen, "prod/"); !strings.Contains(line, "[x] Strict") {
		t.Errorf("the strict folder does not say so: %q", line)
	}

	press(t, m, "j", "j", "enter")

	screen = plain(m)
	saveRender(t, m, "05-secrets-prod")

	if line := lineWith(screen, "db-password"); !strings.Contains(line, "Strict (tt/prod/)") ||
		!strings.Contains(line, "Never") {
		t.Errorf("a secret under a strict folder does not say which folder, or when it was handed out: %q", line)
	}

	// esc goes up a folder, and lands on the folder that was opened.
	press(t, m, "esc")

	if row, _ := m.selectedToolsRow(); row.name != "tt/prod" {
		t.Errorf("coming back out landed on %q, not on the folder that was opened", row.name)
	}

	press(t, m, "esc", "esc")

	if m.mode != modeCard {
		t.Errorf("esc at the top of a page did not close the Tools pages")
	}
}

// A secret's row says where it is configured and when it was handed out.
func TestASecretSaysWhereItIsUsed(t *testing.T) {
	m, _, _ := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "j", "enter", "j", "enter")

	screen := plain(m)

	line := lineWith(screen, "token")
	if !strings.Contains(line, "MCP grafana") || !strings.Contains(line, "Handed out") ||
		!strings.Contains(line, "[x] Strict") {
		t.Errorf("the grafana token's row is %q", line)
	}
}

// Finding a secret looks at every level, and esc throws the search away.
func TestFindingASecretLooksEverywhere(t *testing.T) {
	m, _, _ := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "/")
	typeText(t, m, "db")

	screen := plain(m)
	saveRender(t, m, "06-secrets-find")

	if !strings.Contains(screen, "tt/prod/db-password") {
		t.Errorf("the search did not find a secret two folders down:\n%s", screen)
	}

	if strings.Contains(screen, "personal/") {
		t.Errorf("the search left the folders on screen:\n%s", screen)
	}

	press(t, m, "enter", "esc")

	if screen := plain(m); !strings.Contains(screen, "personal/") {
		t.Errorf("esc did not clear the search:\n%s", screen)
	}
}

// Marking is immediate, and needs nobody.
func TestMarkingASecretStrictIsImmediate(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab")

	// personal/ is the first row.
	press(t, m, "s")

	if !slices.Contains(daemon.marks.Folders, "personal/") {
		t.Fatalf("the folder was not marked: %v", daemon.marks.Folders)
	}

	screen := plain(m)

	if !strings.Contains(lineWith(screen, "personal/"), "[x] Strict") {
		t.Errorf("the mark is not drawn:\n%s", screen)
	}

	if !strings.Contains(screen, "Marked personal/ strict.") {
		t.Errorf("the mark is not reported:\n%s", screen)
	}
}

// A row under a strict folder is told to look at the folder: its own mark
// would change nothing.
func TestARowUnderAStrictFolderPointsAtTheFolder(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "j", "enter", "j", "j", "enter", "s")

	if len(daemon.marks.Names) != 1 || len(daemon.lifts) != 0 {
		t.Fatalf("the s on a row under a strict folder changed a mark: %v %v", daemon.marks.Names, daemon.lifts)
	}

	if screen := plain(m); !strings.Contains(screen, "strict through tt/prod/") {
		t.Errorf("the row does not say which mark to lift:\n%s", screen)
	}
}

// Lifting is a person's decision: the request goes to the approvers, this
// terminal among them, and the lift's card comes up here because this is
// where it was asked from. The answer gives the pages back.
func TestLiftingAMarkAsksAPersonAndShowsTheCardHere(t *testing.T) {
	m, _, daemon := toolsFixture(t)
	daemon.lift = make(chan bool)

	press(t, m, "t", "tab", "tab", "j", "enter")

	// prod/ is strict by its own mark: ask for the lift, without running
	// the command, which blocks the way the daemon's call does.
	press(t, m, "j", "j")

	_, cmd := m.Update(keystroke("s"))
	if cmd == nil {
		t.Fatal("s on a strict folder asked nothing")
	}

	screen := plain(m)
	saveRender(t, m, "07-lift-asked")

	if !strings.Contains(lineWith(screen, "prod/"), "lift asked") ||
		!strings.Contains(screen, desktop.StrictLiftAsked) {
		t.Errorf("the row does not say a lift was asked:\n%s", screen)
	}

	done := make(chan strictMsg)
	go func() { done <- cmd().(strictMsg) }()

	// The daemon puts the lift to the approvers; this terminal is one.
	m.present(presentMsg{id: "lift-1", since: time.Now(), view: bridge.RequestView{
		ID: "lift-1", Kind: "strict-lift", Title: "Lift a strict mark", Subject: "tt/prod/",
	}})

	if m.mode != modeCard || m.current() == nil || m.current().id != "lift-1" {
		t.Fatalf("the lift's own card did not come up: mode %d", m.mode)
	}

	saveRender(t, m, "08-lift-card")

	daemon.lift <- true

	m.dismiss("lift-1")

	_, after := m.Update(<-done)
	for after != nil {
		msg := after()
		if msg == nil {
			break
		}

		_, after = m.Update(msg)
	}

	if m.mode != modeTools {
		t.Errorf("the answer did not give the Tools pages back")
	}

	screen = plain(m)

	if !strings.Contains(screen, "Lifted the strict mark on tt/prod/.") {
		t.Errorf("the lift is not reported:\n%s", screen)
	}

	if line := lineWith(screen, "prod/"); !strings.Contains(line, "[ ] Strict") {
		t.Errorf("the lifted mark is still drawn: %q", line)
	}
}

// A lift a person refuses leaves the mark, and says so.
func TestARefusedLiftLeavesTheMark(t *testing.T) {
	m, _, daemon := toolsFixture(t)
	daemon.lift = make(chan bool, 1)
	daemon.lift <- false

	press(t, m, "t", "tab", "tab", "j", "enter", "j", "j", "s")

	screen := plain(m)

	if !strings.Contains(screen, desktop.StrictLiftRefused) {
		t.Errorf("the refusal is not reported:\n%s", screen)
	}

	if !strings.Contains(lineWith(screen, "prod/"), "[x] Strict") {
		t.Errorf("the mark is not drawn after a refused lift:\n%s", screen)
	}
}

// Another card arriving does not pull somebody out of the pages; the key
// line says it is waiting.
func TestAnotherCardWaitsBehindThePages(t *testing.T) {
	m, host, _ := toolsFixture(t)

	press(t, m, "t")
	m.present(presentMsg{id: "req-1", since: time.Now(), view: host.view})

	if m.mode != modeTools {
		t.Fatal("a signature took the screen from the Tools pages")
	}

	if screen := plain(m); !strings.Contains(screen, "1 request waiting") {
		t.Errorf("the pages do not say a request is waiting:\n%s", screen)
	}

	press(t, m, "t")

	if m.mode != modeCard || !strings.Contains(plain(m), "Git signature") {
		t.Errorf("t did not go to the waiting card")
	}
}

// The Vault view lists what has been read, by address then folder, with
// the marks at that address.
func TestTheVaultViewListsWhatHasBeenRead(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "j", "j", "enter")

	screen := plain(m)
	saveRender(t, m, "09-vault-addresses")

	if !strings.Contains(screen, "https://vault.example") || !strings.Contains(screen, "4 paths read, 1 strict mark") {
		t.Fatalf("the Vault view does not list the address:\n%s", screen)
	}

	press(t, m, "enter")

	screen = plain(m)
	saveRender(t, m, "10-vault-mounts")

	if !strings.Contains(screen, "kv/") || !strings.Contains(screen, "secret/") {
		t.Errorf("the address does not list its mounts:\n%s", screen)
	}

	press(t, m, "j", "enter")

	screen = plain(m)
	saveRender(t, m, "11-vault-secret")

	if !strings.Contains(lineWith(screen, "prod/"), "[x] Strict") {
		t.Errorf("the Vault folder's mark is not drawn:\n%s", screen)
	}

	// stage/ is the second; marking it marks it at its address.
	press(t, m, "j", "s")

	if !slices.Contains(daemon.marks.Vault, keystore.VaultMark{Addr: "https://vault.example", Path: "secret/stage/"}) {
		t.Errorf("the Vault mark was not set at the address: %v", daemon.marks.Vault)
	}

	press(t, m, "k", "enter")

	if line := lineWith(plain(m), "kube"); !strings.Contains(line, "Strict (secret/prod/)") {
		t.Errorf("a path under a strict Vault folder does not say which: %q", line)
	}

	saveRender(t, m, "12-vault-prod")
}

// The pages fit a narrow terminal: no line is wider than the screen.
func TestTheToolsPagesFitTheTerminal(t *testing.T) {
	m, _, _ := toolsFixture(t)
	m.width = 72

	press(t, m, "t")

	for _, keys := range [][]string{{}, {"tab"}, {"tab"}, {"j", "enter"}} {
		press(t, m, keys...)

		for line := range strings.SplitSeq(m.render(), "\n") {
			if w := ansi.StringWidth(line); w > m.width {
				t.Errorf("a line is %d wide on a %d terminal: %q", w, m.width, ansi.Strip(line))
			}
		}
	}

	saveRender(t, m, "13-narrow")
}
