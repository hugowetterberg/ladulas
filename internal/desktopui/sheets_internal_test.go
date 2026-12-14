package desktopui

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The sheets and the pages behind them (phases 7 and 8): each sheet's round
// trip against a stub session, the press-twice buttons, the passphrase wipe,
// and the rule that a poll never reaches a field in a sheet (decision AF).

// rig is a stub instance with every key, peer, grant and setting a sheet can
// change, recording what each call was asked.
type rig struct {
	mu    sync.Mutex
	calls []string

	parked    []*ladulasv1.LocalKeyInfo
	agentUse  bool
	disabled  bool
	enrolled  bool
	tunnel    bool
	timeout   time.Duration
	listen    *ladulasv1.PeerListenState
	peerName  string
	peerKeys  []string
	unreached []string
	// public is the work key's public half, as the store hands it over.
	public []byte
}

func (r *rig) record(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls = append(r.calls, fmt.Sprintf(format, args...))
}

// called is what has been called so far.
func (r *rig) called() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.calls)
}

func (r *rig) wasCalled(t *testing.T, want ...string) {
	t.Helper()

	if got := r.called(); !slices.Equal(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
}

func (r *rig) addParked(fingerprint string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.parked = append(r.parked, &ladulasv1.LocalKeyInfo{Label: "parked", Fingerprint: fingerprint})
}

const (
	workKey  = "SHA256:work"
	playKey  = "SHA256:play"
	guppyFP  = "SHA256:guppy"
	phoneFP  = "SHA256:phone"
	grantID  = "grant-1"
	offerID  = "offer-1"
	pairSess = "session-1"
)

func (r *rig) options() bridge.Options {
	expires := timestamppb.New(time.Now().Add(time.Hour))

	return bridge.Options{
		Lock: &fakeLock{state: bridge.StateUnlocked},
		Keys: func() []*ladulasv1.KeyInfo {
			r.mu.Lock()
			defer r.mu.Unlock()

			use := r.agentUse

			return []*ladulasv1.KeyInfo{
				{Fingerprint: workKey, Label: "work", Comment: "hugo@guppy", Algorithm: "ssh-ed25519",
					AgentUse: &use, Disabled: r.disabled, PublicKey: r.public},
				{Fingerprint: playKey, Label: "play", Algorithm: "ssh-ed25519", Hardware: true},
			}
		},
		SetKeyAgentUse: func(_ context.Context, key string, use bool) (*ladulasv1.KeyInfo, error) {
			r.record("agent %s %t", key, use)

			r.mu.Lock()
			r.agentUse = use
			r.mu.Unlock()

			return &ladulasv1.KeyInfo{Fingerprint: key, Label: "work", AgentUse: &use}, nil
		},
		SetKeyEnabled: func(_ context.Context, key string, enabled bool) (*ladulasv1.KeyInfo, error) {
			r.record("enabled %s %t", key, enabled)

			r.mu.Lock()
			r.disabled = !enabled
			r.mu.Unlock()

			return &ladulasv1.KeyInfo{Fingerprint: key, Label: "work", Disabled: !enabled}, nil
		},
		GenerateKey: func(_ context.Context, label, comment string) (*ladulasv1.KeyInfo, error) {
			r.record("generate %s %s", label, comment)

			return &ladulasv1.KeyInfo{Label: label}, nil
		},
		RemoveKey: func(_ context.Context, key string) error {
			r.record("remove %s", key)

			return nil
		},
		SendKey: func(_ context.Context, key, peer string, passphrase []byte) (string, error) {
			r.record("send %s %s %s", key, peer, passphrase)

			if string(passphrase) != "correct horse" {
				return "", errors.New("that is not the passphrase")
			}

			return "phone", nil
		},
		LocalKeys: func() []*ladulasv1.LocalKeyInfo {
			r.mu.Lock()
			defer r.mu.Unlock()

			return slices.Clone(r.parked)
		},
		ForgetLocalKey: func(_ context.Context, key string) error {
			r.record("forget %s", key)

			return nil
		},
		KeyOffers: func() []*ladulasv1.KeyOfferInfo {
			return []*ladulasv1.KeyOfferInfo{{
				Id: offerID, PeerName: "phone", PeerFingerprint: phoneFP, Label: "github",
				Fingerprint: "SHA256:portable", ReceivedAt: timestamppb.Now(),
			}}
		},
		AnswerKeyOffer: func(_ context.Context, id string, accept bool, label string) error {
			r.record("offer %s %t %s", id, accept, label)

			return nil
		},
		Borrowed: func() []*ladulasv1.BorrowedKeyStatus {
			return []*ladulasv1.BorrowedKeyStatus{{
				Key:  &ladulasv1.KeyRef{Fingerprint: "SHA256:lent", Label: "phone-key", Algorithm: "ecdsa"},
				Peer: "phone", PeerFingerprint: phoneFP,
			}}
		},
		Endorsements: func() ([]bridge.Endorsement, []bridge.Retraction, error) {
			return []bridge.Endorsement{{
				Endorsement: &ladulasv1.Endorsement{
					EndorsementId: "end-1", Description: "git push to origin",
					ExpiresAt: expires, IssuerName: "phone", RequesterName: "buildbox",
					KeyFingerprint: workKey,
				},
				Published: true,
			}}, []bridge.Retraction{{
				Retraction: &ladulasv1.Retraction{
					RetractionId: "ret-1", KeyFingerprint: workKey, IssuerName: "phone",
					EndorsementId: "end-0", Reason: "lost",
				},
			}}, nil
		},
		RetractEndorsement: func(_ context.Context, id, key, reason string) ([]string, []string, error) {
			r.record("retract %s %s %s", id, key, reason)

			return []string{"SHA256:told"}, r.unreached, nil
		},
		Peers: func() []bridge.PeerView {
			r.mu.Lock()
			defer r.mu.Unlock()

			return []bridge.PeerView{
				{
					Name: r.peerName, Fingerprint: guppyFP, Direction: "it approves for this machine",
					State: "connected", Dialable: true, Addresses: []string{"100.64.0.2:7373"},
					AllowedKeys: slices.Clone(r.peerKeys), Path: "direct",
				},
				{
					Name: "phone", Fingerprint: phoneFP, Direction: "this machine approves for it",
					State: "not connected", LastSeen: "Tue 10:00",
				},
			}
		},
		RenamePeer: func(_ context.Context, peer, name string) (bridge.PeerView, error) {
			r.record("rename %s %s", peer, name)

			r.mu.Lock()
			r.peerName = name
			r.mu.Unlock()

			return bridge.PeerView{Name: name, Fingerprint: peer}, nil
		},
		SetPeerKeys: func(_ context.Context, peer string, all bool, keys []string) (bridge.PeerView, error) {
			r.record("peer keys %s %t %v", peer, all, keys)

			r.mu.Lock()
			r.peerKeys = keys
			name := r.peerName
			r.mu.Unlock()

			return bridge.PeerView{Name: name, Fingerprint: peer, AllowedKeys: keys, KeyAccess: "1"}, nil
		},
		RevokePeer: func(_ context.Context, peer string, cascade bool) error {
			r.record("revoke peer %s cascade %v", peer, cascade)

			return nil
		},
		Grants: func() ([]*ladulasv1.Grant, error) {
			return []*ladulasv1.Grant{{GrantId: grantID, Description: "git push", ExpiresAt: expires}}, nil
		},
		EndedGrants: func() ([]*ladulasv1.EndedGrant, error) {
			now := time.Now()

			return []*ladulasv1.EndedGrant{
				{
					Grant: &ladulasv1.Grant{
						GrantId: "g-ran-out", Description: "ssh to github.com",
						CreatedAt: timestamppb.New(now.Add(-80 * time.Minute)),
						ExpiresAt: timestamppb.New(now.Add(-20 * time.Minute)),
						UseCount:  12,
					},
					EndedAt: timestamppb.New(now.Add(-20 * time.Minute)),
				},
				{
					Grant: &ladulasv1.Grant{
						GrantId: "g-taken-back", Description: "git commit -S",
						ExpiresAt: timestamppb.New(now.Add(time.Hour)),
						UseCount:  3,
					},
					EndedAt: timestamppb.New(now.Add(-3 * time.Hour)),
					Revoked: true,
				},
			}, nil
		},
		RevokeGrant: func(context.Context, string) error {
			return nil
		},
		ExtendGrant: func(_ context.Context, id string, extra time.Duration) error {
			r.record("extend %s %s", id, extra)

			return nil
		},
		Pairings: func() []bridge.PairingSummaryView {
			return []bridge.PairingSummaryView{{
				Session: pairSess, Name: "tablet", Fingerprint: "SHA256:tablet", State: "waiting",
			}}
		},
		Withdraw: func(session string) error {
			r.record("withdraw %s", session)

			return nil
		},
		Settings: func() (bridge.SettingsView, error) {
			r.mu.Lock()
			defer r.mu.Unlock()

			return bridge.SettingsView{
				SignTimeoutSeconds:        int64(r.timeout / time.Second),
				DefaultSignTimeoutSeconds: 3600,
				MinSignTimeoutSeconds:     30,
				MaxSignTimeoutSeconds:     24 * 3600,
				MaxGrantSeconds:           8 * 3600,
			}, nil
		},
		SetSignTimeout: func(d time.Duration) error {
			r.record("timeout %s", d)

			r.mu.Lock()
			r.timeout = d
			r.mu.Unlock()

			return nil
		},
		UnlockAtLogin: func() (bridge.UnlockAtLoginView, error) {
			r.mu.Lock()
			defer r.mu.Unlock()

			return bridge.UnlockAtLoginView{Enrolled: r.enrolled, PassphraseWrapping: true}, nil
		},
		SetUnlockAtLogin: func(_ context.Context, enrol bool) error {
			r.record("unlock at login %t", enrol)

			r.mu.Lock()
			r.enrolled = enrol
			r.mu.Unlock()

			return nil
		},
		Tunnel: func() (*ladulasv1.TunnelState, error) {
			r.mu.Lock()
			defer r.mu.Unlock()

			return &ladulasv1.TunnelState{
				Available: true, Enabled: r.tunnel, Running: r.tunnel, Region: "fra",
				Exposure: "Turning this on is a public exposure.",
				Metadata: "The DERP operator learns who pairs with whom.",
			}, nil
		},
		SetTunnel: func(_ context.Context, enabled bool) (*ladulasv1.TunnelState, error) {
			r.record("tunnel %t", enabled)

			r.mu.Lock()
			r.tunnel = enabled
			r.mu.Unlock()

			return &ladulasv1.TunnelState{Available: true, Enabled: enabled}, nil
		},
		Listen: func() (*ladulasv1.PeerListenState, error) {
			r.mu.Lock()
			defer r.mu.Unlock()

			return r.listen, nil
		},
		SetListen: func(
			_ context.Context, spec string, allowPublic, clear bool,
		) (*ladulasv1.SetPeerListenResponse, error) {
			r.record("listen %q %t %t", spec, allowPublic, clear)

			r.mu.Lock()
			defer r.mu.Unlock()

			return &ladulasv1.SetPeerListenResponse{
				State: r.listen, Detail: "the previous addresses are back",
			}, nil
		},
	}
}

func newRig(t *testing.T) (*UI, *rig, func(func())) {
	t.Helper()

	r := newRigState(t)

	u, _, onUI := newUI(t, r.options())

	poll(u)

	return u, r, onUI
}

// newRigState is the rig's starting state, without a window.
func newRigState(t *testing.T) *rig {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}

	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("wrap the key: %v", err)
	}

	r := &rig{
		public:   sshPub.Marshal(),
		agentUse: true,
		timeout:  time.Hour,
		peerName: "guppy",
		listen: &ladulasv1.PeerListenState{
			Spec:       "auto",
			Source:     ladulasv1.ListenSource_LISTEN_SOURCE_AUTOMATIC,
			Bound:      []string{"100.64.0.7:7373", "192.168.1.20:7373"},
			Advertised: []string{"100.64.0.7:7373"},
			Tier:       "local",
			Skipped: []*ladulasv1.SkippedListenAddress{{
				Address: "172.17.0.1", Interface: "docker0", Reason: "a container bridge",
			}},
		},
	}

	return r
}

// go navigates on the UI goroutine.
func goTo(u *UI, onUI func(func()), route desktop.Route) {
	onUI(func() {
		u.navigate(route)
	})
}

// openSheetBody is the sheet up now, read on the UI goroutine.
func currentSheet(onUI func(func())) func(u *UI) *sheet {
	return func(u *UI) *sheet {
		return read(onUI, func() *sheet { return u.sheet })
	}
}

// all collects every object of one type under o.
func all[T fyne.CanvasObject](o fyne.CanvasObject) []T {
	var found []T

	walk(o, func(o fyne.CanvasObject) {
		if t, ok := o.(T); ok {
			found = append(found, t)
		}
	})

	return found
}

// words is every label's, pill's and button's text under o.
func words(o fyne.CanvasObject) string {
	out := []string{texts(o)}

	walk(o, func(o fyne.CanvasObject) {
		switch w := o.(type) {
		case *kit.Pill:
			out = append(out, w.Text())
		case *widget.Button:
			out = append(out, w.Text)
		case interface{ Base() *widget.Button }:
			out = append(out, w.Base().Text)
		case *widget.Check:
			out = append(out, w.Text)
		case *kit.Check:
			out = append(out, w.Text)
		}
	})

	return strings.Join(out, "\n")
}

func mustSay(t *testing.T, what, got string, want ...string) {
	t.Helper()

	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s does not say %q:\n%s", what, w, got)
		}
	}
}

// TestKeysPageRendersFromFixtures: every section of the Keys screen, with
// the pills and the words desktop chose.
func TestKeysPageRendersFromFixtures(t *testing.T) {
	u, r, onUI := newRig(t)
	r.addParked("SHA256:parked")

	goTo(u, onUI, desktop.Route{Name: desktop.RouteKeys})
	poll(u)

	got := read(onUI, func() string { return words(u.page) })

	mustSay(t, "the Keys page", got,
		desktop.OffersHeading+" · 1", "github", "From phone",
		desktop.StoreHeading+" · 2", "work", "hugo@guppy", "secure element",
		desktop.ParkedHeading+" · 1", "Added by a program", desktop.ParkedForget,
		desktop.PromisesHeading+" · 1", "git push to origin", "signing", "Take it back",
		"Taken back: end-0", "retracted",
		desktop.BorrowedHeading+" · 1", "phone-key", "Held by phone", "unreachable")

	// A key the agent offers and that is on has no pill saying otherwise.
	if strings.Contains(got, "not offered") {
		t.Error("an offered key is said not to be")
	}
}

// TestNewKeySheetSurvivesThePoll: a name half-typed into the sheet is still
// there after a reading repaints the Keys page under it (decision AF), and
// Generate sends what was typed and closes the sheet.
func TestNewKeySheetSurvivesThePoll(t *testing.T) {
	u, r, onUI := newRig(t)
	sheetOf := currentSheet(onUI)

	goTo(u, onUI, desktop.Route{Name: desktop.RouteKeys})
	onUI(u.openNewKeySheet)
	u.Wait()

	s := sheetOf(u)
	if s == nil || s.title != desktop.NewKeyTitle {
		t.Fatal("the + did not open the sheet")
	}

	entries := all[*widget.Entry](s.body)
	if len(entries) != 2 {
		t.Fatalf("the sheet has %d fields", len(entries))
	}

	onUI(func() {
		test.Type(entries[0], "lapt")
		test.Type(entries[1], "hugo@lap")
	})

	before := read(onUI, func() fyne.CanvasObject { return u.page })

	r.addParked("SHA256:new")
	poll(u)

	if read(onUI, func() fyne.CanvasObject { return u.page }) == before {
		t.Fatal("the reading did not repaint the Keys page, so this proves nothing")
	}

	if sheetOf(u) != s {
		t.Fatal("the poll took the sheet down")
	}

	if got := read(onUI, func() string { return entries[0].Text + "|" + entries[1].Text }); got != "lapt|hugo@lap" {
		t.Fatalf("the fields hold %q after the poll", got)
	}

	tap(t, u, onUI, button(s.all(), desktop.NewKeyButton))

	r.wasCalled(t, "generate lapt hugo@lap")

	if sheetOf(u) != nil {
		t.Error("the sheet stayed up after the key was made")
	}
}

// TestKeySheetSwitches: the agent switch and the on/off switch each send
// the opposite of what is, and redraw from the daemon's answer.
func TestKeySheetSwitches(t *testing.T) {
	u, r, onUI := newRig(t)
	key := read(onUI, func() bridge.KeyView { return u.snap.Instance.Keys[0] })

	onUI(func() {
		u.openKeySheet(key)
	})

	s := currentSheet(onUI)(u)

	mustSay(t, "the key sheet", read(onUI, func() string { return words(s.all()) }),
		desktop.PublicKeyHeading, "ssh-ed25519 ", "hugo@guppy", "Offered to the agent", "On")

	tap(t, u, onUI, button(s.all(), "Copy"))

	if got := u.App.Clipboard().Content(); !strings.HasPrefix(got, "ssh-ed25519 ") {
		t.Errorf("Copy put %q on the clipboard", got)
	}

	tap(t, u, onUI, button(s.all(), "Stop offering it"))

	if button(s.all(), "Offer it to the agent") == nil {
		t.Error("the agent switch did not redraw from the answer")
	}

	tap(t, u, onUI, button(s.all(), "Turn it off"))

	if button(s.all(), "Turn it back on") == nil {
		t.Error("the on/off switch did not redraw from the answer")
	}

	r.wasCalled(t, "agent "+workKey+" false", "enabled "+workKey+" false")
}

// TestRemoveKeyAsksTwice: one press does nothing but say what the next
// would do, the second removes, and leaving in between disarms.
func TestRemoveKeyAsksTwice(t *testing.T) {
	u, r, onUI := newRig(t)
	sheetOf := currentSheet(onUI)
	key := read(onUI, func() bridge.KeyView { return u.snap.Instance.Keys[0] })

	open := func() *sheet {
		onUI(func() {
			u.openKeySheet(key)
		})

		return sheetOf(u)
	}

	s := open()
	remove := button(s.all(), "Remove this key")

	tap(t, u, onUI, remove)

	r.wasCalled(t)

	if got := read(onUI, func() string { return remove.Text }); got != "Forget work — this cannot be undone" {
		t.Fatalf("the armed button says %q", got)
	}

	// Leaving: the sheet closed and opened again starts idle, and one
	// press there is a first press.
	onUI(s.close)

	s = open()
	remove = button(s.all(), "Remove this key")

	if remove == nil {
		t.Fatal("the sheet opened again armed")
	}

	tap(t, u, onUI, remove)
	r.wasCalled(t)

	tap(t, u, onUI, remove)
	r.wasCalled(t, "remove "+workKey)

	if sheetOf(u) != nil {
		t.Error("the sheet about a removed key stayed up")
	}
}

// TestSendKeyAsksForThePassphraseAndWipesIt: no passphrase is no press;
// picking another machine disarms; the second press sends the passphrase to
// the daemon, empties the field and wipes the bytes.
func TestSendKeyAsksForThePassphraseAndWipesIt(t *testing.T) {
	u, r, onUI := newRig(t)
	key := read(onUI, func() bridge.KeyView { return u.snap.Instance.Keys[0] })

	var card *sendKeyCard

	onUI(func() {
		u.openKeySheet(key)
	})

	s := currentSheet(onUI)(u)
	card = read(onUI, func() *sendKeyCard { return s.send })

	if card == nil {
		t.Fatal("the key sheet has no send card")
	}

	if got := read(onUI, func() []string { return card.machine.Options }); !slices.Equal(got,
		[]string{"guppy", "phone — not reachable now"}) {
		t.Errorf("the machines are %q", got)
	}

	send := card.send.button

	tap(t, u, onUI, send)

	if got := read(onUI, func() string { return card.send.said.Text }); got != desktop.SendNeedsPassphrase {
		t.Errorf("a press with no passphrase says %q", got)
	}

	if card.send.press.IsArmed() {
		t.Error("a press with no passphrase armed the button")
	}

	onUI(func() {
		test.Type(card.passphrase, "correct horse")
	})

	tap(t, u, onUI, send)

	if got := read(onUI, func() string { return send.Text }); got != "Send work to guppy — this cannot be undone" {
		t.Errorf("armed: %q", got)
	}

	onUI(func() {
		card.machine.SetSelectedIndex(1)
	})

	if got := read(onUI, func() string { return send.Text }); got != desktop.SendIdle {
		t.Errorf("picking another machine left the button saying %q", got)
	}

	tap(t, u, onUI, send)
	r.wasCalled(t)

	tap(t, u, onUI, send)
	r.wasCalled(t, "send "+workKey+" "+phoneFP+" correct horse")

	if got := read(onUI, func() string { return card.passphrase.Text }); got != "" {
		t.Errorf("the field still holds %q", got)
	}

	sent := read(onUI, func() desktop.Passphrase { return card.sent })
	if len(sent) == 0 {
		t.Fatal("no passphrase was handed over")
	}

	for _, b := range sent {
		if b != 0 {
			t.Fatalf("the passphrase survived: %q", sent)
		}
	}

	if got := read(onUI, func() string { return send.Text }); got != "Sent to phone" {
		t.Errorf("after sending the button says %q", got)
	}
}

// TestOfferSheetRoundTrip: a key handed over is answered from Home, with the
// name typed in the sheet.
func TestOfferSheetRoundTrip(t *testing.T) {
	u, r, onUI := newRig(t)

	home := read(onUI, func() fyne.CanvasObject { return u.page })

	mustSay(t, "Home", read(onUI, func() string { return words(home) }),
		desktop.HomeOffersHeading+" · 1")

	var row *kit.TapLabel

	for _, l := range all[*kit.TapLabel](home) {
		if l.Text == "github" {
			row = l
		}
	}

	if row == nil {
		t.Fatal("Home lists no offer")
	}

	onUI(func() {
		test.Tap(row)
	})

	s := currentSheet(onUI)(u)
	if s == nil || s.title != "A key from phone" {
		t.Fatal("the offer did not open its sheet")
	}

	name := all[*widget.Entry](s.body)[0]

	onUI(func() {
		name.SetText("github-phone")
	})

	tap(t, u, onUI, button(s.all(), desktop.OfferAccept))
	r.wasCalled(t, "offer "+offerID+" true github-phone")
}

// TestParkedKeyForgetAndInfo: Forget is one press, and the (i) has the
// facts.
func TestParkedKeyForgetAndInfo(t *testing.T) {
	u, r, onUI := newRig(t)
	r.addParked("SHA256:parked")

	goTo(u, onUI, desktop.Route{Name: desktop.RouteKeys})
	poll(u)

	tap(t, u, onUI, button(read(onUI, func() fyne.CanvasObject { return u.page }), desktop.ParkedForget))
	r.wasCalled(t, "forget SHA256:parked")

	key := read(onUI, func() bridge.LocalKeyView { return u.snap.Instance.LocalKeys[0] })

	onUI(func() {
		u.openParkedSheet(key)
	})

	info := currentSheet(onUI)(u)

	mustSay(t, "the (i)", read(onUI, func() string { return words(info.body) }),
		"Fingerprint", "SHA256:parked", "Each use", desktop.ParkedSheetNote)
}

// TestRetractAsksTwiceAndSaysWhoWasNotTold: taking a promise back asks
// twice, and the result sheet names the holders that were not reached.
func TestRetractAsksTwiceAndSaysWhoWasNotTold(t *testing.T) {
	u, r, onUI := newRig(t)
	r.unreached = []string{"SHA256:away"}

	goTo(u, onUI, desktop.Route{Name: desktop.RouteKeys})

	retract := button(read(onUI, func() fyne.CanvasObject { return u.page }), "Take it back")

	tap(t, u, onUI, retract)
	r.wasCalled(t)

	if got := read(onUI, func() string { return retract.Text }); got != "Take it back from every holder that answers" {
		t.Errorf("armed: %q", got)
	}

	tap(t, u, onUI, retract)
	r.wasCalled(t, "retract end-1 "+workKey+" "+desktop.RetractReason)

	s := currentSheet(onUI)(u)
	if s == nil || s.title != "Taken back" {
		t.Fatal("no result sheet")
	}

	mustSay(t, "the result", read(onUI, func() string { return words(s.all()) }),
		"Told · 1", "SHA256:told", "Could not be reached · 1", "SHA256:away", "still honouring it")
}

// TestPeerPageAndItsSheet: the page draws the card, the reach card for a
// machine that dials in and the keys it lends; the cog renames, sets the
// key access, and ends the pairing on the second press.
func TestPeerPageAndItsSheet(t *testing.T) {
	u, r, onUI := newRig(t)
	sheetOf := currentSheet(onUI)

	goTo(u, onUI, desktop.Route{Name: desktop.RoutePeer, ID: phoneFP})

	mustSay(t, "the phone's page", read(onUI, func() string { return words(u.page) }),
		"phone", "this machine approves for it", "not connected", "Last connected Tue 10:00",
		desktop.LentHeading+" · 1", "phone-key")

	goTo(u, onUI, desktop.Route{Name: desktop.RoutePeer, ID: guppyFP})

	if strings.Contains(read(onUI, func() string { return words(u.page) }), "has no address to dial") {
		t.Error("a machine this one dials has a reach card")
	}

	peer := read(onUI, func() bridge.PeerView { return u.snap.Instance.Peers[0] })

	onUI(func() {
		u.openPairingSheet(peer)
	})

	s := sheetOf(u)

	mustSay(t, "the pairing sheet", read(onUI, func() string { return words(s.all()) }),
		"Fingerprint", guppyFP, "Addresses", "100.64.0.2:7373", "Path", "direct",
		"May use none of this machine's keys")

	name := all[*widget.Entry](s.body)[0]

	onUI(func() {
		name.SetText("laptop")
	})

	tap(t, u, onUI, button(s.all(), desktop.RenameButton))

	// The page behind the sheet, which the poll never repaints, is drawn
	// again with the new name.
	if !strings.Contains(read(onUI, func() string { return words(u.page) }), "laptop") {
		t.Error("the page was not drawn again after the rename")
	}

	selects := all[*widget.Select](s.body)

	onUI(func() {
		selects[0].SetSelectedIndex(2)
	})

	checks := all[*kit.Check](s.body)

	onUI(func() {
		checks[1].SetChecked(true)
	})

	tap(t, u, onUI, button(s.all(), desktop.AccessApply))

	if !strings.Contains(read(onUI, func() string { return words(s.all()) }), "May use 1 of this machine's keys") {
		t.Error("the key access did not redraw from the answer")
	}

	end := button(s.all(), "Revoke this pairing")

	tap(t, u, onUI, end)

	r.wasCalled(t, "rename "+guppyFP+" laptop", "peer keys "+guppyFP+" false ["+playKey+"]")

	tap(t, u, onUI, end)

	r.wasCalled(t, "rename "+guppyFP+" laptop", "peer keys "+guppyFP+" false ["+playKey+"]",
		"revoke peer "+guppyFP+" cascade false")

	if sheetOf(u) != nil || u.Route() != desktop.Home {
		t.Error("ending the pairing did not close the sheet and go Home")
	}
}

// TestHomeExtendsAndCallsOff: Extend opens the clock and sends the length
// chosen; Call off withdraws the pairing.
func TestHomeExtendsAndCallsOff(t *testing.T) {
	u, r, onUI := newRig(t)
	home := read(onUI, func() fyne.CanvasObject { return u.page })

	tap(t, u, onUI, button(home, desktop.CallOff))
	r.wasCalled(t, "withdraw "+pairSess)

	home = read(onUI, func() fyne.CanvasObject { return u.page })

	tap(t, u, onUI, button(home, desktop.ExtendButton))

	s := currentSheet(onUI)(u)
	if s == nil || s.title != desktop.ExtendTitle {
		t.Fatal("Extend opened no sheet")
	}

	// The ceiling is the instance's longest promise: eight hours, so the
	// clock offers no hour past it.
	hours := all[*widget.Select](s.body)[0]
	if n := read(onUI, func() int { return len(hours.Options) }); n != 9 {
		t.Errorf("the hour field offers %d hours", n)
	}

	tap(t, u, onUI, button(s.all(), "15 minutes"))
	tap(t, u, onUI, button(s.all(), "Run for 15 minutes from now"))

	r.wasCalled(t, "withdraw "+pairSess, "extend "+grantID+" 15m0s")

	if currentSheet(onUI)(u) != nil {
		t.Error("the sheet stayed up after the promise was extended")
	}
}

// TestSettingsSheets: the cards say what the server answered, each switch
// and sheet sends what was asked, and the next reading draws the new state.
func TestSettingsSheets(t *testing.T) {
	u, r, onUI := newRig(t)
	settings := desktop.Route{Name: desktop.RouteSettings}
	pageWords := func() string {
		return read(onUI, func() string { return words(u.page) })
	}

	goTo(u, onUI, settings)

	mustSay(t, "Settings", pageWords(),
		"Asks for the passphrase after every restart", "anybody logged in as this user",
		desktop.PeerChannelHeading, "Listening on 2 addresses", "Nobody has said, so the policy decides.",
		"docker0 — a container bridge", "Peers dial",
		"The tunnel is off — peers are reached at their addresses only",
		"Turning this on is a public exposure.", "The DERP operator learns who pairs with whom.",
		"Signing requests wait up to 1 hour")

	page := func() fyne.CanvasObject {
		return read(onUI, func() fyne.CanvasObject { return u.page })
	}

	tap(t, u, onUI, button(page(), "Unlock at login"))
	tap(t, u, onUI, button(page(), "Turn the tunnel on"))

	mustSay(t, "Settings after the switches", pageWords(),
		"Unlocks from the keychain at login", "The tunnel is on, through DERP region fra")

	tap(t, u, onUI, button(page(), desktop.ListenChange))

	s := currentSheet(onUI)(u)

	tap(t, u, onUI, button(s.all(), desktop.ListenSet))

	if got := read(onUI, func() string { return words(s.all()) }); !strings.Contains(got, desktop.ListenNeedsSpec) {
		t.Error("an empty address field was not refused")
	}

	addresses := all[*widget.Entry](s.body)[0]
	public := all[*kit.Check](s.body)[0]

	onUI(func() {
		test.Type(addresses, "7443")
		public.SetChecked(true)
	})

	tap(t, u, onUI, button(s.all(), desktop.ListenSet))

	mustSay(t, "the listen sheet", read(onUI, func() string { return words(s.all()) }),
		"The previous addresses are back.")

	tap(t, u, onUI, button(s.all(), desktop.ListenAuto))
	tap(t, u, onUI, button(s.all(), desktop.ListenClear))

	onUI(s.close)

	// Two cards have a Change: the listen card's comes first, the signing
	// budget's last.
	changes := read(onUI, func() []*widget.Button {
		var found []*widget.Button

		walk(u.page, func(o fyne.CanvasObject) {
			if b, ok := asButton(o); ok && b.Text == desktop.SignTimeoutChange {
				found = append(found, b)
			}
		})

		return found
	})

	if len(changes) != 2 {
		t.Fatalf("Settings has %d Change buttons", len(changes))
	}

	tap(t, u, onUI, changes[1])

	s = currentSheet(onUI)(u)

	mustSay(t, "the timeout sheet", read(onUI, func() string { return words(s.all()) }),
		"1 hour (the default)", "Wait up to 1 hour")

	tap(t, u, onUI, button(s.all(), "15 minutes"))
	tap(t, u, onUI, button(s.all(), "Wait up to 15 minutes"))

	r.wasCalled(t,
		"unlock at login true",
		"tunnel true",
		`listen "7443" true false`,
		`listen "auto" false false`,
		`listen "" false true`,
		"timeout 15m0s")

	if currentSheet(onUI)(u) != nil {
		t.Error("the timeout sheet stayed up after saving")
	}

	mustSay(t, "Settings after saving", pageWords(), "Signing requests wait up to 15 minutes")
}

// TestEscapeClosesASheet: Escape that reaches the window closes the sheet,
// and the window stops listening for it once the sheet is gone.
func TestEscapeClosesASheet(t *testing.T) {
	u, _, onUI := newRig(t)

	onUI(u.openNewKeySheet)
	u.Wait()

	onUI(func() {
		u.Window.Canvas().OnTypedKey()(&fyne.KeyEvent{Name: fyne.KeyEscape})
	})

	if currentSheet(onUI)(u) != nil {
		t.Fatal("Escape left the sheet up")
	}

	if read(onUI, func() bool { return u.Window.Canvas().OnTypedKey() != nil }) {
		t.Error("the window still listens for the closed sheet's Escape")
	}
}

// TestSheetFitsItsBody: a short sheet is as tall as its body and footer,
// not sheetHeight with the rest blank (fit.go).
func TestSheetFitsItsBody(t *testing.T) {
	u, _, onUI := newUI(t, bridge.Options{})

	onUI(func() {
		u.Window.Resize(fyne.NewSize(1120, 760))
		u.openSignTimeoutSheet(bridge.SettingsView{})
	})

	eventually(t, "the sheet fits its body", func() bool {
		return read(onUI, func() bool {
			s := u.sheet

			return s != nil && s.bodyMin.Size().Height >= s.bodyMin.MinSize().Height-0.5 &&
				s.content.Size().Height < sheetHeight-100
		})
	})
}
