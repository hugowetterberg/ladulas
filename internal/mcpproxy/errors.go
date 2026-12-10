package mcpproxy

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// CodeDenied is the JSON-RPC error code the proxy answers a request it will not
// forward with, whether a rule decided, the operator declined, the request
// timed out or no executing machine was attached. It is one code deliberately: the typed
// [proto.DecisionSource] in the error's data member is what tells those
// apart, so a client that wants to distinguish them reads the data rather
// than a code table the proxy would then own.
//
// It sits in the -32000 to -32099 range JSON-RPC reserves for
// implementation-defined server errors.
const CodeDenied = -32000

// ErrorResponse builds the JSON-RPC error the shim returns for a denied or
// undeliverable request, with the decision's typed source in the error's
// data member so Claude can tell "the operator said no" from "nobody was
// there".
//
// It is an error to call it with an allowing decision.
func ErrorResponse(id any, d Decision) (json.RawMessage, error) {
	if d.Allowed {
		return nil, errors.New("mcpproxy: no error response for an allowing decision")
	}

	rid, err := makeID(id)
	if err != nil {
		return nil, fmt.Errorf("error response id: %w", err)
	}

	data, err := json.Marshal(d.ErrorData())
	if err != nil {
		return nil, fmt.Errorf("marshal decision data: %w", err)
	}

	raw, err := jsonrpc.EncodeMessage(&jsonrpc.Response{
		ID: rid,
		Error: &jsonrpc.Error{
			Code:    CodeDenied,
			Message: "ladulas: " + d.Reason(),
			Data:    data,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode error response: %w", err)
	}

	return raw, nil
}

// resultResponse builds a successful JSON-RPC response.
func resultResponse(id any, result json.RawMessage) (json.RawMessage, error) {
	rid, err := makeID(id)
	if err != nil {
		return nil, fmt.Errorf("response id: %w", err)
	}

	raw, err := jsonrpc.EncodeMessage(&jsonrpc.Response{ID: rid, Result: result})
	if err != nil {
		return nil, fmt.Errorf("encode response: %w", err)
	}

	return raw, nil
}

// notificationMessage builds a JSON-RPC notification.
func notificationMessage(method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage

	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("marshal %s params: %w", method, err)
		}

		raw = data
	}

	msg, err := jsonrpc.EncodeMessage(&jsonrpc.Request{Method: method, Params: raw})
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", method, err)
	}

	return msg, nil
}

// requestMessage builds a JSON-RPC request the shim makes on its own
// behalf, such as the tools/list it issues after a re-homing.
func requestMessage(id string, method string, params any) (json.RawMessage, error) {
	rid, err := makeID(id)
	if err != nil {
		return nil, fmt.Errorf("request id: %w", err)
	}

	var raw json.RawMessage

	if params != nil {
		data, merr := json.Marshal(params)
		if merr != nil {
			return nil, fmt.Errorf("marshal %s params: %w", method, merr)
		}

		raw = data
	}

	msg, err := jsonrpc.EncodeMessage(&jsonrpc.Request{
		ID: rid, Method: method, Params: raw,
	})
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", method, err)
	}

	return msg, nil
}
