package mcpproxy

import "strings"

// The MCP methods the shim treats specially.
const (
	MethodInitialize            = "initialize"
	MethodInitialized           = "notifications/initialized"
	MethodPing                  = "ping"
	MethodToolsList             = "tools/list"
	MethodToolsCall             = "tools/call"
	MethodToolsListChanged      = "notifications/tools/list_changed"
	MethodResourcesList         = "resources/list"
	MethodResourcesTemplateList = "resources/templates/list"
	MethodResourcesRead         = "resources/read"
	MethodPromptsList           = "prompts/list"
	MethodPromptsGet            = "prompts/get"
	MethodCompletionComplete    = "completion/complete"
)

// NotificationPrefix is what MCP names every notification method with. It
// is the method, not the absence of a JSON-RPC id, that makes a message one
// as far as the proxy is concerned: a message that omits the id is a
// notification only if its method says so.
const NotificationPrefix = "notifications/"

// IsNotificationMethod reports whether the method is one of MCP's
// notifications, which act on nothing and therefore pass without approval.
func IsNotificationMethod(method string) bool {
	return strings.HasPrefix(method, NotificationPrefix)
}

// unapproved are the methods that pass without approval: they describe the
// server, they do not act on anything. The notifications/ methods pass too,
// by prefix.
var unapproved = map[string]bool{
	MethodInitialize:            true,
	MethodPing:                  true,
	MethodToolsList:             true,
	MethodResourcesList:         true,
	MethodResourcesTemplateList: true,
	MethodPromptsList:           true,
	MethodCompletionComplete:    true,
}

// NeedsApproval reports whether a method has to go through the approval
// pipeline.
//
// Two sets pass without one, and only those two: the notifications/
// methods, and the enumerated methods that describe the server. A missing
// JSON-RPC id is not itself a pass. An action method sent without an id is
// not a notification, it is an unapprovable and unanswerable action, so it
// needs approval like any other and [ParseCall] refuses it outright.
func NeedsApproval(method string, notification bool) bool {
	if notification && IsNotificationMethod(method) {
		return false
	}

	return !unapproved[method]
}

// ReadOnlyByDefault reports whether a method is classified read-only unless
// a rule says otherwise. resources/read and prompts/get are.
func ReadOnlyByDefault(method string) bool {
	return method == MethodResourcesRead || method == MethodPromptsGet
}
