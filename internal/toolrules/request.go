package toolrules

import (
	"encoding/json"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Kind is which sort of request a rule is about.
type Kind string

// The kinds a rule can name.
const (
	// KindMCP is a JSON-RPC call through a published MCP server.
	KindMCP Kind = "mcp"
	// KindRun is a published command run.
	KindRun Kind = "run"
	// KindSecrets is an env file's secret references being resolved for
	// an agent's command.
	KindSecrets Kind = "secrets"
)

// Request is a tool-use or secret-resolution request as rules see it.
//
// Its JSON is docat's request JSON, field for field, because a where
// condition addresses the request's own JSON: `arguments.operation`,
// `method` and `argv.0` have to mean in a Ladulås rule what they mean in a
// docat rules.json, or one file could not be read as the other.
type Request struct {
	// ID is the approval request's id.
	ID      string `json:"id,omitempty"`
	Machine string `json:"cpc,omitempty"`
	Session string `json:"session,omitempty"`
	Kind    Kind   `json:"kind"`

	Server  string `json:"server,omitempty"`
	Command string `json:"command,omitempty"`

	Method    string          `json:"method,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`

	Argv []string `json:"argv,omitempty"`
	Cwd  string   `json:"cwd,omitempty"`

	EnvFile string      `json:"envfile,omitempty"`
	Refs    []string    `json:"refs,omitempty"`
	Vars    []SecretVar `json:"vars,omitempty"`

	// Handed are the secret references a tool use's approval hands over:
	// those in the published command's env, or in the MCP server's env and
	// headers for a session opening (decision BQ). ladulasd fills them from
	// its own configuration. They take no part in matching; they are read
	// only to keep a strict secret from being handed over by a rule
	// (decision BP).
	Handed []string `json:"handed,omitempty"`

	// VaultAddr is the Vault address the daemon says the vault://
	// references resolve against, for the strict check alone (decision
	// BP): no rule matches on it.
	VaultAddr string `json:"-"`
}

// SecretVar is one variable of an env file: its name and the references its
// value is built from.
type SecretVar struct {
	Name string   `json:"name"`
	Refs []string `json:"refs,omitempty"`
}

// FromApproval reads a tool-use or secret-resolution request out of an
// approval request. It reports false for every other kind, which no tool
// rule may reach.
func FromApproval(msg *ladulasv1.ApprovalRequest) (Request, bool) {
	switch {
	case msg.GetToolUse() != nil &&
		msg.GetKind() == ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE:
		tool := msg.GetToolUse()

		req := Request{
			ID:      msg.GetRequestId(),
			Machine: tool.GetAgent().GetMachine(),
			Session: tool.GetAgent().GetSession(),
			Kind:    KindRun,
			Server:  tool.GetServer(),
			Command: tool.GetCommand(),
			Method:  tool.GetMethod(),
			Tool:    tool.GetTool(),
			Argv:    tool.GetArgv(),
			Cwd:     tool.GetCwd(),

			VaultAddr: tool.GetVaultAddr(),
		}

		if tool.GetServer() != "" {
			req.Kind = KindMCP
		}

		// Arguments that are not a JSON value are carried as nothing
		// rather than as a string, so that a where condition on them
		// fails to resolve instead of matching text that was never an
		// argument.
		if args := tool.GetArgumentsJson(); args != "" && json.Valid([]byte(args)) {
			req.Arguments = json.RawMessage(args)
		}

		for _, v := range append(tool.GetSecrets(), tool.GetSecretHeaders()...) {
			req.Handed = append(req.Handed, v.GetRefs()...)
		}

		return req, true
	case msg.GetSecretResolution() != nil &&
		msg.GetKind() == ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION:
		res := msg.GetSecretResolution()

		req := Request{
			ID:      msg.GetRequestId(),
			Machine: res.GetAgent().GetMachine(),
			Session: res.GetAgent().GetSession(),
			Kind:    KindSecrets,
			Command: res.GetCommand(),
			Argv:    res.GetArgv(),
			Cwd:     res.GetCwd(),
			EnvFile: res.GetEnvFile(),
			Refs:    res.GetRefs(),

			VaultAddr: res.GetVaultAddr(),
		}

		for _, v := range res.GetVariables() {
			req.Vars = append(req.Vars, SecretVar{Name: v.GetName(), Refs: v.GetRefs()})
		}

		return req, true
	}

	return Request{}, false
}
