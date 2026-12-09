// Package tui is a second shell for the front end: the same approver the
// desktop window is, drawn in a terminal (decision AK, §12, §14).
//
// internal/frontend has said since decision Z that its host "supplies a
// bridge.Presenter and nothing else", and that a different toolkit or a
// terminal could be written against the same seam. This is that: the watching,
// the answering and the audit entry are the front end's, the card is the same
// RequestView the window draws from, and what is here is the drawing and the
// keys.
//
// It is not the console approver in pkg/approval. That one lives inside the
// daemon, prompts on the daemon's own stdin, and is what `ladulasd run` gives a
// box that was started interactively; it offers a yes, a no and the four fixed
// lengths, because a line-oriented prompt asked to express a reach and a clock
// would be asking somebody to spell out in the dark the thing the wording is
// there to make plain. This is a screen with a picker on it, so it offers what
// the window offers: the whole of decision V, and the diff.
package tui

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// ID names this approver in the audit log, so that a decision reads "approved
// at the terminal" and a person reading the log later can tell which of the
// surfaces in front of them it came from.
const ID = "terminal"

// Run attaches to the daemon and answers on this terminal until the context is
// done or somebody quits.
func Run(ctx context.Context, client *localapi.Client, logger *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var program *tea.Program

	front, err := frontend.New(frontend.Options{
		Client: client,
		ID:     ID,
		Logger: logger,
		Attached: func(attached bool) {
			// Assigned before the stream that calls this is started, so there
			// is nothing to race with; the nil check is for a callback that
			// somehow arrives before Run has got that far.
			if program != nil {
				program.Send(attachedMsg(attached))
			}
		},
	})
	if err != nil {
		return fmt.Errorf("build the front end: %w", err)
	}

	session := front.Session()
	// The terminal goes through the same handler the webview does rather than
	// reaching into the session (frontend.API), so that both surfaces answer
	// through one code path.
	api := frontend.NewAPI(session.Handler())

	m := newModel(api, client.SocketPath())
	m.rules = front

	program = tea.NewProgram(
		m,
		tea.WithContext(ctx),
		// The alternate screen, because this is a program somebody leaves
		// running in a window: it should give the scrollback back untouched
		// when it exits, rather than leaving a page of somebody's commit
		// message in the terminal's history.
		tea.WithAltScreen())

	// No mouse reporting, deliberately. Turning it on would buy a scroll wheel
	// and cost the terminal's own selection, and this is a screen somebody
	// copies a fingerprint or a path off. Most terminals send arrow keys for
	// the wheel in the alternate screen anyway, which is what the scroll keys
	// already are.

	front.SetPresenter(&presenter{program: program, api: api, log: logger})

	// The front end keeps trying for as long as it is running, so a daemon that
	// is restarted underneath this does not end it. Its error is only ever the
	// context finishing.
	go func() {
		if err := front.Run(ctx); err != nil {
			logger.Debug("the front end stopped", "error", err.Error())
		}
	}()

	if _, err := program.Run(); err != nil {
		return fmt.Errorf("run the terminal approver: %w", err)
	}

	return nil
}

// presenter is the host's half of the bridge contract: it puts a request in
// front of somebody and takes it away again.
//
// Present must not block — the goroutine calling it is the one deciding the
// request — so the fetch of the card and the delivery of it both happen
// somewhere else.
type presenter struct {
	program *tea.Program
	api     *frontend.API
	log     *slog.Logger
}

var (
	_ bridge.Presenter = (*presenter)(nil)
	_ bridge.Announcer = (*presenter)(nil)
)

func (p *presenter) Present(req *bridge.PendingRequest) {
	id := req.ID
	since := req.Since

	go func() {
		view, err := p.api.Request(id)
		if err != nil {
			// The request is still waiting and this terminal simply cannot
			// draw it, so it is reported rather than swallowed: a card that
			// silently never appears is indistinguishable from a daemon that
			// never asked.
			p.log.Error("a waiting request could not be drawn",
				"request_id", id, "error", err.Error())
			p.program.Send(troubleMsg{
				text: "a request arrived that could not be drawn: " + err.Error(),
			})

			return
		}

		p.program.Send(presentMsg{id: id, since: since, view: view})
	}()
}

func (p *presenter) Dismiss(id string) {
	p.program.Send(dismissMsg{id: id})
}

// Announce is the passive notification an auto-approved request still gets
// (§9). It never asked anybody anything, so it is a line at the bottom rather
// than a card.
func (p *presenter) Announce(activity bridge.ActivityView) {
	p.program.Send(announceMsg{activity: activity})
}

// wipe clears a buffer that held key material. It is not a guarantee — Go moves
// memory and the daemon has its own copy — but it takes the obvious copy out of
// this process's heap, which is the same thing keystore.Wipe does on the other
// side of the socket.
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// IsTerminal says whether there is a terminal to draw on, so the command can
// refuse with a sentence rather than painting escape codes into a pipe.
func IsTerminal() bool {
	return isTerminal(os.Stdout)
}

// IsTerminalErr says whether the log would land on the screen, which decides
// whether there is anywhere to write one.
func IsTerminalErr() bool {
	return isTerminal(os.Stderr)
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	if err != nil {
		return false
	}

	return info.Mode()&os.ModeCharDevice != 0
}

// tick is the clock the header runs on. A second is as fine as "waiting 3m12s"
// needs, and coarse enough that a terminal left open all day is not repainting
// for nothing.
const tick = time.Second
