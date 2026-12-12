package broker_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/broker"
)

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var out map[string]any

	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("%s does not parse: %v", path, err)
	}

	return out
}

func TestPutServerKeepsWhatItDoesNotKnow(t *testing.T) {
	path := filepath.Join(t.TempDir(), broker.ServersFile)

	err := os.WriteFile(path, []byte(`{
  "comment": "by hand",
  "mcpServers": {
    "grafana": {
      "command": "mcp-grafana",
      "args": ["-t", "stdio"],
      "timeout": 30,
      "docat": {"readOnly": true, "note": "kept"}
    },
    "other": {"command": "x"}
  }
}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = broker.PutServer(path, "grafana", "grafana", broker.MCPServer{
		Command: "mcp-grafana",
		Args:    []string{"-t", "stdio", "--disable-admin"},
		Env:     map[string]string{"TOKEN": "{{local://grafana/token}}"},
	})
	if err != nil {
		t.Fatal(err)
	}

	top := readJSON(t, path)

	if top["comment"] != "by hand" {
		t.Errorf("a top-level key was lost: %v", top)
	}

	servers := top["mcpServers"].(map[string]any)
	grafana := servers["grafana"].(map[string]any)

	if grafana["timeout"] != float64(30) {
		t.Errorf("an unknown field of the entry was lost: %v", grafana)
	}

	if want := map[string]any{"note": "kept"}; !reflect.DeepEqual(grafana["docat"], want) {
		t.Errorf("docat = %v, want readOnly cleared and note kept", grafana["docat"])
	}

	if _, ok := servers["other"]; !ok {
		t.Error("another entry was lost")
	}

	file, err := broker.ReadServerFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if got := file.MCPServers["grafana"].Env["TOKEN"]; got != "{{local://grafana/token}}" {
		t.Errorf("env = %q", got)
	}
}

func TestEditsRefuseAFileThatDoesNotParse(t *testing.T) {
	dir := t.TempDir()
	servers := filepath.Join(dir, broker.ServersFile)
	commands := filepath.Join(dir, broker.CommandsFile)

	for _, path := range []string{servers, commands} {
		if err := os.WriteFile(path, []byte(`{"half`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	err := broker.PutServer(servers, "", "x", broker.MCPServer{Command: "x"})
	if !errors.Is(err, broker.ErrConfigUnreadable) {
		t.Errorf("PutServer over a broken file: %v", err)
	}

	err = broker.PutCommand(commands, "", "gh", broker.Command{})
	if !errors.Is(err, broker.ErrConfigUnreadable) {
		t.Errorf("PutCommand over a broken file: %v", err)
	}

	for _, path := range []string{servers, commands} {
		data, _ := os.ReadFile(path)
		if string(data) != `{"half` {
			t.Errorf("%s was replaced: %q", path, data)
		}
	}
}

func TestPutCommandNamesAndRenames(t *testing.T) {
	path := filepath.Join(t.TempDir(), broker.CommandsFile)

	cmd := broker.Command{
		Description: "GitHub",
		CwdAllow:    []string{"project:ladulas"},
		Timeout:     broker.Duration(2 * time.Minute),
		Env:         map[string]string{"GH_TOKEN": "{{local://github/agent-token}}"},
	}

	if err := broker.PutCommand(path, "", "gh", cmd); err != nil {
		t.Fatal(err)
	}

	if err := broker.PutCommand(path, "", "gh", cmd); !errors.Is(err, broker.ErrNameTaken) {
		t.Errorf("a second new gh: %v", err)
	}

	if err := broker.PutCommand(path, "gh", "gh2", cmd); err != nil {
		t.Fatal(err)
	}

	file, err := broker.ReadCommandFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := file.Commands["gh"]; ok {
		t.Error("the old name stayed after a rename")
	}

	got := file.Commands["gh2"]
	if got.Env["GH_TOKEN"] != "{{local://github/agent-token}}" || time.Duration(got.Timeout) != 2*time.Minute {
		t.Errorf("gh2 = %+v", got)
	}

	if err := broker.DeleteCommand(path, "gh"); !errors.Is(err, broker.ErrNotPublished) {
		t.Errorf("deleting what is not there: %v", err)
	}

	if err := broker.PutCommand(path, "", "two words", cmd); err == nil {
		t.Error("a name with a space was saved")
	}
}

func TestPlainAuthorization(t *testing.T) {
	remote := broker.MCPServer{Type: broker.ServerHTTP, URL: "https://x", Headers: map[string]string{
		"authorization": "Bearer abc",
	}}

	if _, plain := remote.PlainAuthorization(); !plain {
		t.Error("a plain Authorization header on a remote server was not flagged")
	}

	remote.Headers["authorization"] = "Bearer {{local://sentry/token}}"

	if _, plain := remote.PlainAuthorization(); plain {
		t.Error("a referenced Authorization header was flagged")
	}

	if !remote.HasSecrets() {
		t.Error("a referenced header is a secret")
	}
}
