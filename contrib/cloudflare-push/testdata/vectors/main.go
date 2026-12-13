// Command vectors writes the relay calls the Worker's tests verify: signed by
// pkg/identity, the code every requester and phone signs with, so that the
// TypeScript verifier is checked against the Go signer rather than against
// itself.
//
// Run from the repository root:
//
//	go run ./contrib/cloudflare-push/testdata/vectors > contrib/cloudflare-push/test/vectors.json
//
// The keys are generated afresh each run, so the file changes every time it
// is written; nothing depends on its exact bytes.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/identity"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// issuedAt is fixed so that a test can stand its clock beside it.
var issuedAt = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

type vector struct {
	Name string `json:"name"`
	// Valid says whether identity.VerifyRelayCall accepts it.
	Valid bool `json:"valid"`
	// Signed is the SignedRelayCall in protobuf binary.
	Signed []byte `json:"signed"`
}

type file struct {
	IssuedAt time.Time `json:"issuedAt"`
	Vectors  []vector  `json:"vectors"`
}

func main() {
	err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	desktop, _, err := identity.Generate("desktop")
	if err != nil {
		return fmt.Errorf("generate the ed25519 identity: %w", err)
	}

	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate the P-256 key: %w", err)
	}

	phone, err := identity.FromSigner("phone", p256)
	if err != nil {
		return fmt.Errorf("make the P-256 identity: %w", err)
	}

	other, _, err := identity.Generate("other")
	if err != nil {
		return fmt.Errorf("generate the second ed25519 identity: %w", err)
	}

	register := func(instance, token string) *ladulasv1.RelayCall {
		return &ladulasv1.RelayCall{
			IssuedAt:   timestamppb.New(issuedAt),
			Nonce:      "nonce-" + instance,
			InstanceId: instance,
			Operation: &ladulasv1.RelayCall_Register{Register: &ladulasv1.DeviceRegistration{
				Platform:    ladulasv1.PushPlatform_PUSH_PLATFORM_APNS,
				DeviceToken: token,
			}},
		}
	}

	wake := func(instance string, style ladulasv1.WakeStyle) *ladulasv1.RelayCall {
		return &ladulasv1.RelayCall{
			IssuedAt:   timestamppb.New(issuedAt),
			Nonce:      "wake-" + instance,
			InstanceId: instance,
			Operation: &ladulasv1.RelayCall_Wake{Wake: &ladulasv1.Wake{
				Style:   style,
				Subject: ladulasv1.WakeSubject_WAKE_SUBJECT_APPROVAL,
			}},
		}
	}

	var out file

	out.IssuedAt = issuedAt

	add := func(name string, id *identity.Identity, call *ladulasv1.RelayCall,
		tamper func(*ladulasv1.SignedRelayCall),
	) error {
		signed, err := id.SignRelayCall(call)
		if err != nil {
			return fmt.Errorf("sign %s: %w", name, err)
		}

		if tamper != nil {
			tamper(signed)
		}

		_, _, verr := identity.VerifyRelayCall(signed)

		body, err := proto.Marshal(signed)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", name, err)
		}

		out.Vectors = append(out.Vectors, vector{Name: name, Valid: verr == nil, Signed: body})

		return nil
	}

	steps := []struct {
		name   string
		id     *identity.Identity
		call   *ladulasv1.RelayCall
		tamper func(*ladulasv1.SignedRelayCall)
	}{
		{"phone-register", phone, register("phone-1", "token-1"), nil},
		{"phone-register-new-token", phone, register("phone-1", "token-2"), nil},
		{"phone-register-fcm", phone, func() *ladulasv1.RelayCall {
			call := register("phone-fcm", "token-f")
			call.GetRegister().Platform = ladulasv1.PushPlatform_PUSH_PLATFORM_FCM

			return call
		}(), nil},
		{"other-claims-phone", other, register("phone-1", "token-evil"), nil},
		{"desktop-register", desktop, register("desktop-1", "token-d"), nil},
		{"desktop-wake-phone", desktop, wake("phone-1", ladulasv1.WakeStyle_WAKE_STYLE_ALERT), nil},
		{"desktop-wake-phone-silent", desktop, wake("phone-1", ladulasv1.WakeStyle_WAKE_STYLE_SILENT), nil},
		{"phone-wake-unknown", phone, wake("nobody", ladulasv1.WakeStyle_WAKE_STYLE_ALERT), nil},
		{"tampered-call", desktop, wake("phone-1", ladulasv1.WakeStyle_WAKE_STYLE_ALERT),
			func(s *ladulasv1.SignedRelayCall) {
				s.Call[len(s.Call)-1] ^= 1
			}},
		{"tampered-signature-p256", phone, register("phone-1", "token-1"),
			func(s *ladulasv1.SignedRelayCall) {
				s.Signature[len(s.Signature)-1] ^= 1
			}},
		{"key-swapped", desktop, wake("phone-1", ladulasv1.WakeStyle_WAKE_STYLE_ALERT),
			func(s *ladulasv1.SignedRelayCall) {
				s.PublicKey = other.PublicKey().Marshal()
			}},
	}

	for _, s := range steps {
		err := add(s.name, s.id, s.call, s.tamper)
		if err != nil {
			return err
		}
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")

	err = enc.Encode(out)
	if err != nil {
		return fmt.Errorf("write the vectors: %w", err)
	}

	return nil
}
