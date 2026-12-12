package desktop_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

func TestSecretsInOneFolder(t *testing.T) {
	names := []string{
		"top", "tt/elephant-stream/relay_password", "tt/elephant-stream/stage/a",
		"tt/elephant-stream/stage/b", "tt/elephant-stream/prod/c", "tt/x",
	}

	folders, secrets := desktop.SecretsIn(names, "")
	if len(folders) != 1 || folders[0].Name != "tt" || folders[0].Secrets != 5 || folders[0].Folders != 1 {
		t.Errorf("top folders = %+v", folders)
	}

	if len(secrets) != 1 || secrets[0].Name != "top" {
		t.Errorf("top secrets = %+v", secrets)
	}

	folders, secrets = desktop.SecretsIn(names, "tt/elephant-stream")

	if got := []string{folders[0].Name, folders[1].Name}; !slices.Equal(got, []string{"prod", "stage"}) {
		t.Errorf("folders are not sorted: %v", got)
	}

	if folders[1].Summary() != "2 secrets" || folders[1].Path != "tt/elephant-stream/stage" {
		t.Errorf("stage = %+v %q", folders[1], folders[1].Summary())
	}

	if len(secrets) != 1 || secrets[0].Leaf != "relay_password" {
		t.Errorf("secrets = %+v", secrets)
	}

	crumbs := desktop.Breadcrumb("tt/elephant-stream")
	want := []desktop.Crumb{
		{Label: "Secrets"}, {Label: "tt", Path: "tt"},
		{Label: "elephant-stream", Path: "tt/elephant-stream"},
	}

	if !reflect.DeepEqual(crumbs, want) {
		t.Errorf("breadcrumb = %+v", crumbs)
	}

	if got := desktop.SearchSecrets(names, "STAGE"); len(got) != 2 {
		t.Errorf("search for stage = %+v", got)
	}
}

func TestSecretsSlideByDepth(t *testing.T) {
	top := desktop.Route{Name: desktop.RouteSecrets}
	tt := desktop.Route{Name: desktop.RouteSecrets, ID: "tt"}
	deep := desktop.Route{Name: desktop.RouteSecrets, ID: "tt/elephant"}

	if desktop.SlideOf(top, deep) != desktop.SlideIn || desktop.SlideOf(deep, tt) != desktop.SlideBack {
		t.Error("a deeper folder does not slide in, or a shallower one back")
	}

	if desktop.SlideOf(desktop.Route{Name: desktop.RouteHome}, tt) != desktop.SlideNone {
		t.Error("arriving from the sidebar slides")
	}
}

func TestUsedBy(t *testing.T) {
	cfg := frontend.ToolsConfig{
		Servers: []frontend.MCPServer{{
			Name: "grafana",
			Env: []frontend.ConfigVar{{
				Name: "TOKEN", Refs: []string{"local://grafana/token", "vault://secret/x#y"},
			}},
		}},
		Commands: []frontend.PublishedCommand{{
			Name: "gh", Env: []frontend.ConfigVar{{Name: "GH_TOKEN", Refs: []string{"local://grafana/token"}}},
		}},
	}

	used := desktop.UsedBy(cfg)

	if len(used) != 1 {
		t.Errorf("a Vault reference is counted as a secret here: %v", used)
	}

	labels := []string{}
	for _, u := range used["grafana/token"] {
		labels = append(labels, u.Label())
	}

	if !slices.Equal(labels, []string{"MCP grafana", "gh"}) {
		t.Errorf("used by %v", labels)
	}
}

func TestFieldParsing(t *testing.T) {
	args, err := desktop.SplitArgs(`-t stdio --name 'two words' "x y"`)
	if err != nil || !slices.Equal(args, []string{"-t", "stdio", "--name", "two words", "x y"}) {
		t.Errorf("SplitArgs = %q, %v", args, err)
	}

	if back, _ := desktop.SplitArgs(desktop.QuoteArgs(args)); !slices.Equal(back, args) {
		t.Errorf("QuoteArgs does not read back: %q", back)
	}

	if _, err := desktop.SplitArgs(`'open`); err == nil {
		t.Error("an open quote was read")
	}

	if n, err := desktop.ParseSize("1 MiB"); err != nil || n != 1<<20 || desktop.FormatSize(n) != "1 MiB" {
		t.Errorf("ParseSize(1 MiB) = %d, %v", n, err)
	}

	if name, ok := desktop.RefName("{{local://a/b}}"); !ok || name != "a/b" {
		t.Errorf("RefName = %q %v", name, ok)
	}

	if _, ok := desktop.RefName("Bearer {{local://a/b}}"); ok {
		t.Error("a value with more than the reference in it is drawn as a secret")
	}
}

func TestServerStatus(t *testing.T) {
	local := frontend.MCPServer{Name: "grafana", Type: "stdio"}
	remote := frontend.MCPServer{Name: "linear", Type: "http", SignedIn: true}
	plain := frontend.MCPServer{Name: "sentry", Type: "http", PlainAuthorization: true}
	two := []frontend.RunningSession{{Machine: "horatio"}, {Client: "claude-code"}, {Machine: "horatio"}}

	for _, c := range []struct {
		s        frontend.MCPServer
		sessions []frontend.RunningSession
		known    bool
		want     string
	}{
		{local, nil, true, "Not running"},
		{local, nil, false, ""},
		{local, two, true, "Running for horatio +1"},
		{local, []frontend.RunningSession{{}}, true, "Running for this machine"},
		{remote, nil, true, "Signed in"},
		{plain, two, true, "Action needed"},
	} {
		if got, _ := desktop.ServerStatus(c.s, c.sessions, c.known); got != c.want {
			t.Errorf("%s with %d sessions: %q, want %q", c.s.Name, len(c.sessions), got, c.want)
		}
	}
}

func TestHandedOutLine(t *testing.T) {
	now := time.Date(2026, 12, 12, 15, 0, 0, 0, time.Local)
	handed := map[string]time.Time{
		"local://today":     time.Date(2026, 12, 12, 9, 12, 0, 0, time.Local),
		"local://this-year": time.Date(2026, 3, 4, 9, 0, 0, 0, time.Local),
		"local://old":       time.Date(2025, 3, 4, 9, 0, 0, 0, time.Local),
	}

	for name, want := range map[string]string{
		"today": "Handed out 09:12", "this-year": "Handed out Mar 4",
		"old": "Handed out Mar 4, 2025", "unused": "Never",
	} {
		if got := desktop.HandedOutLine(handed, name, true, now); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}

	if got := desktop.HandedOutLine(nil, "today", false, now); got != "" {
		t.Errorf("an unread log says %q", got)
	}
}

func TestWhereACommandMayRun(t *testing.T) {
	if got := desktop.ProjectNames([]string{"b", "a", "b", ""}); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("project names %v", got)
	}

	for dir, want := range map[string]string{
		"/home/hugo":          "~/",
		"/home/hugo/Projects": "~/Projects",
		"/home/hugoo":         "/home/hugoo",
		"/srv/x":              "/srv/x",
	} {
		if got := desktop.HomeRelative(dir, "/home/hugo"); got != want {
			t.Errorf("%s: %q, want %q", dir, got, want)
		}
	}
}
