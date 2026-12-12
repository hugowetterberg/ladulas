package desktop_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
)

const (
	vaultA = "https://vault.example"
	vaultB = "https://other.example"
)

func vaultSample() ([]frontend.SeenVaultPath, frontend.StrictMarks) {
	seen := []frontend.SeenVaultPath{
		{Addr: vaultA, Path: "secret/prod/db"},
		{Addr: vaultA, Path: "secret/prod/eu/key"},
		{Addr: vaultA, Path: "secret/dev/db"},
		{Addr: vaultA, Path: "kv/ci"},
		{Addr: vaultB, Path: "secret/prod/db"},
	}

	marks := frontend.StrictMarks{Vault: []keystore.VaultMark{
		{Addr: vaultA, Path: "secret/prod/"},
		{Addr: vaultA, Path: "secret/stage/"},
		{Addr: vaultA, Path: "kv/release/token"},
	}}

	return seen, marks
}

func TestVaultAddressesAndMounts(t *testing.T) {
	seen, marks := vaultSample()

	addrs := desktop.VaultAddresses(seen, marks)
	if len(addrs) != 2 || addrs[0].Addr != vaultB || addrs[1].Addr != vaultA {
		t.Fatalf("addresses %+v", addrs)
	}

	if got := addrs[1].Summary(); got != "4 paths read, 3 strict marks" {
		t.Errorf("summary %q", got)
	}

	// The top of an address is its mounts.
	folders, paths := desktop.VaultIn(seen, marks, vaultA, "")
	if names := folderNames(folders); !slices.Equal(names, []string{"kv", "secret"}) || len(paths) != 0 {
		t.Fatalf("mounts %v, paths %v", names, paths)
	}

	// A marked folder nothing has been read under is there to be lifted,
	// and so is a marked path that has not been read.
	folders, _ = desktop.VaultIn(seen, marks, vaultA, "secret")
	if names := folderNames(folders); !slices.Equal(names, []string{"dev", "prod", "stage"}) {
		t.Errorf("secret/ holds %v", names)
	}

	folders, paths = desktop.VaultIn(seen, marks, vaultA, "kv")
	if len(paths) != 1 || paths[0].Leaf != "ci" || !slices.Equal(folderNames(folders), []string{"release"}) {
		t.Errorf("kv/ holds %+v and %+v", folders, paths)
	}

	_, paths = desktop.VaultIn(seen, marks, vaultA, "kv/release")
	if len(paths) != 1 || paths[0].Name != "kv/release/token" {
		t.Errorf("kv/release holds %+v", paths)
	}

	// Another address's paths are not this one's.
	_, paths = desktop.VaultIn(seen, marks, vaultB, "secret/prod")
	if len(paths) != 1 || paths[0].Name != "secret/prod/db" {
		t.Errorf("%s secret/prod holds %+v", vaultB, paths)
	}
}

func TestVaultStrictState(t *testing.T) {
	_, marks := vaultSample()

	if st := desktop.VaultFolderStrict(marks, vaultA, "secret/prod"); !st.Own || st.Target != "secret/prod/" || st.Addr != vaultA {
		t.Errorf("secret/prod/ %+v", st)
	}

	if st := desktop.VaultPathStrict(marks, vaultA, "secret/prod/eu/key"); st.Own || st.Via != "secret/prod/" {
		t.Errorf("a path below a strict folder %+v", st)
	}

	if st := desktop.VaultPathStrict(marks, vaultB, "secret/prod/db"); st.Strict() {
		t.Errorf("a mark at one address made another strict: %+v", st)
	}
}

func TestVaultRoutes(t *testing.T) {
	id := desktop.VaultRouteID(vaultA, "secret/prod")

	if addr, folder := desktop.ParseVaultRouteID(id); addr != vaultA || folder != "secret/prod" {
		t.Errorf("parsed %q %q", addr, folder)
	}

	crumbs := desktop.VaultBreadcrumb(vaultA, "secret/prod")

	var labels []string
	for _, c := range crumbs {
		labels = append(labels, c.Label)
	}

	if !slices.Equal(labels, []string{desktop.SecretsTitle, desktop.VaultTitle, vaultA, "secret", "prod"}) {
		t.Errorf("crumbs %v", labels)
	}

	top := desktop.Route{Name: desktop.RouteVault}
	at := desktop.Route{Name: desktop.RouteVault, ID: desktop.VaultRouteID(vaultA, "")}
	deeper := desktop.Route{Name: desktop.RouteVault, ID: id}

	if desktop.SlideOf(top, at) != desktop.SlideIn || desktop.SlideOf(deeper, at) != desktop.SlideBack {
		t.Error("the Vault view does not slide folder by folder")
	}
}

func folderNames(folders []desktop.SecretFolder) []string {
	var out []string
	for _, f := range folders {
		out = append(out, f.Name)
	}

	return out
}

func TestStrictOffers(t *testing.T) {
	got := desktop.StrictOffersFor(
		[]string{"vault://secret/prod/db.password", "local://prod/eu/key", "local://top", "vault://secret/prod/db.user", "local://strict/x"},
		[]string{"local://strict/x"}, vaultA)

	want := []desktop.StrictOffer{
		{Label: "vault://secret/prod/db", Addr: vaultA, Target: "secret/prod/db"},
		{Label: "vault://secret/prod/", Addr: vaultA, Target: "secret/prod/", Folder: true},
		{Label: "local://prod/eu/key", Target: "prod/eu/key"},
		{Label: "local://prod/eu/", Target: "prod/eu/", Folder: true},
		{Label: "local://top", Target: "top"},
	}

	if !slices.Equal(got, want) {
		t.Errorf("offers\n%+v\nwant\n%+v", got, want)
	}

	// Without the address a Vault path cannot be marked.
	if got := desktop.StrictOffersFor([]string{"vault://secret/prod/db.password"}, nil, ""); len(got) != 0 {
		t.Errorf("offered %+v without an address", got)
	}
}

// Only a request of this instance's own is offered marks: a peer's
// references are resolved, and marked, on the peer.
func TestCardOffersMarksForItsOwnRequestsOnly(t *testing.T) {
	view := bridge.RequestView{
		Kind: "secret-resolution",
		Agent: &bridge.AgentView{
			Secrets: true, Refs: []string{"local://prod/db"},
		},
		Requester: &bridge.RequesterView{Local: true},
	}

	if got := desktop.CardOf(view).StrictOffers; len(got) != 2 {
		t.Errorf("a local request offers %+v", got)
	}

	view.Requester.Local = false

	if got := desktop.CardOf(view).StrictOffers; len(got) != 0 {
		t.Errorf("a peer's request offers %+v", got)
	}
}

func TestVaultForget(t *testing.T) {
	seen, marks := vaultSample()

	for _, c := range []struct {
		addr, target string
		n            int
		marked       bool
	}{
		{vaultA, "", 4, true},
		{vaultB, "", 1, false},
		{vaultA, "secret/prod/", 2, true},
		{vaultA, "secret/prod/db", 1, true},
		{vaultA, "secret/dev/", 1, false},
		{vaultA, "kv/", 1, true}, // kv/release/token is marked below it
		{vaultA, "kv/ci", 1, false},
		{vaultA, "secret/pro/", 0, false},
	} {
		if n := desktop.VaultSeenUnder(seen, c.addr, c.target); n != c.n {
			t.Errorf("%s %q: %d seen, want %d", c.addr, c.target, n, c.n)
		}

		_, body := desktop.VaultForgetQuestion(seen, marks, c.addr, c.target)
		if got := strings.Contains(body, "Strict marks are not touched"); got != c.marked {
			t.Errorf("%s %q: %q", c.addr, c.target, body)
		}
	}

	title, body := desktop.VaultForgetQuestion(seen, marks, vaultA, "secret/prod/")
	if title != "Forget vault://secret/prod/?" || !strings.HasPrefix(body, "2 paths leave this list") {
		t.Errorf("%q, %q", title, body)
	}

	if got := desktop.VaultReadLine(seen, vaultA, "kv/release/token", time.Now()); got != "Marked, not read here yet" {
		t.Errorf("a marked path nobody read: %q", got)
	}

	at := time.Date(2025, 3, 4, 10, 0, 0, 0, time.Local)
	if got := desktop.VaultReadLine([]frontend.SeenVaultPath{{Addr: vaultA, Path: "x", LastSeen: at}},
		vaultA, "x", at.AddDate(1, 0, 0)); got != "Read Mar 4, 2025" {
		t.Errorf("read a year ago: %q", got)
	}
}
