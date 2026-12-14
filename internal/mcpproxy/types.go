package mcpproxy

import (
	"encoding/json"
	"time"
)

// The types the shim and the broker share. In docat they lived in its wire
// protocol package and its CPC package; here the wire is protobuf
// (BrokerService.MCPSession), and these are the Go shapes on either side of
// it.

// Stream is the header a proxied session is opened with: which server, and
// the client's recorded handshake when the session is a re-homing.
type Stream struct {
	// Server is the published server name.
	Server string `json:"server"`
	// InitializeParams is the client's recorded initialize params. The shim
	// records them so that a re-homed session can be replayed to a fresh
	// server, and sends them here so the broker needs no separate handshake.
	InitializeParams json.RawMessage `json:"initialize_params,omitempty"`
	// Initialized is whether the client sent notifications/initialized,
	// which is replayed to a fresh server after the initialize params.
	Initialized bool `json:"initialized,omitempty"`
}

// DecisionSource says what decided a request, in the words docat put in a
// JSON-RPC error's data member. The strings are kept so that an agent that
// learned to read docat's errors reads these the same way.
type DecisionSource string

// The decision sources.
const (
	// SourceHuman is a person's answer.
	SourceHuman DecisionSource = "human"
	// SourceRule is a matching allow or deny rule, named by RuleID.
	SourceRule DecisionSource = "rule"
	// SourceRefused is a request outside the published set.
	SourceRefused DecisionSource = "refused"
	// SourceTimeout is a request that waited out its timeout.
	SourceTimeout DecisionSource = "timeout"
	// SourceCancelled is a request whose session went away.
	SourceCancelled DecisionSource = "cancelled"
	// SourceNoApprover is a request that reached nobody who could decide.
	SourceNoApprover DecisionSource = "no_approver"
)

// Decision is the answer to one request, as the JSON-RPC error that refuses
// it carries it.
type Decision struct {
	// RequestID is the approval request's id.
	RequestID string `json:"request_id"`
	// Allowed is whether the work may proceed.
	Allowed bool `json:"allowed"`
	// Source is why. It is always set.
	Source DecisionSource `json:"source"`
	// RuleID names the rule, when Source is SourceRule.
	RuleID string `json:"rule_id,omitempty"`
	// Words is a person's reason, a rule's reason, or the refusal's cause.
	Words string `json:"words,omitempty"`
}

// Allow returns an allowing decision from source.
func Allow(requestID string, source DecisionSource) Decision {
	return Decision{RequestID: requestID, Allowed: true, Source: source}
}

// Deny returns a denying decision from source, with optional words.
func Deny(requestID string, source DecisionSource, words string) Decision {
	return Decision{RequestID: requestID, Source: source, Words: words}
}

// Reason is the decision rendered for a JSON-RPC error message. The typed
// Source is what code should branch on.
func (d Decision) Reason() string {
	base := map[DecisionSource]string{
		SourceHuman:      "the operator declined",
		SourceRule:       "a rule decided",
		SourceRefused:    "outside the published set",
		SourceTimeout:    "no decision within the request timeout",
		SourceCancelled:  "the session or the operator went away",
		SourceNoApprover: "nobody was there to decide",
	}[d.Source]

	if d.Allowed {
		base = "approved"
	}

	switch {
	case d.Words != "" && d.RuleID != "":
		return base + " (" + d.RuleID + "): " + d.Words
	case d.Words != "":
		return base + ": " + d.Words
	case d.RuleID != "":
		return base + " (" + d.RuleID + ")"
	case base == "":
		return string(d.Source)
	default:
		return base
	}
}

// ErrorData is what a denied decision puts in a JSON-RPC error's data
// member, so the client can tell the sources apart.
type ErrorData struct {
	Source DecisionSource `json:"source"`
	RuleID string         `json:"rule_id,omitempty"`
	Words  string         `json:"words,omitempty"`
}

// ErrorData renders the decision for a JSON-RPC error's data member.
func (d Decision) ErrorData() ErrorData {
	return ErrorData{Source: d.Source, RuleID: d.RuleID, Words: d.Words}
}

// ServerHandshake is what the shim caches per server: enough to answer the
// handshake while no executing machine can be reached.
type ServerHandshake struct {
	// Initialize is the last initialize result the server returned.
	Initialize json.RawMessage `json:"initialize,omitempty"`
	// Tools is the last tools/list result the server returned. When a
	// fresh server's tools/list differs from it, the shim sends
	// notifications/tools/list_changed so the client refreshes.
	Tools json.RawMessage `json:"tools,omitempty"`
	// UpdatedAt is when the cache was last written.
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// HandshakeFileContent is the handshake cache file, keyed by server name.
type HandshakeFileContent struct {
	Servers map[string]ServerHandshake `json:"servers"`
}

// RefusedError is a broker's own no to opening a session — most often a
// server it does not publish — as opposed to no broker being reachable. The
// shim backs off before asking again, since the answer will not change until
// somebody changes the configuration.
type RefusedError struct {
	// By names the machine that refused.
	By     string
	Reason string
	// Sealed says the machine that would decide is sealed, which nothing
	// changes until somebody unlocks it: the shim answers waiting calls
	// with the reason at once.
	Sealed bool
}

// Error implements error.
func (e *RefusedError) Error() string {
	return e.By + ": " + e.Reason
}
