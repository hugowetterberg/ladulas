// Package mcpproxy proxies an MCP session from an agent to a published server
// on the machine that runs it (decision BG): the stdio shim, the JSON-RPC
// inspection, the handshake cache and the re-homing. It came from docat's
// package of the same name.
//
// `ladulas mcp serve grafana` is a stdio MCP server as far as Claude is
// concerned. Internally it owns the client-facing session and forwards
// JSON-RPC through the local broker to whichever machine runs the server —
// this one, or the executing trusted machine — where a server is started for
// exactly this session. One server per shim, because stdio MCP is a
// per-client protocol.
//
// Approval is per method. initialize, ping, tools/list, resources/list,
// resources/templates/list, prompts/list, completion/complete and all
// notifications pass without approval: they describe the server, they do not
// act on anything. tools/call is decided by ladulasd's engine against the
// tool rules. resources/read and prompts/get are classified read-only by
// default, which a rule can override.
//
// The shim answers initialize and tools/list itself from its cache when no
// executing machine can be reached, records the client's initialize params,
// and lets any tools/call wait until one can or the request timeout elapses.
//
// # The handshake contract with the broker
//
// The handshake travels in the stream header, [Stream], and which side
// performs it depends on whether the client's own initialize is still to
// come:
//
//   - The first home is opened with an empty [Stream.InitializeParams]. The
//     client's initialize is forwarded on the stream and handshakes the
//     server itself, so the broker starts the server and pipes, nothing
//     more.
//   - Every home opened after the client's initialize has been answered
//     carries the recorded params and [Stream.Initialized]. The client will
//     not send them again, so the broker replays them to the fresh server
//     before piping anything through.
//
// The shim then asks the re-homed server for its tool list on its own
// behalf and sends notifications/tools/list_changed if it differs from what
// the client was last given.
//
// # Inspection, which runs in the broker
//
// [ParseCall] is the other half of the package and has nothing to do with
// the shim: it is what the broker runs over the JSON-RPC arriving on a
// proxied session to decide whether a message needs approval
// ([Call.NeedsApproval]), what ladulasd is being asked about
// ([Call.ToolUse]) and, for a denial, what to answer with
// ([ErrorResponse]).
//
// It came from github.com/ttab/docat (MIT, TT Nyhetsbyrån AB); the copyright
// notice is in NOTICE.
package mcpproxy
