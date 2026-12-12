package desktopui

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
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

// screenshotsEnv names the directory TestScreenshots writes to. Without it
// the test is skipped: it is for a person looking at the pages, not for CI.
const screenshotsEnv = "LADULAS_SCREENSHOTS"

// TestScreenshots draws the Tools pages, their editors and the Rules page's
// problems with sample data at the window's size, in the light theme, and
// writes each as a PNG:
//
//	LADULAS_SCREENSHOTS=/tmp/shots go test -tags gui -run TestScreenshots ./internal/desktopui/
func TestScreenshots(t *testing.T) {
	dir := os.Getenv(screenshotsEnv)
	if dir == "" {
		t.Skip("set " + screenshotsEnv + " to a directory to draw the pages into")
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	u, h, onUI := newUI(t, bridge.Options{})

	onUI(func() {
		kit.SetAppearance(u.App, kit.AppearanceLight)
		u.Window.Resize(fyne.NewSize(1120, 760))
		u.Window.Show()
	})

	tools := sampleTools()
	tools.cfg.Servers = append(tools.cfg.Servers,
		frontend.MCPServer{Name: "linear", Type: "http", URL: "https://mcp.linear.app/mcp", SignedIn: true},
		frontend.MCPServer{Name: "kubernetes", Type: "stdio", Command: "kubernetes-mcp-server",
			Args: []string{"--read-only"}, ReadOnly: true},
	)
	tools.cfg.Commands = append(tools.cfg.Commands,
		frontend.PublishedCommand{Name: "kubectl", Description: "Kubernetes, read-only contexts",
			CwdAllow: []string{"~/Projects", "project:elephant-platform"}, Timeout: 5 * time.Minute,
			Env: []frontend.ConfigVar{{Name: "KUBECONFIG", Value: "{{local://kube/config}}",
				Refs: []string{"local://kube/config"}}}},
	)
	tools.strict = frontend.StrictMarks{Folders: []string{"tt/elephant/"}}
	tools.secrets = frontend.SecretsConfig{
		VaultAddr: "https://vault.example", APITemplate: "https://{name}.api.example",
		Profiles: []frontend.SecretsProfile{{
			Name: "stage", VaultAddr: "https://vault.stage.example",
			Variables: []string{"PREFIX", "TOKEN"}, APIEndpoints: []string{"repository"},
			Vars: []frontend.ConfigVar{
				{Name: "PREFIX", Value: "tt/stage"},
				{Name: "TOKEN", Value: "{{local://stage/token}}", Refs: []string{"local://stage/token"}},
			},
			Endpoints: []frontend.ConfigVar{{Name: "repository", Value: "https://repo.stage.example"}},
		}},
	}
	tools.vault = frontend.VaultHealth{Address: "https://vault.example", State: frontend.VaultReachable}
	lastRead := time.Now().Add(-26 * time.Hour)
	tools.seen = []frontend.SeenVaultPath{
		{Addr: "https://vault.example", Path: "secret/prod/db", LastSeen: lastRead},
		{Addr: "https://vault.example", Path: "secret/prod/kafka", LastSeen: lastRead},
		{Addr: "https://vault.example", Path: "secret/dev/db", LastSeen: lastRead},
		{Addr: "https://vault.stage.example", Path: "kv/ci", LastSeen: lastRead},
	}
	tools.strict.Vault = []keystore.VaultMark{{Addr: "https://vault.example", Path: "secret/prod/"}}
	tools.status = frontend.ToolsStatus{
		Sessions: map[string][]frontend.RunningSession{
			"grafana": {{Server: "grafana", Machine: "horatio"}},
		},
		HandedOut: map[string]time.Time{
			"local://grafana/token": time.Now().Add(-2 * time.Hour),
			"local://top":           time.Now().Add(-48 * time.Hour),
		},
	}
	h.tools = tools

	h.rules = &fakeRules{list: frontend.ToolRules{
		Path:   "/home/hugo/.local/share/ladulas/rules.db",
		Loaded: true,
		Rules: []frontend.ToolRule{
			{ID: "gh-pr-view", Effect: "allow", Match: `{"command":"gh","argv":["pr","view","**"]}`},
			{ID: "grafana-read", Class: "read-only", Match: `{"server":"grafana"}`},
		},
		Problems: []frontend.RuleProblem{
			{Rule: "old", Text: "rule old is not one of the rules in force: it was put back outside ladulasd, and is not in force"},
			{Text: "rule no-push was removed outside ladulasd"},
		},
	}}

	onUI(func() {
		u.listProjects = func() ([]string, error) {
			return []string{"elephant-platform", "elephant-repository", "ladulas"}, nil
		}
	})

	poll(u)

	shot := func(name string) {
		t.Helper()

		// What a page reads lands a moment after it is drawn.
		time.Sleep(300 * time.Millisecond)
		u.Wait()

		var img []byte

		onUI(func() {
			f, err := os.Create(filepath.Join(dir, name+".png"))
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = f.Close() }()

			if err := png.Encode(f, u.Window.Canvas().Capture()); err != nil {
				t.Fatal(err)
			}

			img = []byte{1}
		})

		if img == nil {
			t.Fatalf("%s was not drawn", name)
		}
	}

	page := func(route desktop.Route, want, name string) {
		t.Helper()

		onUI(func() {
			if u.sheet != nil {
				u.sheet.close()
			}
		})

		openTools(t, u, onUI, route, want)
		shot(name)
	}

	page(desktop.Route{Name: desktop.RouteMCP}, "grafana", "01-mcp-list")
	page(desktop.Route{Name: desktop.RouteMCP, ID: "grafana"}, "Environment", "02-mcp-editor-local")
	page(desktop.Route{Name: desktop.RouteMCP, ID: "sentry"}, "Headers", "03-mcp-editor-remote")
	page(desktop.Route{Name: desktop.RouteMCP, ID: desktop.NewEntry}, "New MCP server", "04-mcp-new")
	page(desktop.Route{Name: desktop.RouteCommands}, "kubectl", "05-commands-list")
	page(desktop.Route{Name: desktop.RouteCommands, ID: "kubectl"}, descriptionLabel, "06-command-editor")

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, addProjectLabel) }))
	eventually(t, "the projects are offered", func() bool {
		return read(onUI, func() bool {
			return u.sheet != nil && strings.Contains(allTexts(u.sheet.body), "project:ladulas")
		})
	})
	shot("07-command-project-picker")

	onUI(func() {
		u.openSecretPicker("grafana", "the MCP server grafana", "GRAFANA_TOKEN", func(string) {})
	})
	shot("07b-secret-picker")

	page(desktop.Route{Name: desktop.RouteSecrets}, "Reachable", "08-secrets-top")
	page(desktop.Route{Name: desktop.RouteSecrets, ID: "tt/elephant"}, "stage", "09-secrets-folder")
	page(desktop.Route{Name: desktop.RouteSecrets, ID: "grafana"}, "MCP grafana", "09a-secrets-used")
	page(desktop.Route{Name: desktop.RouteVault}, "https://vault.example", "09b-vault-addresses")
	page(desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID("https://vault.example", "secret/prod")},
		"kafka", "09c-vault-folder")
	// Narrow enough that the cards go under the list.
	onUI(func() { u.Window.Resize(fyne.NewSize(800, 760)) })
	page(desktop.Route{Name: desktop.RouteSecrets}, "Reachable", "09f-secrets-narrow")
	onUI(func() { u.Window.Resize(fyne.NewSize(1120, 760)) })
	page(desktop.Route{Name: desktop.RouteProfile, ID: "stage"}, "https://repo.stage.example", "10-profile-editor")
	page(desktop.Route{Name: desktop.RouteProfile, ID: desktop.NewEntry}, "New profile", "11-profile-new")

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteRules})
	})
	eventually(t, "the rules are drawn", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.page) }), desktop.RuleProblemsHeading)
	})
	shot("12-rules-problems")

	onUI(func() {
		u.openSecretSheet(secretSheetFor{name: "grafana/"})
	})
	shot("13-new-secret-sheet")

	// Last, since the question stays over whatever is drawn after it.
	page(desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID("https://vault.example", "secret")},
		"prod", "09d-vault-mount")

	// Forget on secret/prod/, which a mark covers, asks first and says
	// the mark stays.
	onUI(func() {
		var forget []*widget.Button

		walk(u.page, func(o fyne.CanvasObject) {
			if b, ok := o.(*widget.Button); ok && b.Text == desktop.ForgetLabel {
				forget = append(forget, b)
			}
		})

		if len(forget) == 2 {
			test.Tap(forget[1])
		}
	})
	shot("09e-vault-forget-asks")
}
