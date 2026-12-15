package desktopui

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynedesktop "fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// toolRequest is an MCP session opening for an agent on this machine that
// hands over a strict secret.
func toolRequest(id string) *approval.Request {
	msg := &ladulasv1.ApprovalRequest{
		RequestId: id,
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE,
		Requester: &ladulasv1.RequesterInfo{Name: "guppy", Local: true},
		Operation: &ladulasv1.ApprovalRequest_ToolUse{ToolUse: &ladulasv1.ToolUseRequest{
			Agent:       &ladulasv1.AgentContext{Client: "Claude Code"},
			Server:      "grafana",
			Command:     "mcp-grafana",
			Argv:        []string{"--read-only"},
			SessionOpen: true,
			Secrets: []*ladulasv1.SecretVariable{
				{Name: "GRAFANA_TOKEN", Refs: []string{"local://grafana/token"}},
				{Name: "DB_URL", Refs: []string{"vault://secret/prod/db"}},
			},
			StrictRefs: []string{"vault://secret/prod/db"},
			VaultAddr:  "https://vault.example",
		}},
	}

	return &approval.Request{Msg: msg, Prompt: approval.RenderPrompt(msg)}
}

// answeredWith is the answer a screenshot shows a card as having taken:
// its first reach for an hour on a grant-only request, its approval
// otherwise.
func answeredWith(v *answerView) bridge.AnswerBody {
	if v.model.GrantOnly {
		return bridge.AnswerBody{Decision: "approve", GrantSeconds: 3600, GrantScope: desktop.ScopeSession}
	}

	return desktop.ApproveOnce
}

// TestPopupScreenshots draws the approval popups — an SSH login with a
// warning, an SSH grant, a commit, a pairing and a tool run with a strict
// secret — in the light and the dark appearance, mid-arm and armed, and
// writes each as a PNG:
//
//	LADULAS_SCREENSHOTS=/tmp/shots go test -tags gui -run TestPopupScreenshots ./internal/desktopui/
func TestPopupScreenshots(t *testing.T) {
	dir := os.Getenv(screenshotsEnv)
	if dir == "" {
		t.Skip("set " + screenshotsEnv + " to a directory to draw the popups into")
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// The fixture's login names no destination, which the core warns
	// about.
	warned := sshAuthRequest("ssh", false)

	requests := []struct {
		name string
		req  func(t *testing.T) *approval.Request
	}{
		{"ssh", func(*testing.T) *approval.Request { return warned }},
		{"ssh-grant-only", func(*testing.T) *approval.Request { return sshAuthRequest("ssh-grant", true) }},
		{"git", func(t *testing.T) *approval.Request { return gitRequest(t, "git") }},
		{"pairing", func(*testing.T) *approval.Request { return pairingRequest("pair") }},
		{"tool-strict", func(*testing.T) *approval.Request { return toolRequest("tool") }},
	}

	for _, appearance := range []kit.Appearance{kit.AppearanceLight, kit.AppearanceDark} {
		for i, r := range requests {
			u, h, onUI := newUI(t, bridge.Options{})
			clock := standStill(onUI, u)

			onUI(func() {
				kit.SetAppearance(u.App, appearance, kit.ShadeUnknown)
			})

			req := r.req(t)
			present(t, h, req)
			p := drawn(t, u, onUI, req.Msg.GetRequestId())

			shot := func(when string) {
				t.Helper()

				// What the card reads lands a moment after it is drawn.
				time.Sleep(200 * time.Millisecond)
				u.Wait()

				onUI(func() {
					for _, b := range p.view.armed {
						b.Arm(time.Second)
					}

					name := filepath.Join(dir, "popup-"+string(rune('a'+i))+"-"+r.name+"-"+
						string(appearance)+"-"+when+".png")

					f, err := os.Create(name)
					if err != nil {
						t.Fatal(err)
					}

					defer func() { _ = f.Close() }()

					if err := png.Encode(f, p.win.Canvas().Capture()); err != nil {
						t.Fatal(err)
					}
				})
			}

			clock.advance(p.view.model.Arm / 2)
			shot("1-mid-arm")

			// An early Enter, to show what it says.
			onUI(p.view.early)
			shot("2-early")

			clock.advance(p.view.model.Arm)
			onUI(p.view.armedNow)
			shot("3-armed")

			// What it says once the instance took the answer.
			onUI(func() {
				p.view.showAnswered(answeredWith(p.view))
			})
			shot("4-answered")
		}
	}
}

// TestKitScreenshots draws the touch and feedback kit, at rest and in the
// states a press leaves it in, in both appearances:
//
//	LADULAS_SCREENSHOTS=/tmp/shots go test -tags gui -run TestKitScreenshots ./internal/desktopui/
func TestKitScreenshots(t *testing.T) {
	dir := os.Getenv(screenshotsEnv)
	if dir == "" {
		t.Skip("set " + screenshotsEnv + " to a directory to draw the kit into")
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, appearance := range []kit.Appearance{kit.AppearanceLight, kit.AppearanceDark} {
		a := test.NewTempApp(t)
		kit.SetAppearance(a, appearance, kit.ShadeUnknown)

		pressed := kit.NewButton("Pressed", kit.ButtonSecondary, nil)
		pressed.MouseDown(&fynedesktop.MouseEvent{})

		disabled := kit.NewButton("Pair", kit.ButtonPrimary, nil)
		disabled.Disable()

		arming := kit.NewButton("Approve once", kit.ButtonPrimary, nil)
		arming.Key = "↵"
		arming.SetArm(func() float32 { return 0.4 }, nil)

		deny := kit.NewButton("Deny", kit.ButtonDanger, nil)
		deny.Key = "Esc"

		on := kit.NewCheck("Read-only", nil)
		on.SetChecked(true)

		lifting := kit.NewStrictLock(kit.LockLifting, nil)
		lifting.SetState(kit.LockLifting)

		copied := kit.NewCopyButton("", func() {})
		test.Tap(copied)

		// A stock select with the focus, which Fyne fills with the
		// theme's focus colour: a wash of the accent, never the accent.
		focused := widget.NewSelect([]string{"0 h", "1 h", "2 h"}, nil)
		focused.SetSelected("1 h")

		row := kit.NewNavRow(container.NewHBox(kit.Dot(kit.ColorGood), kit.Bold("grafana"),
			kit.Muted("Running for 2 h")), nil)
		row.MouseIn(&fynedesktop.MouseEvent{})

		content := container.NewVBox(
			container.NewHBox(kit.NewButton("Approve once", kit.ButtonPrimary, nil),
				kit.NewButton("Fetch the whole diff", kit.ButtonSecondary, nil),
				deny, kit.NewButton("Write a rule…", kit.ButtonGhost, nil)),
			container.NewHBox(arming, pressed, disabled),
			container.NewHBox(on, kit.NewCheck("Ask before every run", nil)),
			container.NewHBox(kit.NewToggle([]string{"15 min", "1 hour", "Other…"}, nil)),
			container.NewHBox(kit.NewStrictLock(kit.LockStrict, nil), kit.NewStrictLock(kit.LockOpen, nil), lifting),
			container.NewHBox(kit.NewCopyButton("", func() {}), copied, focused),
			row,
			kit.NewNavRow(container.NewHBox(kit.Dot(kit.ColorIdle), kit.Bold("sentry"),
				kit.Muted("Not running")), nil),
		)

		w := a.NewWindow("kit")
		w.SetContent(kit.Pad(24, 24, 24, 24, content))
		w.Resize(fyne.NewSize(640, 480))
		w.Canvas().Focus(focused)

		f, err := os.Create(filepath.Join(dir, "kit-"+string(appearance)+".png"))
		if err != nil {
			t.Fatal(err)
		}

		if err := png.Encode(f, w.Canvas().Capture()); err != nil {
			t.Fatal(err)
		}

		_ = f.Close()

		w.Close()
	}
}
