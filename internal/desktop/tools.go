package desktop

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/approval"
)

// The Tools pages (decision BQ): MCP servers, Commands and Secrets, the
// sidebar's second group. What they draw is what the broker publishes and
// the store's local:// secrets by name; every word and every computed
// column is decided here, so that the shell lays out what it is told.

// The Tools pages' routes. A server's or a command's page is its route with
// the name as the ID, and NewEntry is a new one; a Secrets ID is the folder
// on screen, empty for the top.
const (
	RouteMCP      = "mcp"
	RouteCommands = "commands"
	RouteSecrets  = "secrets"
	// RouteProfile is one profile of profiles.yaml, slid in over the
	// Secrets page; its ID is the profile's name, NewEntry for a new one.
	RouteProfile = "secrets-profile"
)

// NewEntry is the route ID of a server or command not saved yet. A name
// cannot hold a /, so no published entry is called this.
const NewEntry = "/new"

// The Tools pages' titles, which are the sidebar's words too.
const (
	MCPTitle      = "MCP servers"
	CommandsTitle = "Commands"
	SecretsTitle  = "Secrets"
	ToolsHeading  = "Tools"
)

// Tools is what the window needs for the Tools pages. The front end is one;
// a test's fake is another.
type Tools interface {
	ToolsConfig() (frontend.ToolsConfig, error)
	SaveMCPServer(previous string, server frontend.MCPServer) (frontend.ToolsConfig, error)
	DeleteMCPServer(name string) (frontend.ToolsConfig, error)
	SaveCommand(previous string, cmd frontend.PublishedCommand) (frontend.ToolsConfig, error)
	DeleteCommand(name string) (frontend.ToolsConfig, error)
	MoveHeaderToSecret(server, header, secret string) (frontend.ToolsConfig, error)
	SecretNames() ([]string, error)
	SetSecret(name, value string) error
	DeleteSecret(name string) error
	SecretsConfig() (frontend.SecretsConfig, error)
	SetSecretsConfig(vaultAddr string, cache bool, apiTemplate string) (frontend.SecretsConfig, error)
	StrictMarks() (frontend.StrictMarks, error)
	SetStrict(target string, strict bool) (marks frontend.StrictMarks, lifted bool, err error)
	SetVaultStrict(addr, path string, strict bool) (marks frontend.StrictMarks, lifted bool, err error)
	SeenVaultPaths() ([]frontend.SeenVaultPath, error)
	ForgetSeenVaultPaths(addr, path string) (int, error)
	SaveSecretsProfile(previous string, p frontend.SecretsProfile) (frontend.SecretsConfig, error)
	DeleteSecretsProfile(name string) (frontend.SecretsConfig, error)
	VaultHealth() (frontend.VaultHealth, error)
	ToolsStatus() (frontend.ToolsStatus, error)
}

var _ Tools = (*frontend.Frontend)(nil)

// ToolsReading is what a Tools page reads before it is drawn, in the
// window and in the terminal alike: the published configuration, the
// rules, the secrets' names and marks, the Vault paths read, and what runs
// and was handed out. Each part that could not be read says why beside it,
// so that one failure does not blank the pages that did not need it.
type ToolsReading struct {
	Config    frontend.ToolsConfig
	ConfigErr error
	Rules     frontend.ToolRules
	// RulesRead says Rules is a reading, rather than none for want of one.
	RulesRead bool
	Names     []string
	NamesErr  error
	Strict    frontend.StrictMarks
	// Seen are the Vault paths resolutions have read (decision BP, step
	// 5); SeenErr says why they could not be read.
	Seen    []frontend.SeenVaultPath
	SeenErr error
	// Status is what is running and what was last handed out; StatusErr
	// says the daemon could not be asked.
	Status    frontend.ToolsStatus
	StatusErr error
}

// SessionsKnown says the broker said which sessions run.
func (d ToolsReading) SessionsKnown() bool {
	return d.StatusErr == nil && d.Status.SessionsError == ""
}

// HandedOutKnown says the audit log said what was handed out.
func (d ToolsReading) HandedOutKnown() bool {
	return d.StatusErr == nil && d.Status.HandedOutError == ""
}

// RuleLister is the part of the rules a Tools page reads: how many there
// are about each server and command.
type RuleLister interface {
	ToolRules(requestID string, candidate *frontend.ToolRule) (frontend.ToolRules, error)
}

// ReadTools takes a reading for the Tools pages. It makes several calls to
// the daemon, so a shell calls it off whatever draws. rules may be nil.
func ReadTools(tools Tools, rules RuleLister) ToolsReading {
	var d ToolsReading

	d.Config, d.ConfigErr = tools.ToolsConfig()
	d.Names, d.NamesErr = tools.SecretNames()

	// Marks that cannot be read are drawn as none; a toggle then marks,
	// which is the safe direction.
	d.Strict, _ = tools.StrictMarks()
	d.Seen, d.SeenErr = tools.SeenVaultPaths()

	d.Status, d.StatusErr = tools.ToolsStatus()

	if rules != nil {
		// A rule count that cannot be read is drawn as none: the page is
		// about the configuration, and the rules' own page says what is
		// wrong with them.
		var err error

		d.Rules, err = rules.ToolRules("", nil)
		d.RulesRead = err == nil
	}

	return d
}

// IsToolsRoute says the route is one of the Tools pages.
func IsToolsRoute(name string) bool {
	return name == RouteMCP || name == RouteCommands || name == RouteSecrets || name == RouteVault || name == RouteProfile
}

// toolsSlide is SlideOf for the Tools pages: a list into one entry and back
// out, and one Secrets folder into a deeper one and back.
func toolsSlide(from, to Route) int {
	// A profile is a page over the Secrets page it was opened from.
	switch {
	case from.Name == RouteSecrets && to.Name == RouteProfile:
		return SlideIn
	case from.Name == RouteProfile && to.Name == RouteSecrets:
		return SlideBack
	}

	if from.Name != to.Name {
		return SlideNone
	}

	if to.Name == RouteSecrets || to.Name == RouteVault {
		switch a, b := routeDepth(from), routeDepth(to); {
		case b > a:
			return SlideIn
		case b < a:
			return SlideBack
		default:
			return SlideNone
		}
	}

	switch {
	case from.ID == "" && to.ID != "":
		return SlideIn
	case from.ID != "" && to.ID == "":
		return SlideBack
	default:
		return SlideNone
	}
}

// routeDepth is how deep a Secrets or Vault route is: its folder's depth,
// and one more for being at an address in the Vault view.
func routeDepth(r Route) int {
	if r.Name != RouteVault {
		return folderDepth(r.ID)
	}

	addr, folder := ParseVaultRouteID(r.ID)
	if addr == "" {
		return 0
	}

	return 1 + folderDepth(folder)
}

func folderDepth(folder string) int {
	if folder == "" {
		return 0
	}

	return strings.Count(folder, "/") + 1
}

// Ref is a local:// secret as a reference, the way an env value names it.
func Ref(name string) string {
	return "{{local://" + name + "}}"
}

// RefName is the secret a value names when the whole value is one local://
// reference, which is what an env row draws as a chip rather than as text.
func RefName(value string) (string, bool) {
	inner, ok := strings.CutPrefix(value, "{{local://")
	if !ok {
		return "", false
	}

	name, ok := strings.CutSuffix(inner, "}}")
	if !ok || name == "" || strings.Contains(name, "{{") || strings.Contains(name, "}}") {
		return "", false
	}

	return name, true
}

// ServerKind is how a server is reached, in words.
func ServerKind(s frontend.MCPServer) string {
	if s.Remote() {
		return "Remote"
	}

	return "Local program"
}

// ServerLine is a server's command line or URL.
func ServerLine(s frontend.MCPServer) string {
	if s.Remote() {
		return s.URL
	}

	return approval.QuoteArgv(append([]string{s.Command}, s.Args...))
}

// ServerSecrets is the secrets column of a server's row, and whether it is a
// warning: the one plain value worth flagging is a remote server's
// Authorization header.
func ServerSecrets(s frontend.MCPServer) (string, bool) {
	if s.PlainAuthorization {
		return "Plain Authorization header", true
	}

	if n := len(VarRefs(s.Env, s.Headers)); n > 0 {
		return plural(n, "secret", "secrets"), false
	}

	if s.Remote() && s.SignedIn {
		return "Signed in (OAuth)", false
	}

	return "No secrets", false
}

// VarRefs is the distinct references in a set of variables, in order.
func VarRefs(sets ...[]frontend.ConfigVar) []string {
	var refs []string

	for _, vars := range sets {
		for _, v := range vars {
			for _, ref := range v.Refs {
				if !slices.Contains(refs, ref) {
					refs = append(refs, ref)
				}
			}
		}
	}

	return refs
}

// RulesCount is a rules column.
func RulesCount(n int) string {
	if n == 0 {
		return "No rules"
	}

	return plural(n, "rule", "rules")
}

// ServerRuleKey and CommandRuleKey are the Rules group a server's or a
// command's rules are in, as written for exactly that name.
func ServerRuleKey(name string) string {
	return GroupServer + ":" + name
}

// CommandRuleKey is ServerRuleKey for a command.
func CommandRuleKey(name string) string {
	return GroupCommand + ":" + name
}

// RulesFor is the rules about one server or command.
func RulesFor(key string, rules []frontend.ToolRule) []frontend.ToolRule {
	return RuleGroupOf(key, rules).Rules
}

// CommandDirs is where a command may be asked to run, or where it runs
// when that is nowhere.
func CommandDirs(c frontend.PublishedCommand) []string {
	if len(c.CwdAllow) > 0 {
		return c.CwdAllow
	}

	if c.CwdDefault != "" {
		return []string{c.CwdDefault}
	}

	return []string{"A scratch directory"}
}

// CommandTimeout is a command's timeout, in words.
func CommandTimeout(c frontend.PublishedCommand) string {
	if c.Timeout <= 0 {
		return "2m"
	}

	return ShortDuration(c.Timeout)
}

// ShortDuration is a duration as a person writes it: 2m, 90s, 1h30m.
func ShortDuration(d time.Duration) string {
	s := d.String()
	s = strings.TrimSuffix(s, "0s")

	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}

	if s == "" {
		return "0s"
	}

	return s
}

// SecretFolder is a folder of secrets as a row: its name, and how much is
// in it at any depth below.
type SecretFolder struct {
	Name string
	// Path is the folder's own name from the top, which is its route ID.
	Path    string
	Secrets int
	Folders int
}

// Summary is the line beside a folder's name.
func (f SecretFolder) Summary() string {
	parts := []string{plural(f.Secrets, "secret", "secrets")}

	if f.Folders > 0 {
		parts = append(parts, plural(f.Folders, "folder", "folders"))
	}

	return strings.Join(parts, ", ")
}

// SecretRow is a secret as a row: its full name and the last part of it.
type SecretRow struct {
	Name string
	Leaf string
}

// SecretsIn is one folder's contents: the folders directly in it, then its
// own secrets, each sorted. A secret's name is its path, so folders are
// the slashes in the names and nothing else.
func SecretsIn(names []string, folder string) ([]SecretFolder, []SecretRow) {
	prefix := ""
	if folder != "" {
		prefix = folder + "/"
	}

	folders := map[string]*SecretFolder{}

	var secrets []SecretRow

	for _, name := range names {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok || rest == "" {
			continue
		}

		head, _, nested := strings.Cut(rest, "/")
		if !nested {
			secrets = append(secrets, SecretRow{Name: name, Leaf: rest})

			continue
		}

		f, ok := folders[head]
		if !ok {
			f = &SecretFolder{Name: head, Path: prefix + head}
			folders[head] = f
		}

		f.Secrets++
	}

	out := make([]SecretFolder, 0, len(folders))

	for _, f := range folders {
		f.Folders = countFolders(names, f.Path)
		out = append(out, *f)
	}

	slices.SortFunc(out, func(a, b SecretFolder) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(secrets, func(a, b SecretRow) int { return cmp.Compare(a.Leaf, b.Leaf) })

	return out, secrets
}

// countFolders is how many folders are directly in folder.
func countFolders(names []string, folder string) int {
	folders, _ := SecretsIn(names, folder)

	return len(folders)
}

// Crumb is one step of the Secrets breadcrumb.
type Crumb struct {
	Label string
	// Path is the folder's route ID, empty for the top.
	Path string
}

// Breadcrumb is the way from the top to a folder, the top first.
func Breadcrumb(folder string) []Crumb {
	crumbs := []Crumb{{Label: SecretsTitle}}

	if folder == "" {
		return crumbs
	}

	parts := strings.Split(folder, "/")

	for i, part := range parts {
		crumbs = append(crumbs, Crumb{Label: part, Path: strings.Join(parts[:i+1], "/")})
	}

	return crumbs
}

// SearchSecrets is every secret whose name holds the query, at any depth,
// sorted. Case does not matter.
func SearchSecrets(names []string, query string) []SecretRow {
	q := strings.ToLower(strings.TrimSpace(query))

	var out []SecretRow

	for _, name := range names {
		if q == "" || strings.Contains(strings.ToLower(name), q) {
			out = append(out, SecretRow{Name: name, Leaf: name})
		}
	}

	slices.SortFunc(out, func(a, b SecretRow) int { return cmp.Compare(a.Name, b.Name) })

	return out
}

// SecretUse is one place a secret is configured: a published server's or
// command's variable or header.
type SecretUse struct {
	// Server is set for an MCP server, Command for a command.
	Server  string
	Command string
	Var     string
}

// Label is the use as a chip says it.
func (u SecretUse) Label() string {
	if u.Server != "" {
		return "MCP " + u.Server
	}

	return u.Command
}

// UsedBy is, for each local:// secret a published server or command
// references, where it is referenced. A Vault reference is not a secret
// of this store's and is left out.
func UsedBy(cfg frontend.ToolsConfig) map[string][]SecretUse {
	out := map[string][]SecretUse{}

	add := func(use SecretUse, vars []frontend.ConfigVar) {
		for _, v := range vars {
			for _, ref := range v.Refs {
				name, ok := strings.CutPrefix(ref, "local://")
				if !ok {
					continue
				}

				u := use
				u.Var = v.Name

				if !slices.ContainsFunc(out[name], func(have SecretUse) bool {
					return have.Server == u.Server && have.Command == u.Command
				}) {
					out[name] = append(out[name], u)
				}
			}
		}
	}

	for _, s := range cfg.Servers {
		add(SecretUse{Server: s.Name}, s.Env)
		add(SecretUse{Server: s.Name}, s.Headers)
	}

	for _, c := range cfg.Commands {
		add(SecretUse{Command: c.Name}, c.Env)
	}

	return out
}

// NotUsed is the chip of a secret nothing here references.
const NotUsed = "Not in a config here"

// SuggestSecretName is a name for a new secret written from a variable:
// the server's or command's name as the folder, the variable lowercased
// with dashes.
func SuggestSecretName(owner, variable string) string {
	leaf := strings.ToLower(strings.ReplaceAll(variable, "_", "-"))

	if owner == "" {
		return leaf
	}

	return owner + "/" + leaf
}

// SecretFolderOf is the folder a secret is in, empty for the top.
func SecretFolderOf(name string) string {
	i := strings.LastIndex(name, "/")
	if i < 0 {
		return ""
	}

	return name[:i]
}

// SplitArgs reads an arguments field the way a shell would split it:
// whitespace between arguments, and single or double quotes keeping
// whitespace in one. It is the reverse of approval.QuoteArgv for what that
// writes.
func SplitArgs(text string) ([]string, error) {
	var (
		args    []string
		cur     strings.Builder
		quote   rune
		started bool
		escaped bool
	)

	for _, r := range text {
		switch {
		case escaped:
			cur.WriteRune(r)

			escaped = false
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped, started = true, true
		case r == '\'' || r == '"':
			quote, started = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if started {
				args = append(args, cur.String())
				cur.Reset()

				started = false
			}
		default:
			cur.WriteRune(r)

			started = true
		}
	}

	if quote != 0 {
		return nil, errors.New("a quote is not closed")
	}

	if started {
		args = append(args, cur.String())
	}

	return args, nil
}

// FormatSize is a byte count as a person writes it: 256 KiB, 1 MiB.
func FormatSize(n int) string {
	switch {
	case n <= 0:
		return ""
	case n%(1<<20) == 0:
		return strconv.Itoa(n>>20) + " MiB"
	case n%(1<<10) == 0:
		return strconv.Itoa(n>>10) + " KiB"
	default:
		return strconv.Itoa(n)
	}
}

// ParseSize reads FormatSize's words back, or a plain number of bytes.
// Empty is zero, the default.
func ParseSize(text string) (int, error) {
	t := strings.TrimSpace(text)
	if t == "" {
		return 0, nil
	}

	unit := 1

	for _, u := range []struct {
		suffix string
		size   int
	}{{"MiB", 1 << 20}, {"KiB", 1 << 10}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"M", 1 << 20}, {"K", 1 << 10}} {
		if rest, ok := strings.CutSuffix(t, u.suffix); ok {
			t, unit = strings.TrimSpace(rest), u.size

			break
		}
	}

	n, err := strconv.Atoi(t)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%q is not a size, such as 256 KiB", text)
	}

	return n * unit, nil
}

// ParseTimeout reads a timeout field: a Go duration such as 2m or 90s.
// Empty is zero, the default.
func ParseTimeout(text string) (time.Duration, error) {
	t := strings.TrimSpace(text)
	if t == "" {
		return 0, nil
	}

	d, err := time.ParseDuration(t)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q is not a length of time, such as 2m", text)
	}

	return d, nil
}

// QuoteArgs is an argument list as a field shows it, quoted the way
// SplitArgs reads it back.
func QuoteArgs(args []string) string {
	return approval.QuoteArgv(args)
}

// ProfileTitle is a profile's page heading.
func ProfileTitle(name string) string {
	if name == NewEntry || name == "" {
		return "New profile"
	}

	return "Profile " + name
}

// ProfileSummary is the line under a profile's name.
func ProfileSummary(p frontend.SecretsProfile) string {
	var parts []string

	if n := len(p.Variables); n > 0 {
		parts = append(parts, plural(n, "variable", "variables"))
	}

	if n := len(p.APIEndpoints); n > 0 {
		parts = append(parts, plural(n, "endpoint", "endpoints"))
	}

	if p.VaultAddr != "" {
		parts = append(parts, p.VaultAddr)
	}

	if len(parts) == 0 {
		return "Empty"
	}

	return strings.Join(parts, ", ")
}

// VaultPill is the Vault card's pill: the word and its tone.
func VaultPill(h frontend.VaultHealth) (string, string) {
	switch h.State {
	case frontend.VaultReachable:
		return "Reachable", ToneGood
	case frontend.VaultSealed:
		return "Sealed", ToneBad
	case frontend.VaultNotSet:
		return "Not set", ToneNeutral
	default:
		return "Unreachable", ToneBad
	}
}

// ServerStatus is a server's status pill on the MCP list: what is wrong
// with it first, then what it is doing. known is false when the broker
// could not say which sessions run, and then a server is never called not
// running.
func ServerStatus(s frontend.MCPServer, sessions []frontend.RunningSession, known bool) (string, string) {
	switch {
	case s.PlainAuthorization:
		return "Action needed", ToneWarn
	case len(sessions) > 0:
		return RunningFor(sessions), ToneGood
	case s.Remote() && s.SignedIn:
		return "Signed in", ToneGood
	case !known:
		return "", ToneNeutral
	default:
		return "Not running", ToneNeutral
	}
}

// RunningFor says whom a server's sessions are running for: the agent
// machine, or the client on this one, and how many more.
func RunningFor(sessions []frontend.RunningSession) string {
	var whom []string

	for _, s := range sessions {
		w := s.Machine
		if w == "" {
			w = s.Client
		}

		if w == "" {
			w = "this machine"
		}

		if !slices.Contains(whom, w) {
			whom = append(whom, w)
		}
	}

	out := "Running for " + whom[0]
	if len(whom) > 1 {
		out += " +" + strconv.Itoa(len(whom)-1)
	}

	return out
}

// HandedOutLine is a secret row's last hand-out: the time today, the date
// otherwise, or Never. known is false when the audit log could not be
// read, and then it says nothing.
func HandedOutLine(handed map[string]time.Time, name string, known bool, now time.Time) string {
	if !known {
		return ""
	}

	at, ok := handed["local://"+name]
	if !ok {
		return "Never"
	}

	at = at.Local()
	now = now.Local()

	switch {
	case at.Year() == now.Year() && at.YearDay() == now.YearDay():
		return "Handed out " + at.Format("15:04")
	case at.Year() == now.Year():
		return "Handed out " + at.Format("Jan 2")
	default:
		return "Handed out " + at.Format("Jan 2, 2006")
	}
}

// ProjectEntry is a synced project as a cwd_allow entry (decision BK).
func ProjectEntry(name string) string {
	return "project:" + name
}

// ProjectNames is project names as a picker offers them: sorted, each once,
// since a project: entry names a project wherever it is kept. The root
// project, ".", the files lying directly in a parent folder, is never one:
// as a directory it is the whole parent folder, every project in it
// included.
func ProjectNames(names []string) []string {
	out := slices.Clone(names)
	out = slices.DeleteFunc(out, func(n string) bool { return n == "" || n == "." })
	slices.Sort(out)

	return slices.Compact(out)
}

// HomeRelative is a directory as a cwd_allow entry: ~/ for one under home,
// which the broker reads as the executing machine's home.
func HomeRelative(dir, home string) string {
	if home == "" {
		return dir
	}

	if dir == home {
		return "~/"
	}

	if rest, ok := strings.CutPrefix(dir, strings.TrimSuffix(home, "/")+"/"); ok {
		return "~/" + rest
	}

	return dir
}
