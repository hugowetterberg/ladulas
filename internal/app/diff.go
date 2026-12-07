package app

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/gitctx"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// FetchDiff gets the rest of a diff the caps cut short (§5).
//
// Where it comes from depends on where the repository is. A request that
// started on this machine is re-read from the working copy directly; one that
// arrived from a peer is asked of that peer, which is the machine that has the
// repository — and which will only answer about a request it currently has out
// to us.
func (a *App) FetchDiff(
	ctx context.Context, req *approval.Request, name string,
) (*ladulasv1.GitDiff, error) {
	git := req.Msg.GetSshsig().GetGitContext()
	if git == nil {
		return nil, errors.New("this request carries no commit to diff")
	}

	requester := req.Msg.GetRequester()

	if !requester.GetLocal() {
		if a.Peer() == nil {
			return nil, errors.New(
				"peering is switched off here, so the requester cannot be asked")
		}

		return a.Peer().FetchRemoteDiff(ctx,
			requester.GetInstanceId(), req.Msg.GetRequestId(), name)
	}

	if git.GetRepositoryPath() == "" {
		return nil, errors.New("this request does not say which repository it is in")
	}

	var paths []string

	if name != "" {
		if err := checkRelative(name); err != nil {
			return nil, err
		}

		paths = []string{name}
	}

	return gitctx.CollectDiff(ctx, git.GetObject(), gitctx.Options{
		Dir:   git.GetRepositoryPath(),
		Paths: paths,
	}), nil
}

// checkRelative refuses a path that is not a plain one inside the repository.
// It becomes an argument to git, after a `--`, so this is the cheap half of
// the rail rather than all of it: git will not read outside the work tree
// either.
func checkRelative(name string) error {
	if path.IsAbs(name) || filepath.IsAbs(name) || strings.ContainsRune(name, 0) {
		return fmt.Errorf("%q is not a path inside the repository", name)
	}

	cleaned := path.Clean(name)
	if cleaned != name || cleaned == "." || cleaned == ".." ||
		strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("%q is not a path inside the repository", name)
	}

	return nil
}
