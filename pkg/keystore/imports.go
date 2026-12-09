package keystore

import (
	"bytes"
	"slices"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// The first-unlock import's records and the broker's OAuth tokens (decision
// BD).

// CredentialImport returns the record of the import from source, or nil when
// it has not run.
func (v *Vault) CredentialImport(source string) *storepb.CredentialImport {
	v.mu.RLock()
	defer v.mu.RUnlock()

	for _, rec := range v.doc.GetCredentialImports() {
		if rec.GetSource() == source {
			return proto.CloneOf(rec)
		}
	}

	return nil
}

// CredentialImports returns every import record.
func (v *Vault) CredentialImports() []*storepb.CredentialImport {
	v.mu.RLock()
	defer v.mu.RUnlock()

	out := make([]*storepb.CredentialImport, 0, len(v.doc.GetCredentialImports()))
	for _, rec := range v.doc.GetCredentialImports() {
		out = append(out, proto.CloneOf(rec))
	}

	return out
}

// RecordCredentialImport keeps rec, replacing an earlier record for the same
// source.
func (v *Vault) RecordCredentialImport(rec *storepb.CredentialImport) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	rec = proto.CloneOf(rec)
	if rec.At == nil {
		rec.At = timestamppb.Now()
	}

	v.doc.CredentialImports = slices.DeleteFunc(v.doc.CredentialImports,
		func(old *storepb.CredentialImport) bool {
			return old.GetSource() == rec.GetSource()
		})
	v.doc.CredentialImports = append(v.doc.CredentialImports, rec)

	return v.save()
}

// BrokerToken returns the OAuth token kept for a remote MCP server.
func (v *Vault) BrokerToken(server string) ([]byte, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	for _, tok := range v.doc.GetBrokerTokens() {
		if tok.GetServer() == server {
			return bytes.Clone(tok.GetTokenJson()), true
		}
	}

	return nil, false
}

// PutBrokerToken keeps a remote MCP server's OAuth token, replacing the one
// before it. Without overwrite a server that already has one keeps it, and
// the answer says whether anything was written.
func (v *Vault) PutBrokerToken(server string, token []byte, overwrite bool) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	for _, tok := range v.doc.GetBrokerTokens() {
		if tok.GetServer() != server {
			continue
		}

		if !overwrite {
			return false, nil
		}

		tok.TokenJson = bytes.Clone(token)
		tok.UpdatedAt = timestamppb.Now()

		return true, v.save()
	}

	v.doc.BrokerTokens = append(v.doc.BrokerTokens, &storepb.BrokerToken{
		Server:    server,
		TokenJson: bytes.Clone(token),
		UpdatedAt: timestamppb.Now(),
	})

	return true, v.save()
}

// ExecutingHolder is the trusted machine pinned to execute for this one
// (decision BE), by fingerprint; empty lets presence choose.
func (v *Vault) ExecutingHolder() string {
	v.mu.RLock()
	defer v.mu.RUnlock()

	return v.doc.GetExecutingHolder()
}

// SetExecutingHolder pins the executing machine, or with "" unpins it.
func (v *Vault) SetExecutingHolder(fingerprint string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.doc.GetExecutingHolder() == fingerprint {
		return nil
	}

	v.doc.ExecutingHolder = fingerprint

	return v.save()
}
