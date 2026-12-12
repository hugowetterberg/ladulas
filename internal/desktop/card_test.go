package desktop_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

const (
	keyFingerprint   = "SHA256:keykeykeykeykeykeykeykeykeykeykeykeykeyk"
	hostKey          = "SHA256:hosthosthosthosthosthosthosthosthosthostho"
	digest           = "SHA256:digestdigestdigestdigestdigestdigestdiges"
	treeHash         = "e95bc8444bcd06692c882451e807e45dfe27b5ba"
	parentHash       = "937fa9137d03e1ca64111b86264e78dc907127e7"
	localFingerprint = "SHA256:locallocallocallocallocallocallocallocal"
	peerFingerprint  = "SHA256:peerpeerpeerpeerpeerpeerpeerpeerpeerpeerp"
	commitMessage    = "a subject line\n\nthe body of the commit,\nover two lines"
	commitBody       = "the body of the commit,\nover two lines"
)

func testKey() *bridge.KeyView {
	return &bridge.KeyView{
		Label:       "work",
		Fingerprint: keyFingerprint,
		Algorithm:   "ssh-ed25519",
		Comment:     "hugo@guppy",
	}
}

func localRequester() *bridge.RequesterView {
	return &bridge.RequesterView{
		Name:    "guppy",
		Local:   true,
		Program: "/usr/bin/ssh (pid 4242)",
		App:     "kitty",
		Asker:   "kitty (session 7)",
		Chain:   "ssh ← zsh ← kitty",
	}
}

func remoteRequester() *bridge.RequesterView {
	return &bridge.RequesterView{
		Name:    "buildbox",
		Address: "10.0.0.7:4711",
		Program: "/usr/bin/ladulas-sign (pid 99)",
		App:     "emacs",
		Asker:   "emacs (session 3)",
		Chain:   "ladulas-sign ← git ← emacs",
	}
}

func gitRequest(verified bool, requester *bridge.RequesterView) bridge.RequestView {
	return bridge.RequestView{
		ID:        "req-git",
		Kind:      "git-sign",
		CreatedAt: "Tue, 08 Dec 2026 10:00:00 CET",
		Title:     "Sign a commit",
		Subject:   "a subject line",
		Key:       testKey(),
		Requester: requester,
		Git: &bridge.GitView{
			Verified:   verified,
			ObjectType: "commit",
			Operation:  "commit",
			Repository: "/home/hugo/Projects/ladulas",
			OriginURL:  "git@github.com:hugowetterberg/ladulas.git",
			Branch:     "main",
			Subject:    "a subject line",
			Message:    commitMessage,
			Body:       commitBody,
			Author: &bridge.IdentityView{
				Name: "A U Thor", Email: "author@example.test",
				Time: "2026-12-08 10:00", Timezone: "+0100",
			},
			Committer: &bridge.IdentityView{
				Name: "C O Mitter", Email: "committer@example.test",
			},
			Tree:    treeHash,
			Parents: []string{parentHash},
			ExtraHeaders: []bridge.HeaderView{
				{Name: "mergetag", Value: "object deadbeef"},
			},
			Diff: &bridge.DiffView{
				FilesChanged: 2, Insertions: 10, Deletions: 3,
				Files: []bridge.DiffFileView{{NewPath: "README.md"}},
			},
		},
	}
}

func cardFixtures() map[string]bridge.RequestView {
	unverified := gitRequest(false, remoteRequester())
	unverified.Git.VerificationError = "the object does not match the payload"

	return map[string]bridge.RequestView{
		"git-sign verified":   gitRequest(true, localRequester()),
		"git-sign unverified": unverified,
		"git-sign without git context": {
			ID:        "req-digest",
			Kind:      "git-sign",
			Title:     "Sign a commit",
			Key:       testKey(),
			Requester: localRequester(),
			Sshsig: &bridge.SshsigView{
				Namespace:     "git",
				HashAlgorithm: "sha512",
				Digest:        digest,
			},
		},
		"ssh-auth": {
			ID:        "req-ssh",
			Kind:      "ssh-auth",
			Title:     "Log in",
			Subject:   "git@github.com",
			Key:       testKey(),
			Requester: localRequester(),
			SSHAuth: &bridge.SSHAuthView{
				Destination: "github.com",
				HostKey:     hostKey,
				KnownHosts:  "in ~/.ssh/known_hosts",
				Known:       true,
				Username:    "git",
				Bound:       false,
				Path:        []string{"jump.example.test"},
			},
		},
		"sshsig": {
			ID:        "req-sshsig",
			Kind:      "sshsig",
			Title:     "Sign a file",
			Subject:   "namespace file",
			Key:       testKey(),
			Requester: remoteRequester(),
			Sshsig: &bridge.SshsigView{
				Namespace:     "file",
				HashAlgorithm: "sha512",
				Digest:        digest,
			},
		},
		"opaque-sign": {
			ID:        "req-opaque",
			Kind:      "opaque-sign",
			Title:     "Sign something unrecognised",
			Key:       testKey(),
			Requester: localRequester(),
			Danger:    true,
			Warnings:  []string{"Nothing about this payload is known."},
			Opaque: &bridge.OpaqueView{
				Reason: "not an SSH signature or a login",
				Length: 64,
				Digest: digest,
			},
		},
		"pairing": {
			ID:        "req-pair",
			Kind:      "pairing",
			Title:     "Pair with buildbox",
			Subject:   "buildbox",
			Requester: remoteRequester(),
			Pairing: &bridge.PairingView{
				Name:             "buildbox",
				Fingerprint:      peerFingerprint,
				Address:          "10.0.0.7:4711",
				Direction:        "buildbox may ask this machine to approve",
				LocalName:        "guppy",
				LocalFingerprint: localFingerprint,
				Addresses:        []string{"10.0.0.7:4711", "[fd00::7]:4711"},
				FailedAttempts: []bridge.PairingAttemptView{
					{Source: "10.0.0.9", Outcome: "wrong PIN"},
				},
			},
		},
		"generic": {
			ID:        "req-list",
			Kind:      "key-list",
			Title:     "List the keys",
			Requester: remoteRequester(),
			Details: []bridge.DetailView{
				{Label: "Asked for", Value: "every key"},
				{Label: "Purpose", Value: "deploy", Asserted: true},
			},
		},
	}
}

// infoValues is everything behind the (i), by label.
func infoValues(card desktop.Card) map[string][]string {
	values := map[string][]string{}

	for _, section := range card.Info {
		for _, fact := range section.Facts {
			values[fact.Label] = append(values[fact.Label], fact.Value)
		}
	}

	return values
}

// onCard is every value drawn on the card itself, outside the (i).
func onCard(card desktop.Card) []string {
	values := []string{
		card.Lead.What, card.Lead.On, card.Lead.Program, card.Lead.Machine,
		card.Lead.Key, card.Body,
	}

	for _, verdict := range card.Verdicts {
		values = append(values, verdict.Text, verdict.Detail)
	}

	for _, list := range [][]desktop.Fact{card.Facts, card.Claims} {
		for _, fact := range list {
			values = append(values, fact.Value)
		}
	}

	return values
}

func contains(list []string, want string) bool {
	for _, value := range list {
		if value == want {
			return true
		}
	}

	return false
}

func TestCardOfLeadsWithDecisionWsFourFacts(t *testing.T) {
	for name, view := range cardFixtures() {
		t.Run(name, func(t *testing.T) {
			card := desktop.CardOf(view)

			if card.Lead.What != view.Title {
				t.Errorf("what is asked: %q, want the title %q", card.Lead.What, view.Title)
			}

			if card.Lead.On != view.Subject {
				t.Errorf("on what: %q, want the subject %q", card.Lead.On, view.Subject)
			}

			if card.Lead.Machine != view.Requester.Name {
				t.Errorf("which machine: %q, want %q", card.Lead.Machine, view.Requester.Name)
			}

			if card.Lead.Program != view.Requester.App {
				t.Errorf("which program: %q, want the app %q, not the helper",
					card.Lead.Program, view.Requester.App)
			}

			if !strings.Contains(card.Lead.By(), view.Requester.Name) {
				t.Errorf("the by-line %q does not name the machine", card.Lead.By())
			}

			if view.Key != nil && card.Lead.Key != "work (hugo@guppy)" {
				t.Errorf("which key: %q", card.Lead.Key)
			}

			// A remote machine's account of its own processes is its word.
			if !view.Requester.Local && card.Lead.ProgramClaim == "" {
				t.Error("a remote program is not marked as a claim")
			}

			if view.Requester.Local && card.Lead.ProgramClaim != "" {
				t.Errorf("a local program is marked as a claim: %q", card.Lead.ProgramClaim)
			}
		})
	}
}

// What W puts behind the (i) is there, and not on the card.
func TestCardOfPutsTheMachineryBehindTheInfo(t *testing.T) {
	for name, view := range cardFixtures() {
		t.Run(name, func(t *testing.T) {
			card := desktop.CardOf(view)
			info := infoValues(card)
			drawn := onCard(card)

			hidden := []string{view.ID, view.Requester.Program, view.Requester.Chain}

			if view.Key != nil {
				hidden = append(hidden, view.Key.Fingerprint, view.Key.Algorithm)
			}

			if view.SSHAuth != nil {
				hidden = append(hidden, view.SSHAuth.HostKey)
			}

			if view.Sshsig != nil {
				hidden = append(hidden, view.Sshsig.Digest, view.Sshsig.HashAlgorithm)
			}

			if view.Opaque != nil {
				hidden = append(hidden, view.Opaque.Digest)
			}

			if git := view.Git; git != nil {
				hidden = append(hidden, git.Tree, git.Parents[0], git.OriginURL,
					git.ExtraHeaders[0].Value)
			}

			for _, value := range hidden {
				found := false

				for _, values := range info {
					found = found || contains(values, value)
				}

				if !found {
					t.Errorf("%q is not behind the (i)", value)
				}

				if contains(drawn, value) {
					t.Errorf("%q is on the card itself", value)
				}
			}
		})
	}
}

func TestCardOfCarriesTheBodyNotTheMessage(t *testing.T) {
	for _, verified := range []bool{true, false} {
		card := desktop.CardOf(gitRequest(verified, localRequester()))

		if card.Body != commitBody {
			t.Errorf("verified=%v: the body is %q, want %q", verified, card.Body, commitBody)
		}

		for _, value := range onCard(card) {
			if strings.Contains(value, "a subject line\n") {
				t.Errorf("verified=%v: the raw message reached the card: %q", verified, value)
			}
		}

		if verified && card.BodyClaim != "" {
			t.Errorf("a checked body is marked: %q", card.BodyClaim)
		}

		if !verified && card.BodyClaim != desktop.Unchecked {
			t.Errorf("an unchecked body is marked %q", card.BodyClaim)
		}
	}

	onlySubject := gitRequest(true, localRequester())
	onlySubject.Git.Message = "a subject line"
	onlySubject.Git.Body = ""

	if card := desktop.CardOf(onlySubject); card.Body != "" {
		t.Errorf("a commit that is only a subject has a body: %q", card.Body)
	}
}

func TestCardOfMarksTheRequestersClaims(t *testing.T) {
	local := desktop.CardOf(gitRequest(true, localRequester()))

	if len(local.Claims) != 2 {
		t.Fatalf("the commit card's claims: %+v", local.Claims)
	}

	for _, fact := range local.Claims {
		if fact.Claim != desktop.Asserted {
			t.Errorf("%s is marked %q", fact.Label, fact.Claim)
		}
	}

	remote := desktop.CardOf(gitRequest(false, remoteRequester()))

	for _, fact := range remote.Claims {
		if !strings.Contains(fact.Claim, "buildbox") {
			t.Errorf("%s does not name whose word it is: %q", fact.Label, fact.Claim)
		}
	}

	// Unchecked, everything parsed out of the object is one more claim.
	for _, fact := range remote.Facts {
		if fact.Label == "Author" && fact.Claim != desktop.Unchecked {
			t.Errorf("an unchecked author is marked %q", fact.Claim)
		}
	}

	for _, fact := range local.Facts {
		if fact.Claim != "" {
			t.Errorf("a checked commit's %s is marked %q", fact.Label, fact.Claim)
		}
	}

	generic := desktop.CardOf(cardFixtures()["generic"])

	for _, fact := range generic.Facts {
		if (fact.Label == "Purpose") != (fact.Claim != "") {
			t.Errorf("generic %s is marked %q", fact.Label, fact.Claim)
		}
	}

	// The origin a remote machine reports is its word too.
	for _, section := range remote.Info {
		for _, fact := range section.Facts {
			if fact.Label == "Started by" && fact.Claim == "" {
				t.Error("a remote process chain is not marked as a claim")
			}
		}
	}
}

func TestCardOfVerdicts(t *testing.T) {
	cases := map[string]struct {
		view bridge.RequestView
		ok   []bool
	}{
		"git verified":   {gitRequest(true, localRequester()), []bool{true}},
		"git unverified": {cardFixtures()["git-sign unverified"], []bool{false}},
		"ssh known, unbound": {
			cardFixtures()["ssh-auth"], []bool{true, false},
		},
		"opaque": {cardFixtures()["opaque-sign"], []bool{false}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			card := desktop.CardOf(tc.view)

			if len(card.Verdicts) != len(tc.ok) {
				t.Fatalf("verdicts: %+v", card.Verdicts)
			}

			for i, verdict := range card.Verdicts {
				if verdict.OK != tc.ok[i] || verdict.Text == "" {
					t.Errorf("verdict %d: %+v", i, verdict)
				}
			}
		})
	}

	unverified := desktop.CardOf(cardFixtures()["git-sign unverified"])
	if unverified.Verdicts[0].Detail != "the object does not match the payload" {
		t.Errorf("the verification error is not said: %+v", unverified.Verdicts[0])
	}
}

func TestCardOfPairingShowsBothFingerprints(t *testing.T) {
	card := desktop.CardOf(cardFixtures()["pairing"])

	pairing := card.Pairing
	if pairing == nil {
		t.Fatal("a pairing card has no pairing facts")
	}

	if pairing.Local.Fingerprint != localFingerprint {
		t.Errorf("this side's fingerprint: %q", pairing.Local.Fingerprint)
	}

	if pairing.Remote.Fingerprint != peerFingerprint {
		t.Errorf("the other side's fingerprint: %q", pairing.Remote.Fingerprint)
	}

	if pairing.Local.Name != "guppy" || pairing.Remote.Name != "buildbox" {
		t.Errorf("the names: %+v %+v", pairing.Local, pairing.Remote)
	}

	if pairing.Direction == "" || pairing.Chosen == "" || pairing.Intro == "" {
		t.Errorf("the pairing's sentences: %+v", pairing)
	}

	if pairing.Warning == "" || len(pairing.FailedAttempts) != 1 {
		t.Errorf("the failed attempt is not said: %+v", pairing)
	}

	if card.Answer.Approve != "Pair" || card.Answer.Deny != "Don’t pair" {
		t.Errorf("a pairing is answered %+v", card.Answer)
	}

	if !contains(infoValues(card)["Reachable at"], "[fd00::7]:4711") {
		t.Error("the addresses are not behind the (i)")
	}
}

func TestCardOfGenericFactsOnlyWithoutACardOfTheirOwn(t *testing.T) {
	generic := desktop.CardOf(cardFixtures()["generic"])

	if len(generic.Facts) != 2 {
		t.Errorf("the generic card's facts: %+v", generic.Facts)
	}

	// The details a kind with its own card is sent are drawn better by that
	// card, and are not drawn twice.
	view := cardFixtures()["ssh-auth"]
	view.Details = []bridge.DetailView{{Label: "Destination", Value: "github.com"}}

	for _, fact := range desktop.CardOf(view).Facts {
		if fact.Label == "Destination" {
			t.Error("the generic details were drawn under a card of its own")
		}
	}
}

func TestCardOfAnswerModel(t *testing.T) {
	view := cardFixtures()["ssh-auth"]
	view.Grant = &bridge.GrantOffer{Machine: "guppy", MaxSeconds: 7200}

	card := desktop.CardOf(view)

	if card.Answer.Approve != "Approve once" || card.Answer.Focus != desktop.FocusApprove {
		t.Errorf("an ordinary card: %+v", card.Answer)
	}

	if card.Answer.Grant == nil {
		t.Error("the grant offer is not carried to the answer")
	}

	view.GrantOnly = true
	card = desktop.CardOf(view)

	if card.Answer.Approve != "" {
		t.Errorf("a grant-only request has an Approve: %q", card.Answer.Approve)
	}

	if card.Answer.Focus != desktop.FocusDeny || card.Answer.Deny == "" {
		t.Errorf("a grant-only request: %+v", card.Answer)
	}
}

func TestCardOfTrustNote(t *testing.T) {
	view := gitRequest(true, remoteRequester())
	view.Grant = &bridge.GrantOffer{
		Machine:    "buildbox",
		MaxSeconds: 3600,
		Trust: &bridge.GrantTrust{
			Facts: []bridge.DetailView{
				{Label: "Repository", Value: "/srv/app", Asserted: true},
			},
			Note:   "This promise takes buildbox's word for the repository.",
			Detail: "A timed promise trusts the requester to keep telling the truth.",
		},
	}

	card := desktop.CardOf(view)

	if card.Trust == nil || card.Trust.Note == "" || card.Trust.DetailTitle == "" {
		t.Fatalf("the trust note: %+v", card.Trust)
	}

	if card.Trust.Facts[0].Claim == "" {
		t.Error("an asserted fact in the trust note is not marked")
	}
}

func TestDiffHelpers(t *testing.T) {
	if got := desktop.DiffSummary(&bridge.DiffView{FilesChanged: 1, Insertions: 2}); got != "1 file changed, +2 −0" {
		t.Errorf("summary: %q", got)
	}

	if got := desktop.FilePath(bridge.DiffFileView{OldPath: "a", NewPath: "b"}); got != "a → b" {
		t.Errorf("a rename: %q", got)
	}
}

// A commit in a synced project names it among the asker's claims, with the
// caution that the approver's copy is no second witness (decision BK).
func TestCardOfNamesTheSyncedProject(t *testing.T) {
	plain := desktop.CardOf(gitRequest(true, localRequester()))
	for _, note := range plain.Notes {
		if note == approval.SyncedProjectCaution {
			t.Error("a repository sync does not know carries the caution")
		}
	}

	view := gitRequest(false, remoteRequester())
	view.Git.Project = "ladulas, synced with lazlo and guppy"
	view.Git.ProjectCaution = approval.SyncedProjectCaution

	card := desktop.CardOf(view)

	var named bool

	for _, fact := range card.Claims {
		if fact.Label == "Project" && fact.Value == view.Git.Project && strings.Contains(fact.Claim, "buildbox") {
			named = true
		}
	}

	if !named {
		t.Errorf("the project is not among the asker's claims: %+v", card.Claims)
	}

	if !slices.Contains(card.Notes, approval.SyncedProjectCaution) {
		t.Errorf("the card does not carry the caution: %v", card.Notes)
	}
}

func TestCardOfBylineAndClaimTags(t *testing.T) {
	card := desktop.CardOf(gitRequest(false, remoteRequester()))

	var line string

	for _, run := range card.Byline {
		line += run.Text
	}

	if line != "from buildbox with the key work (hugo@guppy)" {
		t.Errorf("the byline is %q", line)
	}

	for _, fact := range card.Claims {
		if fact.Tag != "buildbox says" {
			t.Errorf("%s is tagged %q", fact.Label, fact.Tag)
		}
	}

	for _, fact := range card.Facts {
		if fact.Claim == desktop.Unchecked && fact.Tag != "unchecked" {
			t.Errorf("%s is tagged %q", fact.Label, fact.Tag)
		}
	}

	if card.Lead.ProgramTag != "buildbox says" || card.BodyTag != "unchecked" {
		t.Errorf("the lead and body are tagged %q and %q", card.Lead.ProgramTag, card.BodyTag)
	}
}
