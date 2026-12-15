package desktopui

import (
	"fmt"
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
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// screenshotsEnv names the directory TestScreenshots writes to. Without it
// the test is skipped: it is for a person looking at the pages, not for CI.
const screenshotsEnv = "LADULAS_SCREENSHOTS"

// The sizes the pages are drawn at: the window's own, and one narrow
// enough that the Secrets page's cards go under its list.
var (
	screenshotWide   = fyne.NewSize(1120, 760)
	screenshotNarrow = fyne.NewSize(800, 760)
)

// TestScreenshots draws every page, editor and sheet with sample data, in
// the light theme, at the window's size and again narrow, and writes each
// as a PNG — the wide ones at the top of the directory, the narrow ones
// under narrow/:
//
//	LADULAS_SCREENSHOTS=/tmp/shots go test -tags gui -run TestScreenshots ./internal/desktopui/
func TestScreenshots(t *testing.T) {
	dir := os.Getenv(screenshotsEnv)
	if dir == "" {
		t.Skip("set " + screenshotsEnv + " to a directory to draw the pages into")
	}

	t.Run("wide", func(t *testing.T) {
		drawScreenshots(t, dir, screenshotWide)
	})

	t.Run("narrow", func(t *testing.T) {
		drawScreenshots(t, filepath.Join(dir, "narrow"), screenshotNarrow)
	})
}

// screenshotTools is the Tools pages' sample data: servers, commands,
// secrets, Vault paths and what has been handed out.
func screenshotTools() *fakeTools {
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

	return tools
}

// screenshotRules is the Rules page's sample: two rules and two problems.
func screenshotRules() *fakeRules {
	return &fakeRules{list: frontend.ToolRules{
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
}

// screenshotHistory is the Activity page's sample: one decision.
func screenshotHistory() []*ladulasv1.AuditEntry {
	return []*ladulasv1.AuditEntry{{
		EntryId:   "audit-1",
		Event:     ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
		RequestId: "past-1",
		Request:   sshAuthRequest("past-1", false).Msg,
		Response: &ladulasv1.ApprovalResponse{
			Decision: ladulasv1.Decision_DECISION_APPROVE,
			Source:   ladulasv1.DecisionSource_DECISION_SOURCE_USER,
			Reason:   "approved at the phone",
			Approver: &ladulasv1.ApproverInfo{Name: "iPhone"},
		},
		PromptShown: "Log in as git\n",
	}}
}

func drawScreenshots(t *testing.T, dir string, size fyne.Size) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	r := newRigState(t)
	opts := r.options()
	opts.History = func(int) ([]*ladulasv1.AuditEntry, error) {
		return screenshotHistory(), nil
	}
	opts.Pairing = &fakeInviter{}
	opts.Nearby = &fakeNearby{}

	u, h, onUI := newUI(t, opts)

	onUI(func() {
		kit.SetAppearance(u.App, kit.AppearanceLight, kit.ShadeUnknown)
		u.Window.Resize(size)
		u.Window.Show()
	})

	h.tools = screenshotTools()
	h.rules = screenshotRules()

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

	closeSheet := func() {
		onUI(func() {
			if u.sheet != nil {
				u.sheet.close()
			}
		})
	}

	// at draws a page once it says want.
	at := func(route desktop.Route, want, name string) {
		t.Helper()

		closeSheet()

		onUI(func() {
			u.navigate(route)
		})

		eventually(t, name+" says "+want, func() bool {
			return strings.Contains(read(onUI, func() string { return allTexts(u.page) }), want)
		})

		shot(name)
	}

	// sheetShot opens a sheet over whatever is drawn and draws it.
	sheetShot := func(name string, open func()) {
		t.Helper()

		closeSheet()
		onUI(open)
		shot(name)
	}

	// snap is the reading the window drew from. Read it before onUI: the
	// lock onUI takes is not reentrant.
	snap := func() bridge.InstanceView {
		return read(onUI, func() bridge.InstanceView { return u.in })
	}

	// The sidebar's own pages, and what each opens.
	at(desktop.Route{Name: desktop.RouteHome}, desktop.ExtendButton, "00-home")
	in := snap()
	sheetShot("00a-home-extend-sheet", func() { u.openExtendSheet(in.Grants[0]) })
	sheetShot("00b-home-offer-sheet", func() { u.openOfferSheet(in.Offers[0]) })

	at(desktop.Route{Name: desktop.RouteKeys}, "work", "01-keys")
	sheetShot("01a-keys-new-key-sheet", u.openNewKeySheet)
	sheetShot("01b-keys-key-sheet", func() { u.openKeySheet(in.Keys[0]) })

	at(desktop.Route{Name: desktop.RouteActivity}, "SSH login as git", "02-activity")
	at(desktop.Route{Name: desktop.RouteActivity, ID: "audit-1"}, "Answered at iPhone", "02a-activity-decision")

	at(desktop.Route{Name: desktop.RouteRules}, desktop.RuleProblemsHeading, "03-rules")
	sheetShot("03b-rule-sheet-new", func() { u.openRuleSheet("", nil) })
	sheetShot("03c-rule-sheet-edit", func() {
		rule := screenshotRules().list.Rules[0]
		u.openRuleSheet("", &rule)
	})

	at(desktop.Route{Name: desktop.RouteSync}, "ladulas-sync", "04-sync")

	at(desktop.Route{Name: desktop.RouteSettings}, "The store", "05-settings")

	for i, tab := range []string{desktop.PeerChannelHeading, desktop.ApprovalsHeading, desktop.SettingsSystemTab} {
		onUI(func() {
			u.settingsTab = tab
			u.build()
		})

		shot(fmt.Sprintf("05%c-settings-%s", 'c'+i, strings.ToLower(strings.ReplaceAll(tab, " ", "-"))))
	}

	onUI(func() {
		u.settingsTab = ""
	})
	sheetShot("05a-settings-listen-sheet", func() { u.openListenSheet(*in.Listen) })
	sheetShot("05b-settings-timeout-sheet", func() { u.openSignTimeoutSheet(*in.Settings) })

	at(desktop.Route{Name: desktop.RoutePair}, "Show a PIN", "06-pair")

	at(desktop.Route{Name: desktop.RoutePeer, ID: guppyFP}, "guppy", "07-peer")
	sheetShot("07a-peer-pairing-sheet", func() { u.openPairingSheet(in.Peers[0]) })
	at(desktop.Route{Name: desktop.RoutePeer, ID: phoneFP}, "phone-key", "07b-peer-lent")

	// The Tools pages.
	page := func(route desktop.Route, want, name string) {
		t.Helper()

		closeSheet()
		openTools(t, u, onUI, route, want)
		shot(name)
	}

	page(desktop.Route{Name: desktop.RouteMCP}, "grafana", "10-mcp-list")
	page(desktop.Route{Name: desktop.RouteMCP, ID: "grafana"}, "Environment", "11-mcp-editor-local")
	page(desktop.Route{Name: desktop.RouteMCP, ID: "sentry"}, "Headers", "12-mcp-editor-remote")
	page(desktop.Route{Name: desktop.RouteMCP, ID: desktop.NewEntry}, "New MCP server", "13-mcp-new")
	page(desktop.Route{Name: desktop.RouteCommands}, "kubectl", "14-commands-list")
	page(desktop.Route{Name: desktop.RouteCommands, ID: "kubectl"}, descriptionLabel, "15-command-editor")

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, addProjectLabel) }))
	eventually(t, "the projects are offered", func() bool {
		return read(onUI, func() bool {
			return u.sheet != nil && strings.Contains(allTexts(u.sheet.body), "project:ladulas")
		})
	})
	shot("16-command-project-picker")

	sheetShot("17-secret-picker", func() {
		u.openSecretPicker("grafana", "the MCP server grafana", "GRAFANA_TOKEN", func(string) {})
	})

	page(desktop.Route{Name: desktop.RouteSecrets}, "Reachable", "20-secrets-top")
	// A change to the Vault and api:// settings brings the footer that
	// saves it.
	onUI(func() {
		for _, e := range all[*widget.Entry](u.page) {
			if e.Text == "https://{name}.api.example" {
				e.SetText("https://{name}.api.stage.example")
			}
		}
	})
	shot("20b-secrets-pending")

	page(desktop.Route{Name: desktop.RouteSecrets, ID: "tt/elephant"}, "stage", "21-secrets-folder")
	page(desktop.Route{Name: desktop.RouteSecrets, ID: "grafana"}, "MCP grafana", "22-secrets-used")
	sheetShot("23-new-secret-sheet", func() { u.openSecretSheet(secretSheetFor{name: "grafana/"}) })
	page(desktop.Route{Name: desktop.RouteVault}, "https://vault.example", "24-vault-addresses")
	page(desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID("https://vault.example", "secret/prod")},
		"kafka", "25-vault-folder")
	page(desktop.Route{Name: desktop.RouteProfile, ID: "stage"}, "https://repo.stage.example", "26-profile-editor")
	page(desktop.Route{Name: desktop.RouteProfile, ID: desktop.NewEntry}, "New profile", "27-profile-new")

	// Last, since the question stays over whatever is drawn after it.
	page(desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID("https://vault.example", "secret")},
		"prod", "28-vault-mount")

	// Forget on secret/prod/, which a mark covers, asks first and says
	// the mark stays.
	onUI(func() {
		var forget []*widget.Button

		walk(u.page, func(o fyne.CanvasObject) {
			if b, ok := asButton(o); ok && b.Text == desktop.ForgetLabel {
				forget = append(forget, b)
			}
		})

		if len(forget) == 2 {
			test.Tap(forget[1])
		}
	})
	shot("29-vault-forget-asks")
}
