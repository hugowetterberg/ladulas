package desktopui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// keysPage is what this instance can sign with: the keys handed to it and
// waiting for an answer, what its store holds, what programs have parked in
// the agent, what other holders have promised about these keys, and what
// paired machines lend it (§10, decisions N, S, AG and AU).
//
// The poll repaints it, so it holds no text field (decision AF): making a key
// is behind the + in its title bar, and everything done to one key is behind
// that key's cog. Call it on the UI goroutine.
func (u *UI) keysPage(in bridge.InstanceView) fyne.CanvasObject {
	sections := []fyne.CanvasObject{
		titleBar(desktop.KeysTitle, addButton(desktop.NewKeyAction, u.openNewKeySheet)),
	}

	// A key handed over is the only thing here that is a question rather
	// than a fact, so it is above the answers. Drawn only when there is one.
	if len(in.Offers) > 0 {
		sections = append(sections, u.offersSection(desktop.OffersHeading,
			desktop.OffersNote, in.Offers))
	}

	sections = append(sections, u.storeKeysSection(in.Keys))

	if len(in.LocalKeys) > 0 {
		sections = append(sections, u.parkedSection(in.LocalKeys))
	}

	if len(in.Endorsements) > 0 || len(in.Retractions) > 0 {
		sections = append(sections, u.promisesSection(in.Endorsements, in.Retractions))
	}

	sections = append(sections, borrowedSection(in.Borrowed))

	return page(sections...)
}

// offersSection lists the keys handed to this instance. A row opens the sheet
// that answers it, because comparing the fingerprint is not something a row
// has room for.
func (u *UI) offersSection(title, note string, offers []bridge.KeyOfferView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(offers))

	for _, offer := range offers {
		rows = append(rows, kit.Row([]fyne.CanvasObject{
			kit.NewTapLabel(desktop.OfferTitle(offer), fyne.TextStyle{Bold: true}, func() {
				u.openOfferSheet(offer)
			}),
			kit.Muted(desktop.OfferFrom(offer)),
		}, kit.Muted(offer.Received)))
	}

	return kit.Section(titled(title, len(offers)), note, rows...)
}

// storeKeysSection lists the keys in the store, each with its pills and its
// cog.
func (u *UI) storeKeysSection(keys []bridge.KeyView) fyne.CanvasObject {
	if len(keys) == 0 {
		return kit.Section(desktop.StoreHeading,
			desktop.NoKeysTitle+". "+desktop.NoKeysNote)
	}

	rows := make([]fyne.CanvasObject, 0, len(keys))

	for _, key := range keys {
		rows = append(rows, u.keyRow(key))
	}

	return kit.Section(titled(desktop.StoreHeading, len(keys)), "", rows...)
}

// keyRow is one stored key: its name, its comment, its algorithm and pills,
// its fingerprint, and the cog.
func (u *UI) keyRow(key bridge.KeyView) fyne.CanvasObject {
	return container.New(kit.TightVBox{},
		kit.Row(keyHead(key), u.keyRight(key)...),
		fingerprintLine(key.Fingerprint))
}

func keyHead(key bridge.KeyView) []fyne.CanvasObject {
	left := []fyne.CanvasObject{kit.Bold(key.Label)}

	if key.Comment != "" {
		left = append(left, kit.Muted(key.Comment))
	}

	return left
}

func (u *UI) keyRight(key bridge.KeyView) []fyne.CanvasObject {
	right := keyFacts(key)

	return append(right, iconButton(kit.IconSettings, func() {
		u.openKeySheet(key)
	}))
}

// keyFacts are the algorithm and the pills.
func keyFacts(key bridge.KeyView) []fyne.CanvasObject {
	var right []fyne.CanvasObject

	if key.Algorithm != "" {
		right = append(right, kit.Muted(key.Algorithm))
	}

	right = append(right, cautionPill(key.Caution)...)

	return append(right, pills(desktop.KeyPills(key))...)
}

// cautionPill is the warning a key's algorithm carries
// (keystore.AlgorithmCaution), beside the algorithm it is about; nothing for
// an algorithm with none. The sentence behind it is in the key's sheet.
func cautionPill(caution string) []fyne.CanvasObject {
	if caution == "" {
		return nil
	}

	pill := kit.NewPill(caution)
	pill.SetTone(kit.ToneWarn)

	return []fyne.CanvasObject{pill}
}

// parkedSection lists the keys programs parked in the agent (decision AU),
// each with who parked it, when it goes, the (i) and a one-press Forget.
func (u *UI) parkedSection(keys []bridge.LocalKeyView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(keys))

	for _, key := range keys {
		rows = append(rows, u.parkedRow(key))
	}

	return kit.Section(titled(desktop.ParkedHeading, len(keys)), desktop.ParkedNote, rows...)
}

func (u *UI) parkedRow(key bridge.LocalKeyView) fyne.CanvasObject {
	right := []fyne.CanvasObject{}

	if key.Algorithm != "" {
		right = append(right, kit.Muted(key.Algorithm))
	}

	right = append(right, cautionPill(key.Caution)...)
	right = append(right, pills(desktop.ParkedPills(key))...)
	right = append(right, infoButton(func() {
		u.openParkedSheet(key)
	}))

	var forget *kit.Button

	forget = rowButton(desktop.ParkedForget, kit.ButtonSecondary, func() {
		forget.Disable()

		fingerprint := key.Fingerprint

		u.Go(func() {
			err := u.host.API().ForgetLocalKey(bridge.KeyBody{Key: fingerprint})

			u.do(func() {
				if err != nil {
					forget.Enable()
					forget.SetText(sentence(err.Error()))
				}
			})
		})
	})

	expiry := note("")

	u.ticking(func(now time.Time) {
		setText(expiry, desktop.ParkedExpiry(key, now))
	})

	return container.New(kit.TightVBox{},
		kit.Row([]fyne.CanvasObject{
			kit.Bold(desktop.ParkedTitle(key)),
			kit.Muted(desktop.ParkedBy(key)),
		}, right...),
		expiry,
		buttons(forget))
}

// openParkedSheet is the (i): the fingerprints, the program, the clock and
// the constraints, for whoever wants to check the row against `ssh-add -l`.
func (u *UI) openParkedSheet(key bridge.LocalKeyView) {
	u.openSheet(desktop.ParkedSheetTitle(key), func(*sheet) []fyne.CanvasObject {
		return []fyne.CanvasObject{
			panel(factGrid(desktop.ParkedFacts(key))),
			note(desktop.ParkedSheetNote),
		}
	})
}

// promisesSection is what other holders of a key have promised about a
// machine, and what has been taken back (decision AG). Listed whether or not
// this instance acts on each, since a promise nobody can see is one nobody
// can take back.
func (u *UI) promisesSection(
	endorsements []bridge.EndorsementSummaryView, retractions []bridge.RetractionSummaryView,
) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(endorsements)+len(retractions))

	for _, item := range endorsements {
		rows = append(rows, u.endorsementRow(item))
	}

	for _, item := range retractions {
		rows = append(rows, retractionRow(item))
	}

	empty := ""
	if len(endorsements) == 0 {
		empty = desktop.NothingStanding + ". " + desktop.NothingStandingNote
	}

	return kit.Section(titled(desktop.PromisesHeading, len(endorsements)), empty, rows...)
}

func (u *UI) endorsementRow(item bridge.EndorsementSummaryView) fyne.CanvasObject {
	words := desktop.EndorsementOf(item)

	right := []fyne.CanvasObject{}
	if words.Count != "" {
		right = append(right, kit.NewPill(words.Count))
	}

	right = append(right, kit.NewPill(words.Pill))

	parts := []fyne.CanvasObject{
		kit.Row([]fyne.CanvasObject{kit.Bold(words.Title), kit.Muted(words.Sub)}, right...),
		fingerprintLine(words.Key),
	}

	for _, line := range words.Notes {
		parts = append(parts, note(line))
	}

	var retract *pressButton

	retract = newPressButton(desktop.RetractPress(), func() {
		retract.button.SetText(desktop.RetractBusy)

		u.Go(func() {
			result, err := u.host.API().RetractEndorsement(desktop.RetractBody(item))

			u.do(func() {
				if err != nil {
					retract.fail(err)
					u.toast(sentence(err.Error()))

					return
				}

				u.openRetractedSheet(item, result)
			})
		})
	})

	parts = append(parts, buttons(retract.obj()), retract.said)

	return container.New(kit.TightVBox{}, parts...)
}

// openRetractedSheet says what actually happened, which is not always what
// was asked for: a holder that could not be reached goes on honouring the
// promise, and saying "done" over that would be the one wrong claim
// available here.
func (u *UI) openRetractedSheet(item bridge.EndorsementSummaryView, result bridge.RetractedView) {
	words := desktop.RetractedOf(item, result)

	u.openSheet(words.Title, func(*sheet) []fyne.CanvasObject {
		parts := []fyne.CanvasObject{note(words.Note)}

		if len(words.Told) > 0 {
			parts = append(parts, heading(titled("Told", len(words.Told))), holders(words.Told))
		}

		if len(words.Unreached) > 0 {
			parts = append(parts,
				heading(titled("Could not be reached", len(words.Unreached))),
				holders(words.Unreached),
				warningLabel(words.Warning, true))
		}

		if words.Nobody != "" {
			parts = append(parts, note(words.Nobody))
		}

		return parts
	})
}

func holders(fingerprints []string) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(fingerprints))

	for _, fingerprint := range fingerprints {
		rows = append(rows, fingerprintLine(fingerprint))
	}

	return panel(rows...)
}

func retractionRow(item bridge.RetractionSummaryView) fyne.CanvasObject {
	words := desktop.RetractionOf(item)

	return container.New(kit.TightVBox{},
		kit.Row([]fyne.CanvasObject{kit.Bold(words.Title), kit.Muted(words.Sub)},
			kit.NewPill("retracted")),
		fingerprintLine(words.Key),
		note(words.Note))
}

// borrowedSection lists every key a peer offers whether or not its holder is
// there: a phone is out of reach most of the time by construction, and a list
// of only what could be signed with this second said a phone held nothing.
func borrowedSection(keys []bridge.BorrowedKeyView) fyne.CanvasObject {
	if len(keys) == 0 {
		return kit.Section(desktop.BorrowedHeading,
			desktop.NothingLent+". "+desktop.NothingLentNote)
	}

	rows := make([]fyne.CanvasObject, 0, len(keys))

	for _, key := range keys {
		rows = append(rows, borrowedRow(key, true))
	}

	return kit.Section(titled(desktop.BorrowedHeading, len(keys)), "", rows...)
}

// borrowedRow is one borrowed key. holder says the row names the machine
// that holds it, which the peer page, where every row is that machine's,
// leaves out.
func borrowedRow(key bridge.BorrowedKeyView, holder bool) fyne.CanvasObject {
	left := []fyne.CanvasObject{kit.Bold(key.Label)}
	if holder {
		left = append(left, kit.Muted("Held by "+key.Peer))
	}

	var right []fyne.CanvasObject
	if holder && key.Algorithm != "" {
		right = append(right, kit.Muted(key.Algorithm))
		right = append(right, cautionPill(key.Caution)...)
	}

	right = append(right, kit.NewPill(desktop.BorrowedState(key)))

	parts := []fyne.CanvasObject{kit.Row(left, right...), fingerprintLine(key.Fingerprint)}

	if last := desktop.LastOffered(key); holder && last != "" {
		parts = append(parts, note(last))
	}

	return container.New(kit.TightVBox{}, parts...)
}

// openNewKeySheet makes a key in the daemon's store, behind the + (decision
// AF): a name, the comment that rides along in the public half, and a
// button. Generation only; importing is `ladulas keys import`.
func (u *UI) openNewKeySheet() {
	u.openSheet(desktop.NewKeyTitle, func(s *sheet) []fyne.CanvasObject {
		label, labelField := textField(desktop.NewKeyLabel, desktop.NewKeyLabelPlaceholder, "")
		comment, commentField := textField(desktop.NewKeyComment, desktop.NewKeyCommentPlaceholder, "")
		said := newSaid()

		var generate *kit.Button

		generate = kit.NewButton(desktop.NewKeyButton, kit.ButtonPrimary, func() {
			generate.Disable()
			setSaid(said, "")

			body := bridge.GenerateKeyBody{Label: label.Text, Comment: comment.Text}

			u.Go(func() {
				_, err := u.host.API().GenerateKey(body)

				u.do(func() {
					if err != nil {
						generate.Enable()
						setSaid(said, sentence(err.Error()))

						return
					}

					// The confirmation is the key itself, in the list the
					// sheet was covering.
					s.close()
				})

				if err == nil {
					u.reread()
				}
			})
		})
		s.actions(said, kit.PrimaryAction(generate, ""))

		u.focusLater(label)

		return []fyne.CanvasObject{labelField, commentField, note(desktop.NewKeyNote)}
	})
}

// focusLater puts the cursor in a sheet's first field once the sheet is up.
func (u *UI) focusLater(entry *widget.Entry) {
	u.Go(func() {
		u.do(func() {
			u.focus(entry)
		})
	})
}

// openOfferSheet takes a key into the store, or forgets it (decision S). Both
// answers are final in their own direction and the sheet says so rather than
// asking twice. The name is a field because the store refuses a label it
// already holds, and the sender chose this one on a machine that could not
// know what is here.
func (u *UI) openOfferSheet(offer bridge.KeyOfferView) {
	u.openSheet(desktop.OfferSheetTitle(offer), func(s *sheet) []fyne.CanvasObject {
		name, nameField := textField(desktop.OfferNameLabel, desktop.OfferTitle(offer), offer.Label)
		said := newSaid()

		accept := kit.NewButton(desktop.OfferAccept, kit.ButtonPrimary, nil)
		refuse := kit.NewButton(desktop.OfferRefuse, kit.ButtonDanger, nil)

		answer := func(yes bool) {
			accept.Disable()
			refuse.Disable()
			setSaid(said, "")

			body := desktop.OfferAnswer(yes, name.Text)

			u.Go(func() {
				err := u.host.API().AnswerKeyOffer(offer.ID, body)

				u.do(func() {
					if err != nil {
						accept.Enable()
						refuse.Enable()
						setSaid(said, sentence(err.Error()))

						return
					}

					s.close()
				})

				if err == nil {
					u.reread()
				}
			})
		}

		accept.OnTapped = func() {
			answer(true)
		}
		refuse.OnTapped = func() {
			answer(false)
		}

		head := []fyne.CanvasObject{kit.Bold(desktop.OfferTitle(offer))}
		if offer.Comment != "" {
			head = append(head, kit.Muted(offer.Comment))
		}

		var algorithm []fyne.CanvasObject
		if offer.Algorithm != "" {
			algorithm = append(algorithm, kit.Muted(offer.Algorithm))
			algorithm = append(algorithm, cautionPill(offer.Caution)...)
		}

		u.focusLater(name)

		// Refusing forgets the key, which is the destructive answer;
		// Cancel leaves the offer waiting.
		s.actions(said, kit.DangerAction(refuse), kit.PrimaryAction(accept, ""))

		return []fyne.CanvasObject{
			panel(kit.Row(head, algorithm...), fingerprintLine(offer.Fingerprint)),
			note(desktop.OfferCompareNote),
			factGrid(desktop.OfferFacts(offer)),
			heading(desktop.OfferAccepting),
			nameField,
			note(desktop.OfferAcceptNote(offer)),
		}
	})
}

// openKeySheet is what a key's cog opens (decision AF): the public half to
// copy out, the agent's switch and the on/off one, and the two things that
// cannot be undone — handing the key over and removing it — each behind a
// second press.
func (u *UI) openKeySheet(key bridge.KeyView) {
	peers := u.in.Peers

	u.openSheet(key.Label, func(s *sheet) []fyne.CanvasObject {
		head := []fyne.CanvasObject{
			kit.Row(keyHead(key), keyFacts(key)...),
			fingerprintLine(key.Fingerprint),
		}

		if where := desktop.WhereElse(key); len(where) > 0 {
			head = append(head, factGrid(where))
		}

		if key.CautionDetail != "" {
			head = append(head, note(key.Caution+". "+key.CautionDetail))
		}

		parts := []fyne.CanvasObject{panel(head...)}

		if key.Public != "" {
			parts = append(parts, heading(desktop.PublicKeyHeading),
				panel(u.copyable(key.Public), note(desktop.PublicKeyNote)))
		}

		parts = append(parts,
			heading(desktop.AgentHeading), u.agentUseCard(key).obj,
			heading(desktop.EnabledHeading), u.enabledCard(key).obj,
			heading(desktop.SendHeading))

		if len(peers) > 0 {
			s.send = u.newSendKeyCard(s, key, peers)
			parts = append(parts, s.send.obj)
		} else {
			parts = append(parts, panel(note(desktop.SendNoPeers)))
		}

		remove := u.removeKeyPress(s, key)
		s.actions(remove.said, kit.DangerAction(remove.button))

		return append(parts, heading(desktop.RemoveHeading), panel(note(desktop.RemoveNote)))
	})
}

// agentUseCard is whether the agent offers the key (decision T).
func (u *UI) agentUseCard(key bridge.KeyView) *toggleCard {
	offered := key.AgentUse

	var c *toggleCard

	c = newToggleCard(desktop.AgentUseOf(offered), func() {
		c.busy()

		use := !offered

		u.Go(func() {
			now, err := u.host.API().SetKeyAgentUse(bridge.KeyAgentUseBody{
				Key: key.Fingerprint, AgentUse: &use,
			})

			u.do(func() {
				if err != nil {
					c.fail(err)

					return
				}

				offered = now.AgentUse
				c.set(desktop.AgentUseOf(offered))
			})
		})
	})

	return c
}

// enabledCard turns the key off without removing it, or back on.
func (u *UI) enabledCard(key bridge.KeyView) *toggleCard {
	disabled := key.Disabled

	var c *toggleCard

	c = newToggleCard(desktop.EnabledOf(disabled), func() {
		c.busy()

		enabled := disabled

		u.Go(func() {
			now, err := u.host.API().SetKeyEnabled(bridge.KeyEnabledBody{
				Key: key.Fingerprint, Enabled: &enabled,
			})

			u.do(func() {
				if err != nil {
					c.fail(err)

					return
				}

				disabled = now.Disabled
				c.set(desktop.EnabledOf(disabled))
			})
		})
	})

	return c
}

// sendKeyCard hands a portable key to a paired machine (decision S), asking
// for the store passphrase although the window typed it to unlock: unlocking
// says the store may be used from here, and sending is the one thing done
// from here that cannot be taken back. The daemon checks it, not this. Then
// a second press. Use it on the UI goroutine.
type sendKeyCard struct {
	obj        fyne.CanvasObject
	machine    *widget.Select
	passphrase *widget.Entry
	send       *pressButton

	// sent is the last passphrase handed over, kept only so that a test
	// can see it was wiped.
	sent desktop.Passphrase
}

func (u *UI) newSendKeyCard(s *sheet, key bridge.KeyView, peers []bridge.PeerView) *sendKeyCard {
	c := sendKeyCard{}

	choices := make([]string, 0, len(peers))
	for _, peer := range peers {
		choices = append(choices, desktop.PeerChoice(peer))
	}

	chosen := func() bridge.PeerView {
		i := c.machine.SelectedIndex()
		if i < 0 {
			i = 0
		}

		return peers[i]
	}

	c.passphrase = widget.NewPasswordEntry()

	// The press is built for the first machine; picking another is a new
	// question, which disarms it and names the new machine.
	c.send = newPressButton(desktop.SendKeyPress(key.Label, peers[0].Name), nil)

	c.machine = widget.NewSelect(choices, func(string) {
		c.send.press = desktop.SendKeyPress(key.Label, chosen().Name)
		c.send.disarm()
	})
	c.machine.SetSelectedIndex(0)

	c.send.check = func() string {
		if c.passphrase.Text == "" {
			u.focus(c.passphrase)

			return desktop.SendNeedsPassphrase
		}

		return ""
	}

	c.send.act = func() {
		peer := chosen()

		// The field is emptied now and the bytes wiped once the daemon
		// has answered (desktop.SendKey); a Go string cannot be wiped,
		// which is no worse than the webview's input was.
		passphrase := desktop.PassphraseOf(c.passphrase.Text)
		c.passphrase.SetText("")
		c.sent = passphrase

		u.Go(func() {
			sent, err := desktop.SendKey(u.host.API(), key.Fingerprint, peer.Fingerprint, passphrase)

			u.do(func() {
				if err != nil {
					c.send.fail(err)

					return
				}

				name := sent.Peer
				if name == "" {
					name = peer.Name
				}

				c.send.button.SetText(desktop.Sent(name))
				setSaid(c.send.said, desktop.SentNote)
			})
		})
	}

	s.whenClosed(func() {
		c.passphrase.SetText("")
	})

	c.obj = panel(container.NewVBox(
		note(desktop.SendNote),
		field(desktop.SendMachineLabel, c.machine),
		field(desktop.SendPassphraseLabel, c.passphrase),
		buttons(c.send.obj()),
		c.send.said,
	))

	return &c
}

// removeKeyPress forgets a key, asked twice (§12). It is the key sheet's
// destructive action, in its footer.
func (u *UI) removeKeyPress(s *sheet, key bridge.KeyView) *pressButton {
	var remove *pressButton

	remove = newPressButton(desktop.RemoveKeyPress(key.Label), func() {
		u.Go(func() {
			err := u.host.API().RemoveKey(bridge.KeyBody{Key: key.Fingerprint})

			u.do(func() {
				if err != nil {
					remove.fail(err)

					return
				}

				// The sheet was about a key that no longer exists.
				s.close()
			})
		})
	})

	return remove
}
