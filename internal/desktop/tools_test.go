package desktop_test

import (
	"reflect"
	"slices"
	"testing"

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
