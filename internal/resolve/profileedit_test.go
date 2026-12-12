package resolve

import (
	"errors"
	"os"
	"strings"
	"testing"
)

const handWritten = `# profiles for ttrun
stage:
  # the stage cluster
  config:
    vault_addr: https://vault.stage.example
    cache: true
    api_endpoints:
      repository: https://repo.stage.example
  variables:
    PREFIX: tt/stage # kept
  future_key: kept
prod:
  variables:
    PREFIX: tt/prod
`

func writeProfiles(t *testing.T, text string) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(ProfilesPath(dir), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	return dir
}

// An edit changes the variables and the endpoints of one profile, and
// carries the rest of the file through: other profiles, the profile's own
// settings, a key this program does not know, and the comments.
func TestPutProfileKeepsWhatItDoesNotEdit(t *testing.T) {
	dir := writeProfiles(t, handWritten)

	err := PutProfile(dir, "stage", "stage", ProfileEdit{
		Variables:    map[string]string{"PREFIX": "tt/stage2", "TOKEN": "{{local://stage/token}}"},
		APIEndpoints: map[string]string{"index": "https://index.stage.example"},
	})
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(ProfilesPath(dir))
	if err != nil {
		t.Fatal(err)
	}

	text := string(data)
	for _, want := range []string{
		"# profiles for ttrun", "# the stage cluster", "future_key: kept", "# kept",
		"vault_addr: https://vault.stage.example", "cache: true", "tt/prod",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the file lost %q:\n%s", want, text)
		}
	}

	profiles, err := LoadProfiles(dir)
	if err != nil {
		t.Fatal(err)
	}

	stage := profiles["stage"]
	if stage.Variables["TOKEN"] != "{{local://stage/token}}" || stage.Variables["PREFIX"] != "tt/stage2" ||
		stage.Config.APIEndpoints["index"] == "" || stage.Config.APIEndpoints["repository"] != "" {
		t.Errorf("stage is %+v", stage)
	}
}

func TestPutProfileNewRenameAndDelete(t *testing.T) {
	dir := t.TempDir()

	if err := PutProfile(dir, "", "dev", ProfileEdit{Variables: map[string]string{"A": "b"}}); err != nil {
		t.Fatal(err)
	}

	if err := PutProfile(dir, "", "dev", ProfileEdit{}); !errors.Is(err, ErrProfileTaken) {
		t.Errorf("a second dev: %v", err)
	}

	if err := PutProfile(dir, "dev", "local", ProfileEdit{Variables: map[string]string{"A": "c"}}); err != nil {
		t.Fatal(err)
	}

	profiles, err := LoadProfiles(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := profiles["dev"]; ok || profiles["local"].Variables["A"] != "c" {
		t.Errorf("after the rename: %+v", profiles)
	}

	if err := DeleteProfile(dir, "local"); err != nil {
		t.Fatal(err)
	}

	if err := DeleteProfile(dir, "local"); !errors.Is(err, ErrNoProfile) {
		t.Errorf("deleting it twice: %v", err)
	}
}

// A file that does not parse is refused and left as it is.
func TestPutProfileRefusesAFileThatDoesNotParse(t *testing.T) {
	broken := "stage:\n  variables: [unclosed\n"
	dir := writeProfiles(t, broken)

	if err := PutProfile(dir, "", "dev", ProfileEdit{}); !errors.Is(err, ErrProfilesUnreadable) {
		t.Fatalf("saved over a broken file: %v", err)
	}

	data, err := os.ReadFile(ProfilesPath(dir))
	if err != nil || string(data) != broken {
		t.Errorf("the file was changed: %q, %v", data, err)
	}
}
