package integration_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/auditdb"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// heldHandler is a person who looks at a card for as long as the test wants
// before answering: long enough for the card to be used for something else.
type heldHandler struct {
	shown   chan *approval.Request
	release chan *approval.Answer
}

func (h *heldHandler) ID() string { return "held" }

func (h *heldHandler) Decide(
	ctx context.Context, req *approval.Request,
) (*approval.Answer, error) {
	if req.Msg.GetKind() == ladulasv1.RequestKind_REQUEST_KIND_PAIRING {
		return nil, errNotOurs
	}

	h.shown <- req

	select {
	case answer := <-h.release:
		return answer, nil
	case <-ctx.Done():
		return nil, ctx.Err() //nolint:wrapcheck // the engine matches on it
	}
}

// An approver on another machine marks strict what a headless box's request
// hands over, and the mark is the headless box's: set in its store, at once,
// in its log, and with the request still waiting for an answer (decision BS).
func TestAnApproverMarksTheRequestersSecretStrict(t *testing.T) {
	cli := buildCLI(t)

	desktop := startPeerInstance(t, "desktop")
	headless := startPeerInstance(t, "headless")

	person := &heldHandler{
		shown:   make(chan *approval.Request, 1),
		release: make(chan *approval.Answer, 1),
	}
	defer desktop.app.RegisterApprover(person)()

	pairOverTheCommandLine(t, cli, desktop, headless)

	// The headless box holds the secret, so it resolves the file itself and
	// asks the desktop only to approve; an agent machine with nothing of its
	// own would hand the whole resolution to the desktop instead (decision
	// BE), and the request would be the desktop's own.
	if err := headless.app.Vault().PutSecret("prod/db", "s3cret"); err != nil {
		t.Fatalf("store a secret: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	control := localapi.NewClient(headless.control).Control()
	resolved := make(chan error, 1)

	go func() {
		_, err := control.ResolveEnv(ctx, connect.NewRequest(&ladulasv1.ResolveEnvRequest{
			EnvFile:     []byte("DB={{local://prod/db}}\n"),
			EnvFilePath: "/work/thing/ttrun.env",
			Timeout:     durationpb.New(40 * time.Second),
		}))
		resolved <- err
	}()

	var shown *approval.Request

	select {
	case shown = <-person.shown:
	case <-ctx.Done():
		t.Fatal("the desktop was never asked")
	}

	if refs, _, _ := approval.HandedRefs(shown.Msg); !slices.Equal(refs, []string{"local://prod/db"}) {
		t.Fatalf("the card hands over %v", refs)
	}

	if shown.Msg.GetRequester().GetInstanceId() != headless.fingerprint() {
		t.Fatalf("the request came from %v", shown.Msg.GetRequester())
	}

	node := desktop.app.Peer()

	marked, err := node.MakeRemoteStrict(ctx, headless.fingerprint(),
		shown.Msg.GetRequestId(), []string{"local://prod/"})
	if err != nil {
		t.Fatalf("make strict: %v", err)
	}

	if !slices.Equal(marked, []string{"local://prod/"}) {
		t.Errorf("marked %v", marked)
	}

	if marks := headless.app.Vault().StrictMarks(); !slices.Contains(marks.Folders, "prod/") {
		t.Errorf("the headless box's marks: %+v", marks)
	}

	if marks := desktop.app.Vault().StrictMarks(); len(marks.Folders)+len(marks.Names) != 0 {
		t.Errorf("the mark landed on the approver: %+v", marks)
	}

	// Something the request does not hand over is refused.
	if _, err := node.MakeRemoteStrict(ctx, headless.fingerprint(),
		shown.Msg.GetRequestId(), []string{"local://elsewhere/"}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("an unrelated mark was answered %v", err)
	}

	// Marking answered nothing: the resolution is still waiting for a person.
	select {
	case err := <-resolved:
		t.Fatalf("marking settled the request: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	person.release <- &approval.Answer{Decision: ladulasv1.Decision_DECISION_DENY, Reason: "not now"}

	select {
	case err := <-resolved:
		// Refused, one way or another: what matters is that the answer
		// settled it, and the mark did not.
		t.Logf("the resolution ended with %v", err)
	case <-ctx.Done():
		t.Fatal("the request was never settled")
	}

	if !auditMentions(t, headless, "marked strict from a card on desktop: prod/") {
		t.Error("the headless box's log does not record the mark")
	}
}

func auditMentions(t *testing.T, inst *peerInstance, detail string) bool {
	t.Helper()

	entries, err := auditdb.Read(inst.audit, 0)
	if err != nil {
		t.Fatalf("read %s: %v", inst.audit, err)
	}

	return slices.ContainsFunc(entries, func(entry *ladulasv1.AuditEntry) bool {
		return entry.GetEvent() == ladulasv1.AuditEvent_AUDIT_EVENT_LIFECYCLE &&
			strings.Contains(entry.GetDetail(), detail)
	})
}
