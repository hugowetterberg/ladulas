package replica_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/peer"
	"github.com/hugowetterberg/ladulas/pkg/replica"
)

// A replica holding a project in full asks for a bulk stream, and when the
// only path is relayed it asks again without bulk, at its include patterns
// (decision BL); one with nothing in full never asks for bulk.
func TestSyncFallsBackFromARelayedOnlyPath(t *testing.T) {
	t.Parallel()

	r, err := replica.Open(t.Context(), replica.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = r.Close() })

	errStop := errors.New("no source here")

	var asked []bool

	call := func(
		_ context.Context, bulk bool,
		_ func(ctx context.Context, client *http.Client, baseURL string) error,
	) error {
		asked = append(asked, bulk)

		if bulk {
			return fmt.Errorf("dial: %w", peer.ErrRelayedOnly)
		}

		return errStop
	}

	if err := r.Sync(t.Context(), call); !errors.Is(err, errStop) {
		t.Fatalf("sync with nothing in full: %v", err)
	}

	if !slices.Equal(asked, []bool{false}) {
		t.Fatalf("nothing in full asked for bulk: %v", asked)
	}

	asked = nil

	if err := r.SetFull(t.Context(), "folder", "proj", true); err != nil {
		t.Fatal(err)
	}

	if err := r.Sync(t.Context(), call); !errors.Is(err, errStop) {
		t.Fatalf("sync with a project in full: %v", err)
	}

	if !slices.Equal(asked, []bool{true, false}) {
		t.Fatalf("a project in full over a relayed-only path asked %v, want bulk then not", asked)
	}
}
