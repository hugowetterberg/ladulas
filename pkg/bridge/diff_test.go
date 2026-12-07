package bridge_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	"github.com/hugowetterberg/ladulas/pkg/gitctx"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/sshsig"
)

// The deferred diff fetch, as the viewer meets it (§5).

const parentCommit = "937fa9137d03e1ca64111b86264e78dc907127e7"

// diffFixture is a session with a diff fetch behind it.
type diffFixture struct {
	*fixture

	fetched  []string
	diff     *ladulasv1.GitDiff
	fetchErr error
}

func newDiffFixture(t *testing.T) *diffFixture {
	t.Helper()

	host := &presenter{}

	out := &diffFixture{}

	session := bridge.NewSession(bridge.Options{
		Name:        "workstation",
		Fingerprint: "SHA256:instance",
		Presenter:   host,
		FetchDiff: func(
			_ context.Context, _ *approval.Request, path string,
		) (*ladulasv1.GitDiff, error) {
			out.fetched = append(out.fetched, path)

			if out.fetchErr != nil {
				return nil, out.fetchErr
			}

			return out.diff, nil
		},
	})

	server := httptest.NewServer(session.Handler())
	t.Cleanup(server.Close)

	out.fixture = &fixture{session: session, presenter: host, server: server}

	return out
}

func (f *diffFixture) post(t *testing.T, path, body string) (int, []byte) {
	t.Helper()

	resp, err := f.server.Client().Post(
		f.server.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post %s: %v", path, err)
	}

	defer func() {
		_ = resp.Body.Close()
	}()

	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return resp.StatusCode, out
}

// remoteGitRequest is a commit signature as it arrives from a paired peer.
func remoteGitRequest(t *testing.T, id, parent string) *approval.Request {
	t.Helper()

	object := "tree e95bc8444bcd06692c882451e807e45dfe27b5ba\n" +
		"parent " + parent + "\n" +
		"author A U Thor <author@example.test> 1786209283 +0200\n" +
		"committer A U Thor <author@example.test> 1786209283 +0200\n" +
		"\n" +
		"tighten the socket permissions\n"

	digest, err := sshsig.Hash(sshsig.HashSHA512, []byte(object))
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	msg := &ladulasv1.ApprovalRequest{
		RequestId: id,
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_GIT_SIGN,
		Key:       &ladulasv1.KeyRef{Label: "work", Fingerprint: "SHA256:workkey"},
		Requester: &ladulasv1.RequesterInfo{
			InstanceId: "SHA256:headless",
			Name:       "headless",
			Headless:   true,
		},
		Operation: &ladulasv1.ApprovalRequest_Sshsig{
			Sshsig: &ladulasv1.SshsigRequest{
				Namespace:     "git",
				HashAlgorithm: sshsig.HashSHA512,
				MessageDigest: digest,
				GitContext: &ladulasv1.GitContext{
					RepositoryPath: "/srv/build/ladulas",
					Branch:         "main",
					Object:         []byte(object),
					Diff: &ladulasv1.GitDiff{
						FilesChanged:   3,
						Truncated:      true,
						TruncationNote: "2 more files are not shown",
						Files: []*ladulasv1.GitDiffFile{{
							NewPath: "agent/server.go", Status: "modified",
						}},
					},
				},
			},
		},
	}

	if problem := gitctx.VerifyRequest(msg); problem != "" {
		t.Fatalf("the fixture does not verify: %s", problem)
	}

	return &approval.Request{
		Msg:    msg,
		Prompt: approval.RenderPrompt(msg),
	}
}

// TestTheRestOfADiffCanBeFetched is M2's deferred fetch-back (§5): the caps are
// a display decision, not a limit on what an approver may see.
func TestTheRestOfADiffCanBeFetched(t *testing.T) {
	f := newDiffFixture(t)
	f.diff = &ladulasv1.GitDiff{FilesChanged: 3, Insertions: 40, Deletions: 12}

	req := remoteGitRequest(t, "req-diff", parentCommit)
	answers := f.decide(t, req)

	status, body := f.post(t, "/api/v1/requests/req-diff/diff", `{"path":""}`)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}

	var view bridge.DiffView

	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("decode: %v\n%s", err, body)
	}

	if view.FilesChanged != 3 || view.Insertions != 40 {
		t.Errorf("the fetched diff is %+v", view)
	}

	if len(f.fetched) != 1 || f.fetched[0] != "" {
		t.Errorf("the host was asked for %v", f.fetched)
	}

	f.session.Deny("req-diff", "done")
	<-answers

	// A request that is no longer waiting cannot be asked about, which is the
	// same bound the peer side enforces.
	status, _ = f.post(t, "/api/v1/requests/req-diff/diff", `{"path":""}`)
	if status != http.StatusNotFound {
		t.Errorf("a settled request answered a diff fetch with %d", status)
	}
}
