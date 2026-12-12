package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// What the editors have to get right: that what is saved is what the form
// showed, that a secret's value is never drawn, and that nothing is thrown
// away or removed without somebody saying so.

func serverNamed(d *toolsDaemon, name string) (frontend.MCPServer, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, s := range d.cfg.Servers {
		if s.Name == name {
			return s, true
		}
	}

	return frontend.MCPServer{}, false
}

func commandNamed(d *toolsDaemon, name string) (frontend.PublishedCommand, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, c := range d.cfg.Commands {
		if c.Name == name {
			return c, true
		}
	}

	return frontend.PublishedCommand{}, false
}

// focus puts the form's cursor on the row with that label.
func focus(t *testing.T, m *model, label string) {
	t.Helper()

	f := m.screen.form
	for i, r := range f.rows {
		if r.label == label && r.focusable() {
			f.cursor = i

			return
		}
	}

	t.Fatalf("the form has no row %q", label)
}

// A server's page is its form: what is changed there is what is saved.
func TestAServerIsEditedOnItsPage(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "enter")

	screen := plain(m)
	saveRender(t, m, "20-server-form")

	for _, want := range []string{
		"MCP servers / grafana", "Running for horatio",
		"ladulas mcp serve grafana",
		"GRAFANA_TOKEN", "local://tt/grafana/token strict",
		"Rules · No rules",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("the server's page does not say %q:\n%s", want, screen)
		}
	}

	if line := lineWith(screen, "runs as"); !strings.Contains(line, "Local program") {
		t.Errorf("the page does not say how the server runs: %q", line)
	}

	// A variable, typed as an environment is written, and read-only off.
	focus(t, m, "environment")
	press(t, m, "enter")
	typeText(t, m, "GRAFANA_ORG=3")
	press(t, m, "enter")

	focus(t, m, "read-only")
	press(t, m, "right", "ctrl+s")

	saved, _ := serverNamed(daemon, "grafana")

	if saved.ReadOnly {
		t.Error("read-only was turned off and saved on")
	}

	if !slices.ContainsFunc(saved.Env, func(v frontend.ConfigVar) bool {
		return v.Name == "GRAFANA_ORG" && v.Value == "3"
	}) {
		t.Errorf("the new variable was not saved: %+v", saved.Env)
	}

	if !slices.ContainsFunc(saved.Env, func(v frontend.ConfigVar) bool {
		return v.Name == "GRAFANA_TOKEN" && v.Value == "{{local://tt/grafana/token}}"
	}) {
		t.Errorf("the secret's reference did not survive the save: %+v", saved.Env)
	}

	if m.screen.form != nil || m.screen.route.ID != "" {
		t.Error("a save did not go back to the list")
	}

	if !strings.Contains(plain(m), "Saved grafana.") {
		t.Errorf("the save is not reported:\n%s", plain(m))
	}
}

// A variable that is not NAME=value is refused rather than guessed at.
func TestAVariableIsTypedAsNameEqualsValue(t *testing.T) {
	m, _, _ := toolsFixture(t)

	press(t, m, "t", "enter")
	focus(t, m, "environment")
	press(t, m, "enter")
	typeText(t, m, "ORPHAN")
	press(t, m, "enter")

	if m.screen.form.input == nil || !strings.Contains(plain(m), "Write a variable as NAME=value.") {
		t.Errorf("a variable with no = was taken:\n%s", plain(m))
	}
}

// s on a variable picks a secret by name, the way the window's lock does.
func TestAVariablesSecretIsPicked(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "enter")
	focus(t, m, "GRAFANA_URL")
	press(t, m, "s")
	typeText(t, m, "github")

	screen := plain(m)
	saveRender(t, m, "21-secret-picker")

	if !strings.Contains(screen, "A secret for GRAFANA_URL") || !strings.Contains(screen, "tt/github/token") ||
		strings.Contains(screen, "personal/npm") {
		t.Errorf("the picker does not narrow to what was typed:\n%s", screen)
	}

	// The two fixed options come first; the secret is the third.
	press(t, m, "down", "down", "enter", "ctrl+s")

	saved, _ := serverNamed(daemon, "grafana")

	if !slices.ContainsFunc(saved.Env, func(v frontend.ConfigVar) bool {
		return v.Name == "GRAFANA_URL" && v.Value == "{{local://tt/github/token}}"
	}) {
		t.Errorf("the picked secret is not the variable's value: %+v", saved.Env)
	}
}

// A new secret written from a variable is stored, its reference put in the
// variable, and its value never drawn.
func TestANewSecretIsWrittenFromAVariable(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "enter")
	focus(t, m, "GRAFANA_URL")
	press(t, m, "s", "enter")

	if p := m.screen.prompt; p == nil || p.secretName() != "grafana/grafana-url" {
		t.Fatalf("the new secret's name was not suggested from the server and the variable")
	}

	press(t, m, "enter")
	typeText(t, m, "hunter2")

	screen := plain(m)
	saveRender(t, m, "22-secret-value")

	if strings.Contains(screen, "hunter2") || !strings.Contains(screen, "•••••••") {
		t.Errorf("the value is drawn, or not drawn as dots:\n%s", screen)
	}

	press(t, m, "enter")

	if daemon.values["grafana/grafana-url"] != "hunter2" {
		t.Errorf("the secret was not stored: %v", daemon.values)
	}

	if strings.Contains(plain(m), "hunter2") {
		t.Errorf("the value is drawn after it was stored")
	}

	press(t, m, "ctrl+s")

	saved, _ := serverNamed(daemon, "grafana")

	if !slices.ContainsFunc(saved.Env, func(v frontend.ConfigVar) bool {
		return v.Name == "GRAFANA_URL" && v.Value == "{{local://grafana/grafana-url}}"
	}) {
		t.Errorf("the new secret's reference is not the variable's value: %+v", saved.Env)
	}
}

// Leaving a form with changes in it asks first.
func TestLeavingAChangedFormAsks(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "enter")
	focus(t, m, "read-only")
	press(t, m, "right", "esc")

	if m.screen.confirm == nil || m.screen.form == nil {
		t.Fatal("esc left a changed form without asking")
	}

	if !strings.Contains(plain(m), "Leave without saving the changes?") {
		t.Errorf("the question is not on screen:\n%s", plain(m))
	}

	press(t, m, "n")

	if m.screen.form == nil {
		t.Fatal("an answer that was not yes left the form")
	}

	press(t, m, "esc", "y")

	if m.screen.form != nil || len(daemon.saved) != 0 {
		t.Errorf("yes did not leave the form, or something was saved: %v", daemon.saved)
	}
}

// A new command is written, with a project picked from what is synced.
func TestANewCommandRunsInAPickedProject(t *testing.T) {
	m, _, daemon := toolsFixture(t)
	m.projects = func() ([]string, error) { return []string{"ladulas", "elephant", "ladulas"}, nil }

	press(t, m, "t", "tab", "n")

	focus(t, m, "name")
	press(t, m, "enter")
	typeText(t, m, "kubectl-stage")
	press(t, m, "enter")

	focus(t, m, "runs in")
	press(t, m, "p")

	screen := plain(m)
	saveRender(t, m, "23-project-picker")

	if !strings.Contains(screen, "project:elephant") || strings.Count(screen, "project:ladulas") != 1 {
		t.Errorf("the picker does not list each synced project once:\n%s", screen)
	}

	press(t, m, "enter")

	focus(t, m, "stops after")
	press(t, m, "enter")
	typeText(t, m, "90s")
	press(t, m, "enter")

	saveRender(t, m, "24-command-form")

	press(t, m, "ctrl+s")

	saved, ok := commandNamed(daemon, "kubectl-stage")
	if !ok {
		t.Fatalf("the command was not saved: %v", daemon.saved)
	}

	if !slices.Equal(saved.CwdAllow, []string{"project:elephant"}) || saved.Timeout != 90*time.Second {
		t.Errorf("the command was saved as %+v", saved)
	}
}

// A timeout that is not a length of time is refused, and the form stays.
func TestAnUnreadableTimeoutIsRefused(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "enter")
	focus(t, m, "stops after")
	press(t, m, "enter")
	typeText(t, m, "soon")
	press(t, m, "enter", "ctrl+s")

	if len(daemon.saved) != 0 || m.screen.form == nil {
		t.Fatal("a command with an unreadable timeout was saved")
	}

	if !strings.Contains(plain(m), `"soon" is not a length of time`) {
		t.Errorf("the form does not say why:\n%s", plain(m))
	}
}

// A secret is written on the Secrets page, in the folder on screen.
func TestASecretIsAddedInTheFolderOnScreen(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "j", "enter", "n")

	if p := m.screen.prompt; p == nil || p.secretName() != "tt/" {
		t.Fatalf("a new secret does not start in the folder on screen")
	}

	typeText(t, m, "relay/password")
	press(t, m, "enter")
	typeText(t, m, "s3cret")

	saveRender(t, m, "25-new-secret")

	press(t, m, "enter")

	if daemon.values["tt/relay/password"] != "s3cret" {
		t.Errorf("the secret was not stored: %v", daemon.values)
	}

	if !strings.Contains(plain(m), "relay/") {
		t.Errorf("the new secret's folder is not on the page:\n%s", plain(m))
	}
}

// A secret that is stored already is replaced from its row, not by writing
// it again.
func TestAStoredNameIsNotWrittenOver(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "n")
	typeText(t, m, "personal/npm")
	press(t, m, "enter")

	if m.screen.prompt.step != 0 || !strings.Contains(plain(m), "v on its row replaces its value") {
		t.Errorf("a name that is stored already went on to the value:\n%s", plain(m))
	}

	press(t, m, "esc", "enter", "v")
	typeText(t, m, "new-token")
	press(t, m, "enter")

	if daemon.values["personal/npm"] != "new-token" {
		t.Errorf("v did not replace the value: %v", daemon.values)
	}
}

// Deleting a secret asks first.
func TestDeletingASecretAsks(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "enter", "D")

	if !strings.Contains(plain(m), "Delete personal/npm? Anything that references it stops resolving.") {
		t.Fatalf("D did not ask:\n%s", plain(m))
	}

	saveRender(t, m, "26-delete-secret")

	press(t, m, "y")

	if slices.Contains(daemon.names, "personal/npm") {
		t.Errorf("yes did not delete the secret")
	}
}

// m moves a plain Authorization header into a secret, inside the daemon.
func TestAPlainHeaderIsMovedToASecret(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "j", "m")

	saved, _ := serverNamed(daemon, "sentry")

	if saved.PlainAuthorization || saved.Headers[0].Value != "{{local://sentry/authorization}}" {
		t.Errorf("the header was not moved: %+v", saved)
	}

	screen := plain(m)

	if strings.Contains(screen, "Action needed") || strings.Contains(screen, "abc123") {
		t.Errorf("the page still flags the header, or draws its value:\n%s", screen)
	}
}

// The resolver's address, cache and api:// template are one form.
func TestTheResolverIsEdited(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "j", "j", "j", "enter")

	saveRender(t, m, "27-resolver-form")

	focus(t, m, "vault")
	press(t, m, "enter", "ctrl+u")
	typeText(t, m, "https://vault.stage.example")
	press(t, m, "enter")
	focus(t, m, "keep reads")
	press(t, m, "left", "ctrl+s")

	if daemon.secrets.VaultAddr != "https://vault.stage.example" || daemon.secrets.Cache {
		t.Errorf("the resolver was saved as %+v", daemon.secrets)
	}
}

// A profile is added from the row under the profiles.
func TestAProfileIsAdded(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "tab", "tab", "G", "enter")

	if m.screen.form == nil || m.screen.form.kind != entryProfile {
		t.Fatalf("the Add a profile row did not open a profile's form")
	}

	focus(t, m, "name")
	press(t, m, "enter")
	typeText(t, m, "prod")
	press(t, m, "enter")
	focus(t, m, "variables")
	press(t, m, "enter")
	typeText(t, m, "TOKEN={{local://tt/prod/relay}}")
	press(t, m, "enter")

	saveRender(t, m, "28-profile-form")

	if !strings.Contains(lineWith(plain(m), "TOKEN"), "local://tt/prod/relay strict") {
		t.Errorf("a strict secret in a profile is not said to be:\n%s", plain(m))
	}

	press(t, m, "ctrl+s")

	if !slices.Contains(daemon.saved, "profile prod") {
		t.Errorf("the profile was not saved: %v", daemon.saved)
	}
}

// e on an entry's page is the rule editor, and closing it comes back.
func TestTheRulesAreOneKeyFromAnEntry(t *testing.T) {
	m, _, _ := toolsFixture(t)

	press(t, m, "t", "enter", "e")

	if m.mode != modeRules {
		t.Fatal("e did not open the rule editor")
	}

	press(t, m, "esc")

	if m.mode != modeTools || m.screen.form == nil {
		t.Errorf("closing the rule editor did not come back to the server's page")
	}
}

// Removing a server asks, and takes it off the list.
func TestRemovingAServerAsks(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t", "enter", "D")

	if !strings.Contains(plain(m), "Remove grafana? Agents can no longer start it.") {
		t.Fatalf("D did not ask:\n%s", plain(m))
	}

	press(t, m, "y")

	if _, ok := serverNamed(daemon, "grafana"); ok || m.screen.form != nil {
		t.Errorf("yes did not remove the server, or left its page up")
	}
}
