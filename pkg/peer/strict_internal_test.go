package peer

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// vaultMarker is the daemon's marker with nothing around it: the store's own
// MarkStrict, which is all a remote approver's word ever reaches.
type vaultMarker struct {
	vault *keystore.Vault
	by    []string
}

func (m *vaultMarker) MarkStrict(offer keystore.StrictOffer, by string) error {
	m.by = append(m.by, by)

	if offer.Addr != "" {
		return m.vault.MarkVaultStrict(offer.Addr, offer.Target) //nolint:wrapcheck // a test double
	}

	return m.vault.MarkStrict(offer.Target) //nolint:wrapcheck // a test double
}

const strictTestVault = "https://vault.example"

func secretRequest() *ladulasv1.ApprovalRequest {
	return &ladulasv1.ApprovalRequest{
		Kind:    ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Timeout: durationpb.New(30 * time.Second),
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{
			SecretResolution: &ladulasv1.SecretResolutionRequest{
				EnvFile: "/home/someone/project/ttrun.env",
				Command: "deploy",
				Refs: []string{
					"local://prod/db", "local://strict/x", "vault://secret/prod/db.password",
				},
				StrictRefs: []string{"local://strict/x"},
				VaultAddr:  strictTestVault,
			},
		},
	}
}

// A phone looking at one of this instance's secret resolutions marks what it
// hands over strict, here, at this instance's own Vault address; and the
// request goes on waiting for an answer (decision BS).
func TestAPhoneMakesWhatARequestHandsOverStrict(t *testing.T) {
	phone := newPhone(t, "phone")
	other := newPhone(t, "other phone")
	requester := newInstance(t, "builder")

	scanQR(t, requester, phone)
	scanQR(t, requester, other)
	requester.drop()

	marker := &vaultMarker{vault: requester.vault}
	requester.node.strict = marker

	if err := requester.vault.MarkStrict("strict/x"); err != nil {
		t.Fatalf("mark: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	msg := secretRequest()
	decided := make(chan *ladulasv1.ApprovalResponse, 1)

	go func() {
		resp, _ := requester.engine.Submit(ctx, msg)
		decided <- resp
	}()

	defer func() {
		cancel()
		<-decided
	}()

	pending := waitForParked(t, requester, phone.identity.Fingerprint())
	waitForParked(t, requester, other.identity.Fingerprint())

	id := pending[0].GetRequestId()
	fingerprint := requester.identity.Fingerprint()

	marked, err := phone.node.MakeRemoteStrict(ctx, fingerprint, id,
		[]string{"local://prod/db", "vault://secret/prod/"})
	if err != nil {
		t.Fatalf("make strict: %v", err)
	}

	if want := []string{"local://prod/db", "vault://secret/prod/"}; !slices.Equal(marked, want) {
		t.Errorf("marked %v, want %v", marked, want)
	}

	marks := requester.vault.StrictMarks()
	if !slices.Contains(marks.Names, "prod/db") {
		t.Errorf("the secret was not marked: %+v", marks)
	}

	if !slices.Contains(marks.Vault, keystore.VaultMark{Addr: strictTestVault, Path: "secret/prod/"}) {
		t.Errorf("the Vault folder was not marked at the request's address: %+v", marks.Vault)
	}

	if !slices.Equal(marker.by, []string{"phone", "phone"}) {
		t.Errorf("marked on the word of %v", marker.by)
	}

	// The fan-out showed the request to both phones, and either may mark:
	// the second one's view of it is not taken away by the first's.
	if _, err := other.node.MakeRemoteStrict(ctx, fingerprint, id,
		[]string{"local://prod/"}); err != nil {
		t.Errorf("the other phone could not mark: %v", err)
	}

	// Marking answered nothing.
	select {
	case resp := <-decided:
		t.Fatalf("marking decided the request: %s", resp.GetDecision())
	default:
	}

	if len(requester.node.pendingApprovals(phone.identity.Fingerprint(), true)) == 0 {
		t.Error("the request stopped waiting for the phone")
	}
}

// What a request does not offer is refused, whole: a reference it does not
// hand over, a mark already in force — there is nothing to say "lift" with,
// and naming a strict one is not a way to touch it — and any request that is
// not out to the caller at that moment.
func TestAPhoneCannotMarkWhatARequestDoesNotOffer(t *testing.T) {
	phone := newPhone(t, "phone")
	requester := newInstance(t, "builder")

	scanQR(t, requester, phone)
	requester.drop()

	marker := &vaultMarker{vault: requester.vault}
	requester.node.strict = marker

	if err := requester.vault.MarkStrict("strict/x"); err != nil {
		t.Fatalf("mark: %v", err)
	}

	before := requester.vault.StrictMarks()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	done := make(chan struct{})

	go func() {
		defer close(done)

		_, _ = requester.engine.Submit(ctx, secretRequest())
	}()

	// The request is withdrawn before the instance goes, so that its audit
	// entry is not written to a log already closed.
	defer func() {
		cancel()
		<-done
	}()

	id := waitForParked(t, requester, phone.identity.Fingerprint())[0].GetRequestId()
	fingerprint := requester.identity.Fingerprint()

	refused := []struct {
		name  string
		id    string
		marks []string
		code  connect.Code
	}{
		{"a reference it does not hand over", id, []string{"local://other/secret"}, connect.CodePermissionDenied},
		{"one good mark beside a bad one", id, []string{"local://prod/db", "local://other/"}, connect.CodePermissionDenied},
		{"a mark already in force", id, []string{"local://strict/x"}, connect.CodePermissionDenied},
		{"a Vault path at another address", id, []string{"vault://secret/other/db"}, connect.CodePermissionDenied},
		{"a request it does not have out", "req-nobody", []string{"local://prod/db"}, connect.CodeNotFound},
	}

	for _, tc := range refused {
		_, err := phone.node.MakeRemoteStrict(ctx, fingerprint, tc.id, tc.marks)
		if connect.CodeOf(err) != tc.code {
			t.Errorf("%s: %v, want %s", tc.name, err, tc.code)
		}
	}

	if after := requester.vault.StrictMarks(); !slices.Equal(after.Names, before.Names) ||
		!slices.Equal(after.Folders, before.Folders) || len(after.Vault) != len(before.Vault) {
		t.Errorf("the marks changed from %+v to %+v", before, after)
	}

	if len(marker.by) != 0 {
		t.Errorf("the store was asked to mark %d times", len(marker.by))
	}

	// A peer that does not approve for this instance is refused before it
	// learns anything about the request.
	_, err := requester.store.SetPeerDirections(
		phone.identity.Fingerprint(), trust.Directions{MayApprove: false, MayRequest: true})
	if err != nil {
		t.Fatalf("set directions: %v", err)
	}

	_, err = phone.node.MakeRemoteStrict(ctx, fingerprint, id, []string{"local://prod/db"})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a peer that does not approve was answered %v", err)
	}

	if len(marker.by) != 0 {
		t.Error("a peer that does not approve marked something")
	}
}
