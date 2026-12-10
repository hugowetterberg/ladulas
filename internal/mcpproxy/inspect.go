package mcpproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Call is what the shim needs from a JSON-RPC message on the client-facing
// session: enough to classify and describe it, with the original bytes kept
// so the message is forwarded unmodified.
type Call struct {
	// Raw is the message exactly as it arrived.
	Raw json.RawMessage
	// Method is the JSON-RPC method, empty for a response.
	Method string
	// ID is the request id, absent for a notification and a response to
	// nothing.
	ID any
	// Notification reports that the message is a notification: it
	// carries no id and its method is one of MCP's notifications/
	// methods. [ParseCall] refuses an id-less message whose method is
	// anything else, so the two always agree.
	Notification bool
	// Response reports that the message is an answer to an earlier
	// request rather than a request of its own. It carries an ID and no
	// Method.
	Response bool
	// Params is the method's params member, kept whole. The shim records
	// the initialize params from it so that a re-homed session can be
	// replayed to a fresh child.
	Params json.RawMessage
	// Result is a response's result member, empty for a request and for a
	// response that carries an error instead.
	Result json.RawMessage
	// Tool is the tool name of a tools/call, or the prompt name of a
	// prompts/get.
	Tool string
	// Arguments is the arguments object of a tools/call or a prompts/get.
	// For a resources/read, which has no arguments object, it is the
	// params object itself, so that a rule can address arguments.uri.
	Arguments json.RawMessage
}

// namedParams is the shape of the params of the methods that name the thing
// they act on and pass it an arguments object.
type namedParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ErrIDLessCall reports a message that carries no JSON-RPC id although its
// method is not one of MCP's notifications.
//
// Such a message is refused rather than inspected, and this is a security
// property rather than strictness for its own sake: the decoder reports a
// message with no id as a notification whatever its method, and
// notifications pass without approval, so a tools/call sent without an id
// would otherwise reach the credentialed server undecided and unaudited.
// It is also unanswerable, since a JSON-RPC error needs an id to answer to,
// which leaves dropping it as the only honest outcome.
var ErrIDLessCall = errors.New(
	"mcpproxy: only a notifications/ method may omit the JSON-RPC id")

// ParseCall inspects one JSON-RPC message from the client. It uses the MCP
// SDK's own decoder so that the shim, the broker and the servers agree on what a message
// is.
//
// It refuses a message that carries no id and no notifications/ method with
// [ErrIDLessCall]; the caller drops such a message the way it drops one it
// cannot decode.
func ParseCall(raw json.RawMessage) (Call, error) {
	msg, err := jsonrpc.DecodeMessage(raw)
	if err != nil {
		return Call{}, fmt.Errorf("decode JSON-RPC message: %w", err)
	}

	switch m := msg.(type) {
	case *jsonrpc.Request:
		notification := !m.IsCall()

		if notification && !IsNotificationMethod(m.Method) {
			return Call{}, fmt.Errorf(
				"inspect the %s message: %w", m.Method, ErrIDLessCall)
		}

		c := Call{
			Raw:          raw,
			Method:       m.Method,
			Notification: notification,
			Params:       m.Params,
		}

		if m.IsCall() {
			c.ID = m.ID.Raw()
		}

		switch m.Method {
		case MethodToolsCall, MethodPromptsGet:
			var p namedParams

			if len(m.Params) > 0 {
				if err := json.Unmarshal(m.Params, &p); err != nil {
					return Call{}, fmt.Errorf(
						"decode %s params: %w", m.Method, err)
				}
			}

			c.Tool = p.Name
			c.Arguments = p.Arguments
		case MethodResourcesRead:
			c.Arguments = m.Params
		}

		return c, nil
	case *jsonrpc.Response:
		return Call{
			Raw:      raw,
			ID:       m.ID.Raw(),
			Response: true,
			Result:   m.Result,
		}, nil
	default:
		return Call{}, fmt.Errorf("unknown JSON-RPC message type %T", msg)
	}
}

// NeedsApproval reports whether the call has to go through the approval
// pipeline on the executing machine.
func (c Call) NeedsApproval() bool {
	if c.Response {
		return false
	}

	return NeedsApproval(c.Method, c.Notification)
}

// MaxArgumentsBytes caps the arguments a tool-use request carries to the
// engine: they are drawn on a card, and a card cannot show an unbounded one.
const MaxArgumentsBytes = 16 << 10

// ToolUse is the tool-use request for the call, as far as the message itself
// determines it. The caller fills in what the message does not carry: the
// agent it is for, and whether the server declared itself read-only.
func (c Call) ToolUse(server string) *ladulasv1.ToolUseRequest {
	req := &ladulasv1.ToolUseRequest{
		Server:   server,
		Method:   c.Method,
		Tool:     c.Tool,
		ReadOnly: ReadOnlyByDefault(c.Method),
	}

	args := c.Arguments
	if len(args) > MaxArgumentsBytes {
		args = args[:MaxArgumentsBytes]
		req.Truncated = true
	}

	req.ArgumentsJson = string(args)

	return req
}

// errNoID is returned when a JSON-RPC id is needed and the message carried
// none.
var errNoID = errors.New("mcpproxy: message carries no JSON-RPC id")

// makeID coerces a [Call.ID] back into a JSON-RPC id.
//
// It exists because [jsonrpc.MakeID] takes the shapes JSON unmarshalling
// produces, nil, float64 and string, while [jsonrpc.ID.Raw] hands integer
// ids back as int64.
func makeID(id any) (jsonrpc.ID, error) {
	switch v := id.(type) {
	case nil:
		return jsonrpc.ID{}, errNoID
	case int64:
		return jsonrpc.MakeID(float64(v))
	case int:
		return jsonrpc.MakeID(float64(v))
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return jsonrpc.ID{}, fmt.Errorf("JSON-RPC id %q is not a number: %w", v, err)
		}

		return jsonrpc.MakeID(f)
	default:
		return jsonrpc.MakeID(v)
	}
}

// idKey renders a JSON-RPC id as a map key. JSON-RPC ids are strings or
// numbers and 7 and "7" are different ids, so the key is tagged with which
// it was.
func idKey(id any) string {
	switch v := id.(type) {
	case nil:
		return ""
	case string:
		return "s:" + v
	case int64:
		return "i:" + strconv.FormatInt(v, 10)
	case int:
		return "i:" + strconv.Itoa(v)
	case float64:
		return "i:" + strconv.FormatInt(int64(v), 10)
	default:
		return "?:" + fmt.Sprint(v)
	}
}
