package bridge

import (
	"testing"
	"time"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TestAGrantNamesWhoItIsFor: a kept promise names the instance its scope
// was made for, a handed-over one its delegate, and both say when they were
// made so that a surface can draw how much is left.
func TestAGrantNamesWhoItIsFor(t *testing.T) {
	made := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)

	kept := grantSummary(&ladulasv1.Grant{
		GrantId:   "g-kept",
		CreatedAt: timestamppb.New(made),
		ExpiresAt: timestamppb.New(made.Add(time.Hour)),
		Scope:     &ladulasv1.GrantScope{RequesterInstanceId: "SHA256:guppy"},
	})

	if kept.RequesterFingerprint != "SHA256:guppy" {
		t.Errorf("a kept grant is for %q", kept.RequesterFingerprint)
	}

	if kept.CreatedAt != "2026-12-14T16:00:00Z" {
		t.Errorf("a kept grant was made at %q", kept.CreatedAt)
	}

	handed := grantSummary(&ladulasv1.Grant{
		GrantId:             "g-handed",
		ExpiresAt:           timestamppb.New(made.Add(time.Hour)),
		Scope:               &ladulasv1.GrantScope{RequesterInstanceId: "SHA256:guppy"},
		Delegated:           true,
		DelegateFingerprint: "SHA256:lazlo",
		DelegateName:        "lazlo",
	})

	if handed.RequesterFingerprint != "SHA256:lazlo" {
		t.Errorf("a handed-over grant is for %q", handed.RequesterFingerprint)
	}

	if handed.CreatedAt != "" {
		t.Errorf("a grant with no creation time says %q", handed.CreatedAt)
	}
}
