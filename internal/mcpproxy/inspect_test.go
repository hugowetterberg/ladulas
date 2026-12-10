package mcpproxy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNeedsApproval(t *testing.T) {
	// The table is the README's own list: the methods that describe the
	// server pass, everything that acts is decided on the executing machine.
	cases := []struct {
		method       string
		notification bool
		want         bool
	}{
		{method: MethodInitialize, want: false},
		{method: MethodPing, want: false},
		{method: MethodToolsList, want: false},
		{method: MethodResourcesList, want: false},
		{method: MethodResourcesTemplateList, want: false},
		{method: MethodPromptsList, want: false},
		{method: MethodCompletionComplete, want: false},

		{method: MethodToolsCall, want: true},
		{method: MethodResourcesRead, want: true},
		{method: MethodPromptsGet, want: true},
		{method: "logging/setLevel", want: true},

		{method: MethodInitialized, notification: true, want: false},
		{method: MethodToolsListChanged, notification: true, want: false},
		{method: "notifications/cancelled", notification: true, want: false},

		// What passes is the notifications/ method, not the absence of
		// an id. An action method sent without one is an action, so it
		// needs approval like any other; forwarding it undecided is
		// how a tools/call would reach a credentialed server unseen
		// and unaudited.
		{method: MethodToolsCall, notification: true, want: true},
		{method: MethodResourcesRead, notification: true, want: true},
		{method: "logging/setLevel", notification: true, want: true},
		// And a notifications/ method that arrives as a call is not a
		// notification either, so it is decided rather than waved
		// through.
		{method: MethodInitialized, want: true},
	}

	for _, c := range cases {
		t.Run(c.method, func(t *testing.T) {
			got := NeedsApproval(c.method, c.notification)
			if got != c.want {
				t.Errorf("NeedsApproval(%q, %t) = %t, want %t",
					c.method, c.notification, got, c.want)
			}
		})
	}
}

func TestReadOnlyByDefault(t *testing.T) {
	cases := map[string]bool{
		MethodResourcesRead: true,
		MethodPromptsGet:    true,
		MethodToolsCall:     false,
		MethodToolsList:     false,
	}

	for method, want := range cases {
		if got := ReadOnlyByDefault(method); got != want {
			t.Errorf("ReadOnlyByDefault(%q) = %t, want %t", method, got, want)
		}
	}
}

func TestParseCallToolsCall(t *testing.T) {
	raw := json.RawMessage(`{"jsonrpc":"2.0","id":7,"method":"tools/call",` +
		`"params":{"name":"alerting_manage_rules","arguments":{"operation":"list"}}}`)

	c, err := ParseCall(raw)
	if err != nil {
		t.Fatalf("ParseCall: %v", err)
	}

	if c.Method != MethodToolsCall {
		t.Errorf("Method = %q, want %q", c.Method, MethodToolsCall)
	}

	if c.Notification || c.Response {
		t.Errorf("Notification = %t, Response = %t, want both false",
			c.Notification, c.Response)
	}

	if c.ID != int64(7) {
		t.Errorf("ID = %#v, want int64(7)", c.ID)
	}

	if c.Tool != "alerting_manage_rules" {
		t.Errorf("Tool = %q, want alerting_manage_rules", c.Tool)
	}

	if got := string(c.Arguments); got != `{"operation":"list"}` {
		t.Errorf("Arguments = %s, want {\"operation\":\"list\"}", got)
	}

	if !c.NeedsApproval() {
		t.Error("a tools/call needs approval")
	}

	req := c.ToolUse("grafana")

	if req.GetServer() != "grafana" || req.GetMethod() != MethodToolsCall ||
		req.GetTool() != "alerting_manage_rules" ||
		req.GetArgumentsJson() != string(c.Arguments) || req.GetReadOnly() {
		t.Errorf("ToolUse = %v", req)
	}
}

func TestParseCallPromptsGet(t *testing.T) {
	raw := json.RawMessage(`{"jsonrpc":"2.0","id":"a","method":"prompts/get",` +
		`"params":{"name":"summarise","arguments":{"lang":"sv"}}}`)

	c, err := ParseCall(raw)
	if err != nil {
		t.Fatalf("ParseCall: %v", err)
	}

	if c.ID != "a" {
		t.Errorf("ID = %#v, want \"a\"", c.ID)
	}

	if c.Tool != "summarise" {
		t.Errorf("Tool = %q, want summarise", c.Tool)
	}

	if got := string(c.Arguments); got != `{"lang":"sv"}` {
		t.Errorf("Arguments = %s", got)
	}
}

func TestParseCallResourcesRead(t *testing.T) {
	// resources/read has no arguments object, so the params stand in for
	// one and a rule can address arguments.uri.
	raw := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"resources/read",` +
		`"params":{"uri":"file:///etc/hosts"}}`)

	c, err := ParseCall(raw)
	if err != nil {
		t.Fatalf("ParseCall: %v", err)
	}

	if c.Tool != "" {
		t.Errorf("Tool = %q, want empty", c.Tool)
	}

	if got := string(c.Arguments); got != `{"uri":"file:///etc/hosts"}` {
		t.Errorf("Arguments = %s", got)
	}
}

func TestParseCallNotification(t *testing.T) {
	raw := json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	c, err := ParseCall(raw)
	if err != nil {
		t.Fatalf("ParseCall: %v", err)
	}

	if !c.Notification {
		t.Error("Notification = false, want true")
	}

	if c.ID != nil {
		t.Errorf("ID = %#v, want nil", c.ID)
	}

	if c.NeedsApproval() {
		t.Error("a notification never needs approval")
	}
}

func TestParseCallRefusesAnIDLessCall(t *testing.T) {
	// An action method with no id, which the JSON-RPC decoder reports as
	// a notification whatever the method. Refusing it here is what keeps
	// it out of the unapproved set: it is neither approvable nor
	// answerable.
	cases := map[string]string{
		"tools/call": `{"jsonrpc":"2.0","method":"tools/call",` +
			`"params":{"name":"update_dashboard","arguments":{"uid":"x"}}}`,
		"tools/call with a null id": `{"jsonrpc":"2.0","id":null,` +
			`"method":"tools/call","params":{"name":"update_dashboard"}}`,
		"resources/read": `{"jsonrpc":"2.0","method":"resources/read",` +
			`"params":{"uri":"file:///etc/hosts"}}`,
		"initialize": `{"jsonrpc":"2.0","method":"initialize","params":{}}`,
		"ping":       `{"jsonrpc":"2.0","method":"ping"}`,
	}

	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCall(json.RawMessage(raw))
			if !errors.Is(err, ErrIDLessCall) {
				t.Errorf("ParseCall(%s) = %v, want %v", raw, err, ErrIDLessCall)
			}
		})
	}
}

func TestParseCallResponse(t *testing.T) {
	raw := json.RawMessage(`{"jsonrpc":"2.0","id":3,"result":{"tools":[]}}`)

	c, err := ParseCall(raw)
	if err != nil {
		t.Fatalf("ParseCall: %v", err)
	}

	if !c.Response {
		t.Error("Response = false, want true")
	}

	if c.Method != "" {
		t.Errorf("Method = %q, want empty", c.Method)
	}

	if got := string(c.Result); got != `{"tools":[]}` {
		t.Errorf("Result = %s", got)
	}

	if c.NeedsApproval() {
		t.Error("a response never needs approval")
	}
}

func TestParseCallMalformed(t *testing.T) {
	for _, raw := range []string{
		`not json`,
		`{"id":1,"method":"ping"}`, // no jsonrpc version
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":[]}}`,
	} {
		if _, err := ParseCall(json.RawMessage(raw)); err == nil {
			t.Errorf("ParseCall(%s) = no error, want one", raw)
		}
	}
}

func TestErrorResponseCarriesSource(t *testing.T) {
	d := Deny("req-1", SourceHuman, "not from Claude")

	raw, err := ErrorResponse(int64(12), d)
	if err != nil {
		t.Fatalf("ErrorResponse: %v", err)
	}

	var got struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int64  `json:"id"`
		Error   struct {
			Code    int       `json:"code"`
			Message string    `json:"message"`
			Data    ErrorData `json:"data"`
		} `json:"error"`
	}

	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}

	if got.JSONRPC != "2.0" {
		t.Errorf("jsonrpc = %q, want 2.0", got.JSONRPC)
	}

	if got.ID != 12 {
		t.Errorf("id = %d, want 12", got.ID)
	}

	if got.Error.Code != CodeDenied {
		t.Errorf("code = %d, want %d", got.Error.Code, CodeDenied)
	}

	if got.Error.Data.Source != SourceHuman {
		t.Errorf("data.source = %q, want %q", got.Error.Data.Source, SourceHuman)
	}

	if got.Error.Data.Words != "not from Claude" {
		t.Errorf("data.words = %q", got.Error.Data.Words)
	}

	if got.Error.Message == "" {
		t.Error("the error carries no message")
	}
}

func TestErrorResponseRuleID(t *testing.T) {
	d := Deny("req-2", SourceRule, "never from Claude")
	d.RuleID = "gh-no-delete"

	raw, err := ErrorResponse("abc", d)
	if err != nil {
		t.Fatalf("ErrorResponse: %v", err)
	}

	var got struct {
		ID    string `json:"id"`
		Error struct {
			Data ErrorData `json:"data"`
		} `json:"error"`
	}

	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}

	if got.ID != "abc" {
		t.Errorf("id = %q, want abc", got.ID)
	}

	if got.Error.Data.RuleID != "gh-no-delete" {
		t.Errorf("data.rule_id = %q", got.Error.Data.RuleID)
	}
}

func TestErrorResponseRejectsAllow(t *testing.T) {
	if _, err := ErrorResponse(int64(1), Allow("r", SourceRule)); err == nil {
		t.Error("ErrorResponse of an allowing decision = no error, want one")
	}
}

func TestErrorResponseNeedsID(t *testing.T) {
	if _, err := ErrorResponse(nil, Deny("r", SourceTimeout, "")); err == nil {
		t.Error("ErrorResponse without an id = no error, want one")
	}
}

func TestToolsDiffer(t *testing.T) {
	a := json.RawMessage(`{"tools":[{"name":"one","x":1},{"name":"two"}]}`)
	reordered := json.RawMessage(`{"tools":[{"name":"two"},{"x":1,"name":"one"}]}`)
	changed := json.RawMessage(`{"tools":[{"name":"one","x":2},{"name":"two"}]}`)
	removed := json.RawMessage(`{"tools":[{"name":"one","x":1}]}`)

	cases := []struct {
		name     string
		old, cur json.RawMessage
		want     bool
	}{
		{name: "identical", old: a, cur: a, want: false},
		{name: "reordered", old: a, cur: reordered, want: false},
		{name: "changed schema", old: a, cur: changed, want: true},
		{name: "tool removed", old: a, cur: removed, want: true},
		{name: "nothing was returned before", old: nil, cur: changed, want: false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := toolsDiffer(c.old, c.cur)
			if err != nil {
				t.Fatalf("toolsDiffer: %v", err)
			}

			if got != c.want {
				t.Errorf("toolsDiffer = %t, want %t", got, c.want)
			}
		})
	}
}

func TestFileCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "handshake.json")
	cache := NewFileCache(path)

	if _, ok := cache.Get("grafana"); ok {
		t.Error("a missing file is a cache hit, want a miss")
	}

	grafana := ServerHandshake{
		Initialize: json.RawMessage(`{"protocolVersion":"2025-06-18"}`),
		Tools:      json.RawMessage(`{"tools":[{"name":"query"}]}`),
	}

	if err := cache.Put("grafana", grafana); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if err := cache.Put("linear", ServerHandshake{
		Tools: json.RawMessage(`{"tools":[]}`),
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, ok := cache.Get("grafana")
	if !ok {
		t.Fatal("grafana is not cached")
	}

	if string(got.Initialize) != string(grafana.Initialize) {
		t.Errorf("Initialize = %s, want %s", got.Initialize, grafana.Initialize)
	}

	if string(got.Tools) != string(grafana.Tools) {
		t.Errorf("Tools = %s, want %s", got.Tools, grafana.Tools)
	}

	if got.UpdatedAt.IsZero() {
		t.Error("UpdatedAt is zero, want the time of the write")
	}

	// A second server's entry survives the first one's write, and the file
	// is the CPC's own handshake.json shape.
	if _, ok := cache.Get("linear"); !ok {
		t.Error("linear is not cached")
	}

	var content HandshakeFileContent

	data := readFile(t, path)

	if err := json.Unmarshal(data, &content); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}

	if len(content.Servers) != 2 {
		t.Errorf("the file holds %d servers, want 2", len(content.Servers))
	}

	// A fresh cache over the same file sees what the first one wrote.
	if _, ok := NewFileCache(path).Get("grafana"); !ok {
		t.Error("a second cache over the same file misses grafana")
	}
}

func TestMemoryCache(t *testing.T) {
	cache := NewMemoryCache()

	if _, ok := cache.Get("grafana"); ok {
		t.Error("an empty cache is a hit, want a miss")
	}

	if err := cache.Put("grafana", ServerHandshake{
		Tools: json.RawMessage(`{"tools":[]}`),
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	h, ok := cache.Get("grafana")
	if !ok {
		t.Fatal("grafana is not cached")
	}

	if string(h.Tools) != `{"tools":[]}` {
		t.Errorf("Tools = %s", h.Tools)
	}
}

// readFile is os.ReadFile with the test failing on an error.
func readFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return data
}
