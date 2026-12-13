package appui

import (
	"image"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
)

// textsIn collects the text of labels, buttons and checks through
// containers and widgets' renderers.
func textsIn(o fyne.CanvasObject) string {
	var b strings.Builder

	var walk func(o fyne.CanvasObject)

	walk = func(o fyne.CanvasObject) {
		switch w := o.(type) {
		case *widget.Label:
			b.WriteString(w.Text + "\n")
		case *widget.Button:
			b.WriteString("[" + w.Text + "]\n")
		case *widget.Check:
			b.WriteString("[x] " + w.Text + "\n")

			return
		}

		var children []fyne.CanvasObject

		switch c := o.(type) {
		case *fyne.Container:
			children = c.Objects
		case *container.Scroll:
			children = []fyne.CanvasObject{c.Content}
		case fyne.Widget:
			children = test.WidgetRenderer(c).Objects()
		}

		for _, ch := range children {
			walk(ch)
		}
	}

	walk(o)

	return b.String()
}

// capture writes the window to the directory LADULAS_SCREENSHOTS names,
// when it is set, for a person to look at.
func capture(t *testing.T, u *UI, onUI func(func()), name string) {
	t.Helper()

	dir := os.Getenv("LADULAS_SCREENSHOTS")
	if dir == "" {
		return
	}

	must(t, os.MkdirAll(dir, 0o755))

	img := read(onUI, func() image.Image { return u.Window.Canvas().Capture() })

	f, err := os.Create(filepath.Join(dir, name+".png"))
	must(t, err)

	defer func() { _ = f.Close() }()

	must(t, png.Encode(f, img))
}

// TestSharingTab drives a folder's Sharing tab: sharing with an agent
// machine, which joins, and with a trusted machine, which is invited and
// finds the invitation on its Home.
func TestSharingTab(t *testing.T) {
	w, h := desk(t)
	agent := daemontest.Start(t, "agentbox", daemontest.WithLogLevel(slog.LevelWarn))
	daemontest.PairAgent(t, w, agent)

	root := filepath.Join(t.TempDir(), "work")
	must(t, os.MkdirAll(filepath.Join(root, "proj"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "proj", "a.txt"), []byte("a"), 0o644))

	added, err := w.Client.Folders.AddFolder(t.Context(), &localv1.AddFolderRequest{Path: root})
	must(t, err)

	id := added.GetFolder().GetFolderId()

	u, onUI := newUI(t, w.Config.SocketPath)
	onUI(func() { u.Window.Resize(fyne.NewSize(1000, 720)) })

	u.Refresh()
	onUI(func() { u.ShowFolder(id) })
	u.Wait()

	onUI(func() { u.folder.tabs.Select(u.folder.tabs.Items[1]) })
	u.Wait()

	panel := func() string { return read(onUI, func() string { return textsIn(u.folder.sharing.obj) }) }

	eventually(t, "both machines are offered", func() bool {
		u.Refresh()

		p := panel()

		return strings.Contains(p, "agentbox") && strings.Contains(p, "headless") &&
			strings.Contains(p, "No other machine has this folder yet")
	})

	capture(t, u, onUI, "sharing-1-tab")

	share := func(peer, name string) *widget.Button {
		var b *widget.Button

		eventually(t, "the Share button of "+name, func() bool {
			u.Refresh()

			b = read(onUI, func() *widget.Button {
				for _, o := range u.folder.sharing.obj.Objects {
					if strings.Contains(textsIn(o), "Not shared with") && strings.Contains(textsIn(o), name) {
						return findShareButton(o, name)
					}
				}

				return nil
			})

			return b != nil
		})

		return b
	}

	// The sheet for the agent machine: it joins at once, at the path
	// mirrored from this machine's home.
	tap(t, u, onUI, share(agent.ID(), "agentbox"))
	capture(t, u, onUI, "sharing-2-agent-sheet")

	sheet := read(onUI, func() string {
		return textsIn(u.Window.Canvas().Overlays().Top())
	})

	for _, want := range []string{"agentbox is an agent machine", "This copy wins", "[Share]"} {
		if !strings.Contains(sheet, want) {
			t.Errorf("the agent machine's sheet lacks %q:\n%s", want, sheet)
		}
	}

	onUI(func() { u.Window.Canvas().Overlays().Top().Hide() })

	agentRoot := filepath.Join(t.TempDir(), "agent-work")

	onUI(func() { u.folder.sharing.share(id, agent.ID(), "agentbox", agentRoot, true, false) })
	u.Wait()

	eventually(t, "agentbox to have the folder", func() bool {
		_, err := os.Stat(filepath.Join(agentRoot, "proj", "a.txt"))

		return err == nil
	})

	eventually(t, "agentbox is listed as sharing", func() bool {
		u.Refresh()

		p := panel()
		i := strings.Index(p, "Shared with")
		j := strings.Index(p, "Not shared with")

		return i >= 0 && j > i && strings.Contains(p[i:j], "agentbox")
	})

	// The trusted machine is invited.
	onUI(func() { u.folder.sharing.share(id, h.ID(), "headless", "", true, true) })
	u.Wait()

	eventually(t, "headless is listed as invited", func() bool {
		u.Refresh()

		return strings.Contains(panel(), "invited, waiting for an answer")
	})

	capture(t, u, onUI, "sharing-3-shared")

	// On the headless machine's Home, the invitation waits.
	manage(t, u, onUI, h.ID())
	show(u, onUI, PageHome)

	home := read(onUI, func() string { return textsIn(u.home.obj) })
	if !strings.Contains(home, "workstation invites this machine to share it") {
		t.Errorf("headless's Home does not show the invitation:\n%s", home)
	}

	invites := read(onUI, func() []*localv1.Invite { return u.snap.invites })
	if len(invites) != 1 || !invites[0].GetSeed() || !invites[0].GetMirror() {
		t.Fatalf("headless's invitations: %v", invites)
	}

	onUI(func() { u.inviteSheet(invites[0]) })
	capture(t, u, onUI, "sharing-4-invite-sheet")

	sheet = read(onUI, func() string { return textsIn(u.Window.Canvas().Overlays().Top()) })
	for _, want := range []string{"workstation invites this machine", "[Accept]", "[Decline]", "copy wins"} {
		if !strings.Contains(sheet, want) {
			t.Errorf("the invitation sheet lacks %q:\n%s", want, sheet)
		}
	}
}

// findShareButton finds the Share… button on the row that names a machine.
func findShareButton(o fyne.CanvasObject, name string) *widget.Button {
	var found *widget.Button

	var walk func(o fyne.CanvasObject) bool

	walk = func(o fyne.CanvasObject) bool {
		if c, ok := o.(*fyne.Container); ok {
			txt := textsIn(c)
			if strings.Count(txt, "[Share…]") == 1 && strings.Contains(txt, name+"\n") {
				found = findButtonIn(c, "Share…")

				return true
			}

			for _, ch := range c.Objects {
				if walk(ch) {
					return true
				}
			}

			return false
		}

		if wd, ok := o.(fyne.Widget); ok {
			for _, ch := range test.WidgetRenderer(wd).Objects() {
				if walk(ch) {
					return true
				}
			}
		}

		return false
	}

	walk(o)

	return found
}
