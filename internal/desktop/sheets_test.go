package desktop_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func TestPressTwice(t *testing.T) {
	p := desktop.RemoveKeyPress("work")

	if p.Label() != "Remove this key" || p.Said() != "" || p.IsArmed() {
		t.Fatalf("an idle button says %q / %q", p.Label(), p.Said())
	}

	if p.Press() {
		t.Fatal("the first press acted")
	}

	if !strings.Contains(p.Label(), "Forget work") || p.Said() == "" {
		t.Errorf("an armed button says %q / %q", p.Label(), p.Said())
	}

	if !p.Press() {
		t.Fatal("the second press did not act")
	}

	if p.IsArmed() || p.Label() != "Remove this key" {
		t.Error("acting left the button armed, so a failed call would act on one press")
	}

	// Leaving disarms: the press after it is a first press again.
	p.Press()
	p.Disarm()

	if p.Press() {
		t.Error("a press after leaving acted")
	}
}

func TestPressTwiceWords(t *testing.T) {
	for name, p := range map[string]desktop.PressTwice{
		"send":    desktop.SendKeyPress("work", "guppy"),
		"remove":  desktop.RemoveKeyPress("work"),
		"end":     desktop.EndPairingPress("guppy"),
		"retract": desktop.RetractPress(),
	} {
		if p.Idle == "" || p.Armed == "" || p.Idle == p.Armed {
			t.Errorf("%s: %+v", name, p)
		}
	}

	if got := desktop.SendKeyPress("work", "guppy").Armed; got != "Send work to guppy — this cannot be undone" {
		t.Errorf("send says %q", got)
	}

	if got := desktop.EndPairingPress("guppy").Armed; got != "Forget guppy — this cannot be undone" {
		t.Errorf("ending says %q", got)
	}
}

func TestKeyPills(t *testing.T) {
	cases := []struct {
		key  bridge.KeyView
		want []string
	}{
		{bridge.KeyView{AgentUse: true}, nil},
		{bridge.KeyView{}, []string{"not offered"}},
		{bridge.KeyView{Disabled: true}, []string{"off"}},
		{bridge.KeyView{AgentUse: true, Hardware: true}, []string{"secure element"}},
		{
			bridge.KeyView{AgentUse: true, HandedTo: []bridge.KeyTransferView{{Peer: "guppy"}}},
			[]string{"copied"},
		},
		{
			bridge.KeyView{Disabled: true, ReceivedFrom: &bridge.KeyTransferView{Peer: "guppy"}},
			[]string{"off", "copied"},
		},
	}

	for _, tc := range cases {
		if got := desktop.KeyPills(tc.key); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.key, got, tc.want)
		}
	}
}

func TestWhereElseAndBorrowed(t *testing.T) {
	facts := desktop.WhereElse(bridge.KeyView{
		ReceivedFrom: &bridge.KeyTransferView{Peer: "phone", At: "Mon"},
		HandedTo:     []bridge.KeyTransferView{{Peer: "guppy"}},
	})

	if len(facts) != 2 || facts[0].Value != "phone, Mon" || facts[1].Value != "guppy" {
		t.Errorf("where else: %+v", facts)
	}

	if len(desktop.WhereElse(bridge.KeyView{})) != 0 {
		t.Error("a key held only here lists somewhere else")
	}

	for want, key := range map[string]bridge.BorrowedKeyView{
		"held here too": {HeldHere: true, Available: true},
		"available":     {Available: true},
		"unreachable":   {LastSeen: "yesterday"},
	} {
		if got := desktop.BorrowedState(key); got != want {
			t.Errorf("%+v: %q", key, got)
		}
	}

	if got := desktop.LastOffered(bridge.BorrowedKeyView{LastSeen: "yesterday"}); got != "Last offered yesterday" {
		t.Errorf("last offered: %q", got)
	}
}

func TestToggles(t *testing.T) {
	if desktop.AgentUseOf(true).Button != "Stop offering it" ||
		desktop.AgentUseOf(false).Button != "Offer it to the agent" {
		t.Error("the agent switch says the wrong thing")
	}

	if desktop.EnabledOf(true).Button != "Turn it back on" ||
		desktop.EnabledOf(false).Button != "Turn it off" {
		t.Error("the on/off switch says the wrong thing")
	}

	enrolled := desktop.UnlockAtLoginOf(bridge.UnlockAtLoginView{Enrolled: true, PassphraseWrapping: true})
	if enrolled.Button != "Stop unlocking at login" || enrolled.Warning != "" {
		t.Errorf("enrolled: %+v", enrolled)
	}

	// What enrolling gives up is said before the button is pressed.
	not := desktop.UnlockAtLoginOf(bridge.UnlockAtLoginView{PassphraseWrapping: true})
	if not.Button != "Unlock at login" || !strings.Contains(not.Note, "anybody logged in as this user") {
		t.Errorf("not enrolled: %+v", not)
	}

	if desktop.UnlockAtLoginOf(bridge.UnlockAtLoginView{Enrolled: true}).Warning == "" {
		t.Error("a store the passphrase no longer opens is not warned about")
	}

	if body := desktop.UnlockAtLoginBody(bridge.UnlockAtLoginView{}); body.Enrol == nil || !*body.Enrol {
		t.Error("the button does not enrol an instance that is not enrolled")
	}
}

func TestTunnel(t *testing.T) {
	cases := []struct {
		view       bridge.TunnelView
		title      string
		button     string
		switchable bool
	}{
		{bridge.TunnelView{}, "This build has no tunnel", "Turn the tunnel on", false},
		{
			bridge.TunnelView{Available: true},
			"The tunnel is off — peers are reached at their addresses only", "Turn the tunnel on", true,
		},
		{
			bridge.TunnelView{Available: true, Enabled: true, Running: true, Region: "fra"},
			"The tunnel is on, through DERP region fra", "Turn the tunnel off", true,
		},
		{
			bridge.TunnelView{Available: true, Enabled: true, Detail: "dialling"},
			"The tunnel is on and not up yet — dialling", "Turn the tunnel off", true,
		},
		{bridge.TunnelView{Enabled: true}, "This build has no tunnel", "Turn the tunnel off", true},
	}

	for _, tc := range cases {
		got := desktop.TunnelOf(tc.view)
		if got.Title != tc.title || got.Button != tc.button ||
			desktop.TunnelSwitchable(tc.view) != tc.switchable {
			t.Errorf("%+v: %+v", tc.view, got)
		}
	}

	if body := desktop.TunnelBody(bridge.TunnelView{Enabled: true}); body.Enabled == nil || *body.Enabled {
		t.Error("the switch does not turn an enabled tunnel off")
	}
}

func TestListenWords(t *testing.T) {
	listen := bridge.ListenView{
		Spec:       "auto",
		Source:     "flag",
		StoredSpec: "0.0.0.0:7443",
		Chose:      "the tailnet addresses",
		Bound:      []string{"100.64.0.1:7443", "192.168.1.2:7443"},
		Advertised: []string{"100.64.0.1:7443"},
	}

	if got := desktop.ListenTitle(listen); got != "Listening on 2 addresses" {
		t.Errorf("title %q", got)
	}

	facts := desktop.ListenFacts(listen)

	var labels []string
	for _, f := range facts {
		labels = append(labels, f.Label)
	}

	if want := []string{"Setting", "Stored", "Chose", "Bound", "", "Peers dial"}; !slices.Equal(labels, want) {
		t.Errorf("facts %v", labels)
	}

	if got := desktop.ListenTitle(bridge.ListenView{Detail: "address in use"}); got != "Not listening — address in use" {
		t.Errorf("title %q", got)
	}

	if _, ok := desktop.ListenSpecBody("  ", true); ok {
		t.Error("an empty field is sent")
	}

	body, ok := desktop.ListenSpecBody(" 7443 ", true)
	if !ok || body.Spec != "7443" || !body.AllowPublic || body.Clear {
		t.Errorf("typed body %+v", body)
	}

	if got := desktop.ListenTyped(bridge.ListenView{Spec: "7443", Source: "stored", Tier: "explicit"}); got != "7443" {
		t.Errorf("the field starts with %q", got)
	}

	if got := desktop.ListenSaid(bridge.ListenChangeView{Detail: "the previous addresses are back"}); got != "The previous addresses are back." {
		t.Errorf("said %q", got)
	}
}

func TestSignTimeoutClock(t *testing.T) {
	settings := bridge.SettingsView{
		SignTimeoutSeconds:        1800,
		DefaultSignTimeoutSeconds: 7200,
		MinSignTimeoutSeconds:     30,
		MaxSignTimeoutSeconds:     24 * 3600,
	}

	c := desktop.NewSignTimeoutClock(settings)

	if c.Seconds() != 1800 || c.Label() != "Wait up to 30 minutes" || !c.Enabled() {
		t.Errorf("starts at %d, %q", c.Seconds(), c.Label())
	}

	var labels []string
	for _, s := range c.Suggestions {
		labels = append(labels, s.Label)
	}

	want := []string{"5 minutes", "15 minutes", "1 hour", "2 hours (the default)", "4 hours"}
	if !slices.Equal(labels, want) {
		t.Errorf("suggestions %v", labels)
	}

	c.SetLength(0, 0)

	if c.Enabled() {
		t.Error("no time at all may be saved")
	}

	c.SetLength(30, 30)

	if h, m := c.Length(); h != 24 || m != 0 {
		t.Errorf("past the ceiling the clock holds %d h %d min", h, m)
	}

	if body := desktop.SignTimeoutBody(c); body.Seconds == nil || *body.Seconds != 24*3600 {
		t.Errorf("body %+v", body)
	}
}

func TestExtendClock(t *testing.T) {
	c := desktop.NewExtendClock(&bridge.SettingsView{MaxGrantSeconds: 2 * 3600})

	if c.Seconds() != 3600 || c.Label() != "Run for 1 hour from now" {
		t.Errorf("starts at %d, %q", c.Seconds(), c.Label())
	}

	if len(c.Suggestions) != 2 {
		t.Errorf("suggestions past the ceiling are offered: %+v", c.Suggestions)
	}

	if c := desktop.NewExtendClock(nil); c.Max != desktop.DefaultMaxGrantSeconds {
		t.Errorf("without settings the ceiling is %d", c.Max)
	}

	grant := bridge.GrantSummaryView{Description: "git push", Expires: "at 5", Delegated: true}
	if !strings.Contains(desktop.ExtendDelegatedNote(grant), "a paired machine") {
		t.Error("a delegated grant does not say it has to reach its holder")
	}

	grant.Delegated = false
	if desktop.ExtendDelegatedNote(grant) != "" {
		t.Error("a grant kept here says it has to reach a holder")
	}
}

func TestPeerKeysForm(t *testing.T) {
	held := []bridge.KeyView{
		{Label: "work", Fingerprint: "SHA256:work", Comment: "hugo@guppy"},
		{Label: "play", Fingerprint: "SHA256:play"},
	}

	form := desktop.NewPeerKeys(bridge.PeerView{
		Fingerprint: "SHA256:peer", AllowedKeys: []string{"SHA256:play"},
	}, held)

	if form.Choice != desktop.AccessSome || !form.ShowList() {
		t.Fatalf("a peer with a list starts at %q", form.Choice)
	}

	if form.Ticks[0].Label != "work — hugo@guppy" || form.Ticks[0].Ticked || !form.Ticks[1].Ticked {
		t.Errorf("ticks %+v", form.Ticks)
	}

	form.Tick("SHA256:work", true)
	form.Tick("SHA256:play", false)

	body := form.Body()
	if body.Peer != "SHA256:peer" || body.AllKeys == nil || *body.AllKeys ||
		!slices.Equal(body.Keys, []string{"SHA256:work"}) {
		t.Errorf("some: %+v", body)
	}

	form.Choose(desktop.AccessAll)

	body = form.Body()
	if !*body.AllKeys || len(body.Keys) != 0 || form.ShowList() {
		t.Errorf("all: %+v", body)
	}

	form.Choose(desktop.AccessNone)

	body = form.Body()
	if *body.AllKeys || len(body.Keys) != 0 || body.Keys == nil {
		t.Errorf("none: %+v", body)
	}

	if got := desktop.NewPeerKeys(bridge.PeerView{MayUseKeys: true}, held).Choice; got != desktop.AccessAll {
		t.Errorf("a peer that may use every key starts at %q", got)
	}
}

func TestRenameCheck(t *testing.T) {
	if _, refusal := desktop.RenameCheck("guppy", "  "); refusal != "A machine needs a name." {
		t.Errorf("empty: %q", refusal)
	}

	if _, refusal := desktop.RenameCheck("guppy", " guppy "); refusal == "" {
		t.Error("the same name is sent")
	}

	if wanted, refusal := desktop.RenameCheck("guppy", " laptop "); wanted != "laptop" || refusal != "" {
		t.Errorf("%q, %q", wanted, refusal)
	}
}

func TestPeerWords(t *testing.T) {
	phone := bridge.PeerView{Name: "phone", Fingerprint: "SHA256:phone", State: "away", LastSeen: "Tue"}

	reach, ok := desktop.ReachOf(phone)
	if !ok || reach.Title != "Last connected Tue" || reach.Connected {
		t.Errorf("reach %+v", reach)
	}

	if _, ok := desktop.ReachOf(bridge.PeerView{Dialable: true}); ok {
		t.Error("a machine this one dials has a reach card")
	}

	facts := desktop.PeerFacts(bridge.PeerView{
		Fingerprint: "SHA256:box", Addresses: []string{"a:1", "b:2"}, Dialable: true,
		LastSeen: "now", Path: "direct", Tunnel: "tunnel off here",
	})

	var labels []string
	for _, f := range facts {
		labels = append(labels, f.Label)
	}

	if want := []string{"Fingerprint", "Addresses", "", "Last connected", "Path", "Tunnel"}; !slices.Equal(labels, want) {
		t.Errorf("facts %v", labels)
	}

	in := bridge.InstanceView{Borrowed: []bridge.BorrowedKeyView{
		{Label: "a", Peer: "phone"}, {Label: "b", Peer: "box"},
	}}

	if lent := desktop.LentBy(in, phone); len(lent) != 1 || lent[0].Label != "a" {
		t.Errorf("lent %+v", lent)
	}

	if desktop.AccessTitle(bridge.PeerView{KeyAccess: "2"}) != "May use 2 of this machine's keys" ||
		desktop.AccessTitle(bridge.PeerView{MayUseKeys: true}) != "May use all of this machine's keys" {
		t.Error("the access title is wrong")
	}
}

func TestEndorsementWords(t *testing.T) {
	inert := desktop.EndorsementOf(bridge.EndorsementSummaryView{
		Description: "git push", Expires: "in 1h", Issuer: "phone", Requester: "box",
		InertBecause: "it was made for another holder", UseCount: 3, Unreported: 1,
	})

	if inert.Pill != "not applied here" || inert.Count != "3" ||
		!slices.Equal(inert.Notes, []string{
			"It was made for another holder.",
			"1 of those have not been reported to phone yet.",
		}) {
		t.Errorf("inert %+v", inert)
	}

	live := desktop.EndorsementOf(bridge.EndorsementSummaryView{Live: true, Issuer: "phone"})
	if live.Pill != "signing" || live.Title != "A promise about a key" || len(live.Notes) != 1 {
		t.Errorf("live %+v", live)
	}

	r := desktop.RetractedOf(bridge.EndorsementSummaryView{Requester: "box"},
		bridge.RetractedView{Told: []string{"SHA256:a"}, Unreached: []string{"SHA256:b"}})
	if r.Warning == "" || r.Nobody != "" || !strings.Contains(r.Note, "box cannot spend it") {
		t.Errorf("retracted %+v", r)
	}

	if desktop.RetractedOf(bridge.EndorsementSummaryView{}, bridge.RetractedView{}).Nobody == "" {
		t.Error("nobody to tell is not said")
	}

	body := desktop.RetractBody(bridge.EndorsementSummaryView{ID: "e1", Key: "SHA256:k"})
	if body.ID != "e1" || body.Key != "SHA256:k" || body.Reason != desktop.RetractReason {
		t.Errorf("body %+v", body)
	}
}

func TestParkedWords(t *testing.T) {
	key := bridge.LocalKeyView{
		Fingerprint: "SHA256:cert", KeyFingerprint: "SHA256:key", Certificate: true, Confirm: true,
	}

	if desktop.ParkedTitle(key) != "(no label)" || desktop.ParkedBy(key) != "Added by a program" {
		t.Error("an unlabelled parked key is misnamed")
	}

	if !slices.Equal(desktop.ParkedPills(key), []string{"certificate", "confirm each use"}) {
		t.Errorf("pills %v", desktop.ParkedPills(key))
	}

	facts := desktop.ParkedFacts(key)
	if facts[1].Label != "Key under the certificate" || facts[len(facts)-1].Value != "asks, as the program requested" {
		t.Errorf("facts %+v", facts)
	}

	// The view carries the instant, and the row says how long is left as of
	// the clock it is drawn by (decision CE).
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	expires := now.Add(2*time.Hour + 31*time.Minute)
	parked := bridge.LocalKeyView{
		Expires:   expires.Format(time.RFC1123),
		ExpiresAt: expires.Format(time.RFC3339),
	}

	if got := desktop.ParkedExpiry(parked, now); got != "Goes in 2h 31m." {
		t.Errorf("expiry %q", got)
	}

	if got := desktop.ParkedExpiry(parked, now.Add(time.Hour)); got != "Goes in 1h 31m." {
		t.Errorf("expiry an hour later %q", got)
	}

	if got := desktop.ParkedExpiry(bridge.LocalKeyView{}, now); got !=
		"Stays until the daemon restarts or the store is sealed." {
		t.Errorf("expiry of a key that stays %q", got)
	}
}

func TestOfferWords(t *testing.T) {
	offer := bridge.KeyOfferView{Peer: "phone"}

	if desktop.OfferTitle(offer) != "A key" || desktop.OfferSheetTitle(offer) != "A key from phone" {
		t.Error("an unlabelled offer is misnamed")
	}

	if body := desktop.OfferAnswer(false, "typed"); body.Accept || body.Label != "" {
		t.Errorf("refusing sends %+v", body)
	}

	if body := desktop.OfferAnswer(true, "mine"); !body.Accept || body.Label != "mine" {
		t.Errorf("accepting sends %+v", body)
	}
}

// TestSendKeyWipesThePassphrase: the daemon gets the passphrase, and the
// bytes it was sent from are zero once the call returns, whatever it
// answered.
func TestSendKeyWipesThePassphrase(t *testing.T) {
	var got string

	refuse := false

	session := bridge.NewSession(bridge.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		SendKey: func(_ context.Context, key, peer string, passphrase []byte) (string, error) {
			got = key + " " + peer + " " + string(passphrase)

			if refuse {
				return "", errors.New("that is not the passphrase")
			}

			return "guppy", nil
		},
	})

	api := frontend.NewAPI(session.Handler())

	for _, fail := range []bool{false, true} {
		refuse = fail
		passphrase := desktop.PassphraseOf("correct horse")

		sent, err := desktop.SendKey(api, "SHA256:key", "SHA256:peer", passphrase)
		if fail != (err != nil) {
			t.Fatalf("refuse %v: %v", fail, err)
		}

		if !fail && sent.Peer != "guppy" {
			t.Errorf("sent %+v", sent)
		}

		if got != "SHA256:key SHA256:peer correct horse" {
			t.Errorf("the daemon was asked %q", got)
		}

		for _, b := range passphrase {
			if b != 0 {
				t.Fatalf("refuse %v: the passphrase survived: %q", fail, passphrase)
			}
		}
	}
}

func TestPairingRequestID(t *testing.T) {
	if got := desktop.PairingRequestID(bridge.PairingSummaryView{URL: "/?request=pair%2D1"}); got != "pair-1" {
		t.Errorf("got %q", got)
	}

	if got := desktop.PairingRequestID(bridge.PairingSummaryView{}); got != "" {
		t.Errorf("an answered pairing names %q", got)
	}
}

func TestTunnelSaysTheDaemonsTwoSentences(t *testing.T) {
	got := desktop.TunnelOf(bridge.TunnelView{Exposure: "exposed", Metadata: "metadata"})
	if got.Note != "exposed" || got.More != "metadata" {
		t.Errorf("%+v", got)
	}
}

func TestHomeRowWords(t *testing.T) {
	c := desktop.CoveredOf(bridge.GrantSummaryView{
		UseCount: 2, Delegated: true,
		Uses: []bridge.GrantUseView{{When: "10:00", Kind: "git-sign", Subject: "main"}, {When: "10:05", Kind: "ssh-auth"}},
	})

	if c.Title != "What it covered (2)" || !slices.Equal(c.Lines, []string{"10:00 · git-sign · main", "10:05 · ssh-auth"}) ||
		c.Note == "" {
		t.Errorf("covered %+v", c)
	}

	if c := desktop.CoveredOf(bridge.GrantSummaryView{UseCount: 3}); c.Title != "" || c.Note == "" {
		t.Errorf("counted, not reported: %+v", c)
	}

	if got := desktop.Unreported(bridge.DelegationSummaryView{Unreported: 2, Approver: "phone"}); got !=
		"2 of those have not been reported to phone yet." {
		t.Errorf("unreported %q", got)
	}
}
