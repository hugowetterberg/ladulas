// Package app wires the pieces together: the encrypted store, the approval
// engine, the audit log and the SSH agent.
//
// It exists so that the tray app, the headless daemon and the CLI are all
// consumers of the same library API rather than three assemblies of the same
// parts (docs/architecture.md §17).
//
// Since M5 the instance is in two halves, because §10 says it must be. The
// outer half is the sockets, the audit log and the lock state, and it is there
// from the moment the daemon starts; the inner half is everything that needs
// the data encryption key, and it comes and goes with unsealing and sealing.
// The doors stay open either way — a sealed instance still answers Status and
// Unlock, which is the only reason a machine reached over SSH can be told what
// is wrong with it.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/hugowetterberg/ladulas/internal/auditdb"
	"github.com/hugowetterberg/ladulas/internal/credimport"
	"github.com/hugowetterberg/ladulas/internal/discovery"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/resolve"
	syncconfig "github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/toolrules"
	"github.com/hugowetterberg/ladulas/pkg/agent"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/changes"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/transport"
)

// Config locates everything on disk.
type Config struct {
	// DataDir holds the encrypted store, the passphrase-wrapped key and the
	// audit log. Defaults to $XDG_DATA_HOME/ladulas.
	DataDir string
	// ConfigDir holds the policy. Defaults to $XDG_CONFIG_HOME/ladulas.
	ConfigDir string
	// SocketPath is where the agent listens.
	SocketPath string
	// ControlSocket is where the local connect-go services listen, which is
	// where ladulas-sign submits commits (§5).
	ControlSocket string
	// KnownHosts files to resolve host keys against. Defaults to OpenSSH's.
	KnownHosts []string
	// InstanceName is used when creating a store.
	InstanceName string
	// PeerListen is where the peer channel binds; see transport's
	// ResolveBindAddresses. Empty means the default port on every private and
	// tailnet address (decision H). "off" switches peering off entirely.
	PeerListen string
	// PeerAllowPublic opts in to binding addresses reachable from outside the
	// local network.
	PeerAllowPublic bool
	// PeerNoTailnetNames advertises the bound addresses without a tailnet
	// node name in front of them (§8).
	PeerNoTailnetNames bool
	// Headless says this instance has no GUI, which is worth telling a peer
	// that is being asked to approve for it.
	Headless bool
	// NoKeyring leaves the platform keychain alone entirely, so that an
	// instance which has enrolled "unlock at login" can still be started
	// without it. Enrolment is opt-in either way (decision I).
	NoKeyring bool
	// Keyring overrides where the second copy of the store key is kept. It is
	// for tests and for scratch instances: enrolling is the daemon's to do now
	// (§14), so exercising it needs a keychain the test owns. Empty means the
	// platform keychain, or none at all with NoKeyring.
	Keyring keystore.Keyring
	// Passphrase prompts the user. Required to create a store, and to open one
	// that has not enrolled the keychain.
	Passphrase keystore.PassphraseFunc
	// Tunnels builds the tunnel upgrade's engine when the upgrade is on
	// (decision AX). The daemon binaries set it from internal/tunnel; nil is a
	// build without tailcat, which offers no tunnel and says so to its peers.
	Tunnels TunnelFactory
	// BrokerSocket is where the broker listens for `ladulas exec` and the
	// MCP shims, handed to the broker when this instance starts it (decision
	// BO); ladulasd itself reaches the broker over its channel. Empty is the
	// default beside the control socket.
	BrokerSocket string
	// SyncStateDir is the sync process's state directory: its database, its
	// lock and the machine's sync identity. Empty is its default,
	// $XDG_STATE_HOME/ladulas/sync. An instance whose DataDir is not the
	// default starts no sync process unless this names a directory of its
	// own (see ChildSpecs).
	SyncStateDir string
	// ResolveOn says where an env file is resolved: "here", "holder" (a
	// trusted machine, over the peer channel), or "auto" — here when this
	// instance has secrets or env-file configuration of its own, a holder
	// otherwise (decision BE).
	ResolveOn string
	// Imports is where the first-unlock import looks for ttrun's and docat's
	// state (decision BD). Nil imports nothing, which is what a test or a
	// scratch instance wants: the daemon's command line sets the user's own.
	Imports *credimport.Sources
	// Logger defaults to slog.Default().
	Logger *slog.Logger
}

// WithDefaults fills in the paths that were left empty.
func (c Config) WithDefaults() Config {
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir()
	}

	if c.ConfigDir == "" {
		c.ConfigDir = DefaultConfigDir()
	}

	if c.SyncStateDir == "" {
		c.SyncStateDir = os.Getenv(syncconfig.EnvStateDir)
	}

	if c.SocketPath == "" {
		c.SocketPath = agent.DefaultSocketPath()
	}

	if c.ControlSocket == "" {
		c.ControlSocket = localapi.DefaultSocketPath()
	}

	if len(c.KnownHosts) == 0 {
		c.KnownHosts = agent.DefaultKnownHostsPaths()
	}

	if c.Logger == nil {
		c.Logger = slog.Default()
	}

	return c
}

// StorePath is where the encrypted store lives.
func (c Config) StorePath() string {
	return filepath.Join(c.DataDir, "store.age")
}

// PolicyPath is where the policy document lives.
func (c Config) PolicyPath() string {
	return filepath.Join(c.ConfigDir, "policy.json")
}

// ToolRulesPath is where the tool rules live (decision BC): a database beside
// the store, whose data key signs its rows (decision BP).
func (c Config) ToolRulesPath() string {
	return filepath.Join(c.DataDir, toolrules.FileName)
}

// LegacyToolRulesPath is tools.json, where the tool rules were kept beside
// the policy until decision BP. The first unlock that finds it imports it and
// renames it.
func (c Config) LegacyToolRulesPath() string {
	return filepath.Join(c.ConfigDir, toolrules.LegacyFileName)
}

// SecretsConfigDir holds ttrun's config.json and profiles.yaml as env-file
// resolution reads them (decision BD).
func (c Config) SecretsConfigDir() string {
	return filepath.Join(c.ConfigDir, "secrets")
}

// BrokerConfigDir holds the published commands and MCP servers the broker
// runs (decision BD): docat's commands.json and mcp.json, as they were.
func (c Config) BrokerConfigDir() string {
	return filepath.Join(c.ConfigDir, "broker")
}

// AuditPath is where the audit log lives (decision BP).
func (c Config) AuditPath() string {
	return filepath.Join(c.DataDir, auditdb.FileName)
}

// LegacyAuditPath is the JSONL log kept before decision BP, imported into
// AuditPath once and renamed.
func (c Config) LegacyAuditPath() string {
	return filepath.Join(c.DataDir, auditdb.LegacyFileName)
}

// retiredDirs are the directories project publishing kept under the data
// directory (§6): "projects" held the pages this instance had read of its
// peers' projects, and "versions" the working-tree states of its own published
// documents between commits. Both were sealed with the store key and are
// unreadable to anything now, so opening the store removes them.
var retiredDirs = []string{"projects", "versions"}

// removeRetiredDirs deletes what retiredDirs names, once, and says so. A
// failure is logged rather than fatal: a directory nothing reads costs disk,
// not correctness.
func (a *App) removeRetiredDirs(dataDir string) {
	for _, name := range retiredDirs {
		dir := filepath.Join(dataDir, name)

		if _, err := os.Lstat(dir); err != nil {
			continue
		}

		if err := os.RemoveAll(dir); err != nil {
			a.log.Warn("could not remove what project publishing left behind",
				"dir", dir, "error", err.Error())

			continue
		}

		a.log.Info("removed what project publishing left behind", "dir", dir)
	}
}

// DefaultDataDir is $XDG_DATA_HOME/ladulas, or ~/.local/share/ladulas.
func DefaultDataDir() string {
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		return filepath.Join(dir, "ladulas")
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "ladulas-data"
	}

	return filepath.Join(home, ".local", "share", "ladulas")
}

// DefaultConfigDir is $XDG_CONFIG_HOME/ladulas, or ~/.config/ladulas.
func DefaultConfigDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "ladulas-config"
	}

	return filepath.Join(dir, "ladulas")
}

// PeeringOff is the listen specification that switches the peer channel off.
// A machine that is only ever approved for locally has no reason to listen.
const PeeringOff = "off"

// App is an opened instance: the sockets it serves on, and — while the store is
// unlocked — everything that needs the data encryption key.
type App struct {
	// attendance is what the front ends and the login session have said
	// about whether somebody is here (decision CA).
	attendance attendance

	Config Config
	// Audit outlives the store on purpose. Sealing is a transition worth
	// recording, and a log that went away with the key could not record it.
	Audit *approval.AuditLog
	Agent *agent.Server
	Local *localapi.Server
	// Parked is the keys programs have put in the agent (§10, decision AU).
	// It is beside Audit rather than inside the core because it is not part of
	// the store — held in memory, dropped with the seal, written nowhere — and
	// the seal is what empties it rather than what creates it.
	Parked *agent.LocalKeys

	// Tools is the rules for tool-use and secret-resolution requests
	// (decision BC). The database outlives a seal and the rules in it do
	// not: their rows are signed with a key derived from the data key, so
	// they are loaded at the unlock and dropped at the seal (decision BP).
	// Unlike the policy, the front ends write it.
	Tools *toolrules.Store

	log *slog.Logger

	// ready is closed once both local sockets are listening, so that whatever
	// unseals the store at start can wait for the doors to be open before it
	// asks anybody anything (§10, §14).
	ready     chan struct{}
	readyOnce sync.Once

	mu        sync.RWMutex
	state     ladulasv1.LockState
	since     time.Time
	reason    string
	prompt    string
	core      *core
	approvers []*approverSlot
	// kids supervises the sync process and the broker (decision BO); nil
	// for an instance that starts none.
	kids Children
	// face is the name and fingerprint last written beside the store, for
	// a sealed instance to show (face.go).
	face faceCache
	// announced is told how each pairing announcement went (decision AW),
	// for the metrics port. Set once by internal/observe.
	announced func(outcome string)
	// tunnelEvents is told about every tunnel event (decision AX), for the
	// metrics port. Set once by internal/observe.
	tunnelEvents func(event string)
	// unsealWaiters are told when the data encryption key arrives, whichever
	// way it arrived.
	unsealWaiters []chan struct{}
	// stateWaiters are told about every transition, not just that one. It is
	// what AwaitState waits on: something waiting for a particular state has to
	// hear about the ones it did not want as well, or it would sleep through a
	// store that went from sealed to locked on its way to unlocked.
	stateWaiters []chan struct{}
	// serveCtx is the lifetime Serve is running under, held so that a store
	// unsealed later can start its peer listener under the same lifetime.
	serveCtx context.Context //nolint:containedctx // see above
	// activity is the idle timer's poke, set by a lock trigger watcher.
	activity func()
	// execution is the executing-holder selection's change signal (decision
	// BE): closed and replaced whenever the pin moves, so that a request
	// waiting on one holder can move to the next.
	execution executionSignal
	// watched is the prompts out to a front end over the control socket, which
	// is the only way anything outside this process answers one (decision Z).
	// It has its own lock: a prompt is answered on one connection while it was
	// raised on another, and neither is holding the instance's.
	watched watchedRequests
	// hub is what the Observe streams wait on (decision CE): a version per
	// topic, raised by whatever changed the topic's source.
	hub changes.Hub
}

// core is everything that needs the data encryption key. It is created by
// unsealing and dropped by sealing, which is what makes "the DEK is not in
// memory" a statement about the process rather than a hope.
type core struct {
	vault  *keystore.Vault
	engine *approval.Engine
	// peer is nil when peering is switched off.
	peer *peer.Node
	// listen is where the peer channel was told to bind, and what said so. It
	// is on the core rather than on the App because it is settled when the
	// store opens: the stored half of it is inside the store.
	listen listenSetting
	// stop and served are the peer listener's lifetime, when one is running.
	stop   context.CancelFunc
	served chan error
	// nearby lists the machines on the local network showing a pairing PIN,
	// while somebody is looking (decision AW). It is the core's because it
	// exists only to pair, and pairing needs the store: sealing closes it,
	// and every listing open at the time ends with it.
	nearby *discovery.Browser
	// vaultCache is what env-file resolutions have fetched from Vault, when
	// ttrun's cache setting asks for it (decision BD). In memory and on the
	// core, so that sealing drops it with everything else the store unlocked.
	vaultCache *resolve.MemoryStore
}

// listenSetting is a peer-channel bind specification and where it came from.
type listenSetting struct {
	spec        string
	allowPublic bool
	source      ladulasv1.ListenSource
}

// ErrNotInitialised is returned by everything that needs a store on an
// instance that has none yet.
var ErrNotInitialised = errors.New(
	"ladulas: this instance has no store yet; run `ladulas init` to create one")

// New builds an instance without opening the store.
//
// This is what the daemon starts as, and it starts either way: with a store it
// comes up sealed and waits to be unsealed — the keychain on an instance that
// enrolled one, systemd-ask-password at service start, or `ladulas unlock` over
// the socket. With no store at all it comes up uninitialised and waits to be
// initialised, which is the same promise made one step earlier: a daemon that
// refused to start would be a daemon that could not be asked what was wrong
// with it, and — under a unit with Restart=on-failure — one that spins (§10,
// §14).
func New(cfg Config) (*App, error) {
	cfg = cfg.WithDefaults()

	return build(cfg)
}

// Create builds an instance and initialises it in one step, taking the
// passphrase from the configuration's own prompt. It is what a test or an
// embedded host does; the daemon is initialised over the control socket.
func Create(cfg Config) (*App, error) {
	instance, err := New(cfg)
	if err != nil {
		return nil, err
	}

	if _, err := instance.Initialise(cfg.InstanceName, nil); err != nil {
		if closeErr := instance.Close(); closeErr != nil {
			instance.log.Debug("could not close an instance that never opened",
				"error", closeErr.Error())
		}

		return nil, err
	}

	return instance, nil
}

// Initialise creates the store, the instance identity key and the default
// policy, and adopts the result — so the instance is unlocked and serving from
// the same process, without a restart.
//
// An empty passphrase falls back to the configuration's prompt, which is how an
// embedded host asks its own way. Over the control socket the bytes are always
// supplied, because the daemon has nobody to ask.
func (a *App) Initialise(name string, passphrase []byte) (string, error) {
	defer keystore.Wipe(passphrase)

	if a.State() != ladulasv1.LockState_LOCK_STATE_UNINITIALIZED {
		return "", keystore.ErrExists
	}

	cfg := a.Config

	if name == "" {
		name = cfg.InstanceName
	}

	// One passphrase or the other: the bytes `ladulas init` sent, and the
	// terminal prompt when it sent none.
	vault, err := keystore.Create(keystore.Options{
		Dir:             cfg.DataDir,
		Keyring:         cfg.keyring(),
		GivenPassphrase: passphrase,
		Passphrase:      cfg.Passphrase,
		InstanceName:    name,
	})
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(cfg.ConfigDir, 0o700); err != nil {
		return "", fmt.Errorf("create config directory: %w", err)
	}

	if _, err := os.Stat(cfg.PolicyPath()); errors.Is(err, os.ErrNotExist) {
		if err := approval.DefaultPolicy().Save(cfg.PolicyPath()); err != nil {
			return "", err
		}
	}

	return a.adopt(vault)
}

// openAudit opens the audit log and brings the JSONL log from before decision
// BP into it, once. An import that fails is logged and left for the next
// start: the file stays where it is, and the daemon does not refuse to come up
// over its history.
func openAudit(cfg Config) (*approval.AuditLog, error) {
	store, err := auditdb.Open(cfg.AuditPath())
	if err != nil {
		return nil, err
	}

	n, err := store.ImportJSONL(cfg.LegacyAuditPath())
	switch {
	case err != nil:
		cfg.Logger.Error("the old audit log could not be imported; it is left where it is",
			"path", cfg.LegacyAuditPath(), "error", err.Error())
	case n > 0:
		cfg.Logger.Info("imported the old audit log",
			"entries", n, "from", cfg.LegacyAuditPath(), "into", cfg.AuditPath())
	}

	return approval.NewAuditLog(store, cfg.AuditPath()), nil
}

func (c Config) keyring() keystore.Keyring {
	if c.Keyring != nil {
		return c.Keyring
	}

	if c.NoKeyring {
		return keystore.NoKeyring{}
	}

	return keystore.SystemKeyring{}
}

// build creates the half of an instance that does not need the store.
func build(cfg Config) (*App, error) {
	// The audit log is the first file an instance has, and it exists before the
	// store does: a daemon that came up with nothing to serve still records
	// having come up, and the transition that gives it a store.
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}

	auditLog, err := openAudit(cfg)
	if err != nil {
		return nil, err
	}

	state := ladulasv1.LockState_LOCK_STATE_SEALED
	if !keystore.Exists(cfg.DataDir) {
		state = ladulasv1.LockState_LOCK_STATE_UNINITIALIZED
	}

	tools, err := toolrules.Open(cfg.ToolRulesPath(), cfg.LegacyToolRulesPath())
	if err != nil {
		cfg.Logger.Error("the tool rules could not be opened; every tool request will ask",
			"path", cfg.ToolRulesPath(), "error", err.Error())
	}

	instance := &App{
		Config: cfg,
		Audit:  auditLog,
		Tools:  tools,
		log:    cfg.Logger,
		ready:  make(chan struct{}),
		state:  state,
		since:  time.Now(),
	}

	// A rule saved, deleted or reloaded settles the waiting requests it now
	// decides (decision BC). The store outlives every engine, so it asks for
	// whichever one is current rather than holding one.
	tools.OnChange(instance.toolRulesChanged)

	// Every entry in the log is a decision or something the instance did:
	// the activity topic follows the log (decision CE).
	auditLog.Observe(func(*ladulasv1.AuditEntry) {
		instance.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_ACTIVITY)
	})

	// A resolution naming a strict secret is a person's, whatever a rule
	// says (decision BP). The marks are in the store, so a sealed instance
	// has none — and no rules or engine to ask about them.
	tools.SetStrictness(instance.StrictReferences)

	// A sealed instance parks nothing: seal means the machine holds nothing
	// usable, and a key accepted into a sealed daemon would make that false.
	// Every change to the set is an audit entry, because "what did this
	// session put in the agent" is the question the log exists to answer.
	instance.Parked = agent.NewLocalKeys(agent.LocalKeysOptions{
		Accept: func() error {
			if !instance.Unsealed() {
				return ErrSealed
			}

			return nil
		},
		OnEvent: instance.logLocalKey,
	})

	// The servers are handed the instance itself rather than the store, so that
	// a socket does not have to be torn down and rebuilt every time the lock
	// state changes. What varies is what the instance answers, and while sealed
	// it answers nothing: no keys, no signatures, and a control surface that
	// has shrunk to Status and Unlock (§14).
	instance.Agent, err = agent.New(agent.Options{
		SocketPath: cfg.SocketPath,
		Keys:       instance,
		Approver:   instance,
		Remote:     instance,
		Local:      instance.Parked,
		KnownHosts: agent.NewKnownHosts(cfg.KnownHosts...),
		Logger:     cfg.Logger,
		Identity:   instance.requesterInfo,
		OnSigned:   instance.signed,
	})
	if err != nil {
		return nil, err
	}

	instance.Local, err = localapi.New(localapi.Options{
		SocketPath: cfg.ControlSocket,
		Keys:       instance,
		Approver:   instance,
		Remote:     instance,
		Control:    &controlService{app: instance},
		AdminProxy: adminProxy{app: instance},
		Logger:     cfg.Logger,
		Identity:   instance.requesterInfo,
		OnSigned:   instance.signed,
	})
	if err != nil {
		return nil, err
	}

	return instance, nil
}

// buildCore assembles everything that needs the data encryption key.
func (a *App) buildCore(vault *keystore.Vault) (*core, error) {
	cfg := a.Config

	policy, err := approval.LoadPolicy(cfg.PolicyPath())
	if err != nil {
		return nil, err
	}

	engine, err := approval.New(approval.Options{
		Identity:     vault.Identity(),
		Policy:       policy,
		Grants:       vault,
		Delegations:  vault,
		Endorsements: vault,
		KeySigner:    vault,
		GrantUses:    vault,
		Audit:        a.Audit,
		Logger:       cfg.Logger,
		OnPending: func() {
			a.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_PENDING)
		},
	})
	if err != nil {
		return nil, err
	}

	a.loadToolRules(vault)

	engine.SetToolRules(a.Tools)

	// Every write of the store is news to the Observe streams (decision CE).
	vault.OnChange(a.storeChanged)

	a.removeRetiredDirs(cfg.DataDir)

	built := &core{
		vault:  vault,
		engine: engine,
		nearby: discovery.NewBrowser(a.log),

		vaultCache: resolve.NewMemoryStore(),
	}

	built.listen = a.listenSetting(vault)

	node, err := a.buildPeerNode(built)
	if err != nil {
		return nil, err
	}

	// Nothing else can see this core yet, so the assignment needs no lock. A
	// rebind of a core that is already serving is the other caller, and it takes
	// one (see startPeerOn).
	built.peer = node

	return built, nil
}

// loadToolRules puts the tool rules in force with their key, which is derived
// from the data key and so exists only while the store is unsealed (decision
// BP). A failure is logged rather than fatal, as a rule file that did not
// parse always was: the rules that did load answer, and the rest is a person.
func (a *App) loadToolRules(vault *keystore.Vault) {
	key, err := vault.DerivedKey(toolrules.KeyLabel)
	if err != nil {
		a.log.Error("the tool rules' key could not be derived; every tool request will ask",
			"error", err.Error())

		return
	}

	if err := a.Tools.Load(key); err != nil {
		a.log.Error("the tool rules did not load cleanly",
			"path", a.Tools.Path(), "error", err.Error())
	}

	keystore.Wipe(key)

	for _, problem := range a.Tools.Problems() {
		a.log.Warn("a tool rule is not believed", "path", a.Tools.Path(), "problem", problem)
	}
}

// listenSetting works out where the peer channel is to listen, and what decided
// it (decision AH).
//
// Three sources and one order, and the order is the point. A flag wins, because
// it is the way back into a machine whose stored setting names an address that
// no longer exists — an interface renamed, a tailnet left, an address typed
// wrong — and the alternative is a daemon that cannot be told anything without
// a store it will not listen without. A stored setting beats the automatic
// policy, including a stored `auto`, which is somebody having said "choose for
// me" rather than nobody having said anything.
func (a *App) listenSetting(vault *keystore.Vault) listenSetting {
	if a.Config.PeerListen != "" {
		return listenSetting{
			spec:        a.Config.PeerListen,
			allowPublic: a.Config.PeerAllowPublic,
			source:      ladulasv1.ListenSource_LISTEN_SOURCE_FLAG,
		}
	}

	if stored := vault.PeerListen(); stored.GetSpec() != "" {
		return listenSetting{
			spec:        stored.GetSpec(),
			allowPublic: stored.GetAllowPublic(),
			source:      ladulasv1.ListenSource_LISTEN_SOURCE_STORED,
		}
	}

	return listenSetting{
		spec:        transport.ListenAuto,
		allowPublic: a.Config.PeerAllowPublic,
		source:      ladulasv1.ListenSource_LISTEN_SOURCE_AUTOMATIC,
	}
}

// buildPeerNode builds the peer node for a core's current listen setting, or
// returns nil when peering is off.
//
// It is separate from buildCore because a listen setting can change while the
// instance is running, and putting the channel somewhere else is then this
// function again rather than an unseal (§14). It returns the node rather than
// assigning it, because the core it is building for may be one that requests are
// already reaching, and which field of it holds the channel is not something to
// change without the lock.
func (a *App) buildPeerNode(built *core) (*peer.Node, error) {
	cfg := a.Config

	if built.listen.spec == PeeringOff {
		return nil, nil
	}

	node, err := peer.New(peer.Options{
		Identity:     built.vault.Identity(),
		Trust:        built.vault,
		Engine:       built.engine,
		Keys:         built.vault,
		Delegations:  built.vault,
		Wakeups:      built.vault,
		Handovers:    built.vault,
		Endorsements: built.vault,
		Mesh:         built.vault,
		Credentials:  credentialsHandler{app: a, vault: built.vault},
		Strict:       strictMarker{app: a, vault: built.vault},
		Admin:        a.adminHandler(),
		Sync:         a.syncProxy(),
		Listen:       built.listen.spec,
		AllowPublic:  built.listen.allowPublic,
		// A flag only, not a stored setting: it exists to take the name
		// lookup out of a peer's dialling while a path is being diagnosed.
		NoTailnetNames: cfg.PeerNoTailnetNames,
		Headless:       cfg.Headless,
		Logger:         cfg.Logger,
		// The tunnel is built with the node and closed with it, so that every
		// engine belongs to the inner half sealing destroys (§3, decision AX).
		Tunnel: a.buildTunnel(built.vault),
		ObserveTunnel: func(event string) {
			if observe := a.tunnelObserver(); observe != nil {
				observe(event)
			}

			// What the tunnel switch says beside it is the settings
			// topic's; the node tells the peers topic itself.
			a.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS)
		},
		// A borrowed key is available while its holder's link is up, so a
		// peer moving moves the keys topic too.
		OnChange: func() {
			a.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_PEERS, ladulasv1.ObserveTopic_OBSERVE_TOPIC_KEYS)
		},
	})
	if err != nil {
		return nil, err
	}

	// A window is put on the local network while its PIN is on screen, on the
	// interfaces this node's listener bound (decision AW). The announcer asks
	// the node rather than being told once, because the node can be rebound
	// without being rebuilt.
	announcer := discovery.NewAnnouncer(a.log, node.Addresses)
	announcer.Observe = func(outcome string) {
		if observe := a.announcementObserver(); observe != nil {
			observe(outcome)
		}
	}
	node.AnnouncePairingWith(announcer)

	// Whether somebody is here holds back a phone's push, here and at the
	// machines this one approves for (decision CA).
	node.SetPresence(a.PersonHere)

	// The engine decides and the node reaches; a delegated use needs both, and
	// the node is built around the engine, so this is where the two are
	// introduced (decision P).
	built.engine.ReportDelegatedUse(node.PushGrantActivity)
	built.engine.RenewDelegations(node.RenewDelegation)

	// And a promise about a portable key has to reach the other machines that
	// hold it, or it is one they will keep and cannot see (decision AG).
	built.engine.PublishEndorsements(node.PublishEndorsement)

	return node, nil
}

// ObservePairingAnnouncements registers what is told how each pairing
// announcement went: "announced", or "not_announced" when the listener had
// nothing on a local network to announce (decision AW). It is read at each
// announcement, so it does not matter whether the store was unsealed first.
func (a *App) ObservePairingAnnouncements(fn func(outcome string)) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.announced = fn
}

// announcementObserver is the registered observer, read under the lock,
// since a peer channel is built while the instance is serving.
func (a *App) announcementObserver() func(outcome string) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return a.announced
}

// Nearby is the local-network pairing list, or nil while sealed (decision
// AW).
func (a *App) Nearby() *discovery.Browser {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.core == nil {
		return nil
	}

	return a.core.nearby
}

// Log returns the logger the instance was built with.
func (a *App) Log() *slog.Logger {
	return a.log
}

// Vault is the open store, or nil while sealed.
func (a *App) Vault() *keystore.Vault {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.core == nil {
		return nil
	}

	return a.core.vault
}

// Engine is the approval engine, or nil while sealed. It belongs to the
// unlocked store because it signs its decisions with the identity key, which
// lives there.
func (a *App) Engine() *approval.Engine {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.core == nil {
		return nil
	}

	return a.core.engine
}

// toolRulesChanged has the current engine look at its waiting tool requests
// again. A sealed instance has none waiting.
func (a *App) toolRulesChanged() {
	a.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS)

	if engine := a.Engine(); engine != nil {
		engine.ReconsiderToolRequests()
	}
}

// Peer is the peer channel, or nil while sealed or with peering switched off.
func (a *App) Peer() *peer.Node {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.core == nil {
		return nil
	}

	return a.core.peer
}

func (a *App) currentCore() *core {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return a.core
}

// Serve listens on both local sockets and, when the store is unlocked and
// peering is on, the peer channel, and serves until the context is done.
//
// The agent socket and the control socket are two doors into the same approval
// engine: ssh and a plain ssh-keygen come through the first with a digest,
// ladulas-sign comes through the second with the whole commit (§5). The peer
// channel is a third door into the same engine, opened by a paired instance
// rather than by a process on this machine — and the one door a sealed
// instance cannot open at all, because the identity key that authenticates it
// is inside the store (§10).
//
// All of them are created before any is served, so that a caller can export
// SSH_AUTH_SOCK and know everything is there.
func (a *App) Serve(ctx context.Context) error {
	if err := a.Agent.Listen(); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	a.mu.Lock()
	a.serveCtx = ctx
	current := a.core
	a.mu.Unlock()

	// The peer listener binds before the control socket appears, so that
	// anything waiting for the socket can ask where this instance can be
	// reached and get the real answer.
	if current != nil {
		if err := a.startPeer(ctx, current); err != nil {
			return err
		}
	}

	if err := a.Local.Listen(); err != nil {
		return err
	}

	// Both doors are open, and everything that unseals a store at start waits
	// for this before it asks. A daemon that asked first would be a daemon
	// whose control socket did not exist until somebody answered, which makes
	// `ladulas unlock` unreachable exactly when it is the only way in (§14).
	a.markReady()

	a.lifecycle(fmt.Sprintf(
		"agent listening on %s, signing service on %s, peers on %s, store %s",
		a.Agent.SocketPath(), a.Local.SocketPath(),
		describeAddresses(a.PeerAddresses()), StateWord(a.State())))

	errs := make(chan error, 1)

	go func() {
		errs <- a.Local.Serve(ctx)
	}()

	err := a.Agent.Serve(ctx)

	cancel()

	if other := <-errs; other != nil && err == nil {
		err = other
	}

	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// Ready is closed once the local sockets are listening, which is the sealed
// state §10 describes: nothing of the store is live, and Status and Unlock are
// answerable anyway.
func (a *App) Ready() <-chan struct{} {
	return a.ready
}

func (a *App) markReady() {
	a.readyOnce.Do(func() {
		close(a.ready)
	})
}

// startPeer binds and serves the peer channel for a core.
//
// A peer listener that dies later does not take the instance with it. Since M5
// the daemon has to survive its own store being sealed, so "peering is down" is
// an ordinary state to be in and reported rather than a reason to stop
// answering the control socket.
func (a *App) startPeer(ctx context.Context, c *core) error {
	if c.peer == nil {
		return nil
	}

	if err := c.peer.Listen(); err != nil {
		return err
	}

	peerCtx, stop := context.WithCancel(ctx)
	served := make(chan error, 1)

	// The goroutine serves the node it was started for, taken here rather
	// than read from the core when it runs: stopPeer clears c.peer under
	// a.mu, and a read of the field from this goroutine raced that write.
	node := c.peer

	go func() {
		err := node.Serve(peerCtx)
		if err != nil && peerCtx.Err() == nil {
			a.log.Error("the peer channel stopped", "error", err.Error())
		}

		served <- err
	}()

	a.mu.Lock()
	c.stop = stop
	c.served = served
	a.mu.Unlock()

	return nil
}

// PeerAddresses is where paired instances can reach this one.
func (a *App) PeerAddresses() []string {
	node := a.Peer()
	if node == nil {
		return nil
	}

	return node.Addresses()
}

func describeAddresses(addresses []string) string {
	if len(addresses) == 0 {
		return "(peering off)"
	}

	return strings.Join(addresses, ", ")
}

// Reload re-reads the store and the policy, so that a `ladulas keys import` run
// against a live daemon takes effect without a restart.
func (a *App) Reload() error {
	current := a.currentCore()
	if current == nil {
		return ErrSealed
	}

	if err := current.vault.Reload(); err != nil {
		return err
	}

	policy, err := approval.LoadPolicy(a.Config.PolicyPath())
	if err != nil {
		return err
	}

	current.engine.SetPolicy(policy)

	if err := a.Tools.Reload(); err != nil {
		return err
	}

	// A trust record that changed on disk means a link to start or to stop, so
	// telling the daemon to re-read does what it looks like it does.
	if current.peer != nil {
		current.peer.Reconcile()
	}

	// Everything may have moved: the store, the policy, the rules.
	a.hub.TouchAll()

	a.lifecycle("store and policy reloaded")

	return nil
}

// Close releases the sockets, seals the store and closes the audit log.
func (a *App) Close() error {
	var errs []error

	if err := a.Agent.Close(); err != nil {
		errs = append(errs, err)
	}

	a.tearDown(a.takeCore())

	if err := a.Local.Close(); err != nil {
		errs = append(errs, err)
	}

	if err := a.Tools.Close(); err != nil {
		errs = append(errs, err)
	}

	if err := a.Audit.Close(); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// requesterInfo describes this instance to whoever is being asked to approve
// for it. A sealed instance has no identity key to describe itself with, and
// says only that the request is a local one.
func (a *App) requesterInfo() *ladulasv1.RequesterInfo {
	vault := a.Vault()
	if vault == nil {
		return &ladulasv1.RequesterInfo{Local: true}
	}

	return vault.Identity().RequesterInfo(true)
}

func (a *App) signed(req *ladulasv1.ApprovalRequest, key *ladulasv1.KeyRef) {
	if engine := a.Engine(); engine != nil {
		engine.Signed(req, key)
	}
}

// KeyRefs implements agent.KeyStore and localapi.KeyStore. A sealed instance
// offers nothing, which is what makes `ssh-add -l` against it say so.
func (a *App) KeyRefs() []*ladulasv1.KeyRef {
	vault := a.Vault()
	if vault == nil {
		return nil
	}

	return vault.KeyRefs()
}

// Signer implements agent.KeyStore and localapi.KeyStore.
func (a *App) Signer(
	fingerprint string,
) (ssh.Signer, *storepb.StoredKey, error) {
	vault := a.Vault()
	if vault == nil {
		return nil, nil, ErrSealed
	}

	return vault.Signer(fingerprint)
}

// RemoteKeyRefs implements the borrowed-key seam. With the store sealed there
// is no peer channel and therefore nothing borrowed.
func (a *App) RemoteKeyRefs() []*ladulasv1.KeyRef {
	node := a.Peer()
	if node == nil {
		return nil
	}

	return node.RemoteKeyRefs()
}

// RefreshKeys implements the borrowed-key seam.
func (a *App) RefreshKeys(ctx context.Context) {
	if node := a.Peer(); node != nil {
		node.RefreshKeys(ctx)
	}
}

// BorrowedKeys implements the borrowed-key seam: everything paired peers have
// offered, reachable or not (decision N). A sealed instance knows nothing,
// because what it remembers is inside the store.
func (a *App) BorrowedKeys() []*ladulasv1.BorrowedKeyStatus {
	node := a.Peer()
	if node == nil {
		return nil
	}

	return node.BorrowedKeys()
}

// BorrowedKey implements the borrowed-key seam.
func (a *App) BorrowedKey(blob []byte) (*ladulasv1.KeyRef, bool) {
	node := a.Peer()
	if node == nil {
		return nil, false
	}

	return node.BorrowedKey(blob)
}

// RemoteSign implements the borrowed-key seam.
func (a *App) RemoteSign(
	ctx context.Context,
	req *ladulasv1.ApprovalRequest,
	payload []byte,
	wrapSSHSIG bool,
) (*ladulasv1.RemoteSignResponse, error) {
	node := a.Peer()
	if node == nil {
		return nil, errSealedOrNoPeering(a.State())
	}

	return node.RemoteSign(ctx, req, payload, wrapSSHSIG)
}

// Submit implements agent.Approver.
func (a *App) Submit(
	ctx context.Context, req *ladulasv1.ApprovalRequest,
) (*ladulasv1.ApprovalResponse, error) {
	resp, _, err := a.SubmitSigned(ctx, req)

	return resp, err
}

// SubmitSigned implements localapi.Approver, and is where a sealed instance
// refuses to decide anything: there is no identity key to sign a decision with,
// and a decision that cannot be accounted for does not get to be an approval.
func (a *App) SubmitSigned(
	ctx context.Context, req *ladulasv1.ApprovalRequest,
) (*ladulasv1.ApprovalResponse, *ladulasv1.SignedApproval, error) {
	a.poke()

	engine := a.Engine()
	if engine == nil {
		reason := a.noStoreError()

		a.logSealedRefusal(req, reason)

		return &ladulasv1.ApprovalResponse{
			Decision:  ladulasv1.Decision_DECISION_DENY,
			Source:    ladulasv1.DecisionSource_DECISION_SOURCE_ERROR,
			RequestId: req.GetRequestId(),
			Reason:    reason.Error(),
		}, nil, nil
	}

	return engine.SubmitSigned(ctx, req)
}

func (a *App) logSealedRefusal(req *ladulasv1.ApprovalRequest, why error) {
	a.appendAudit(&ladulasv1.AuditEntry{
		Event:     ladulasv1.AuditEvent_AUDIT_EVENT_DECISION,
		RequestId: req.GetRequestId(),
		Request:   req,
		Detail:    "refused: " + why.Error(),
	})
}

func (a *App) appendAudit(entry *ladulasv1.AuditEntry) {
	if err := a.Audit.Append(entry); err != nil {
		a.log.Error("could not write to the audit log", "error", err.Error())
	}
}

// poke tells the idle timer that something happened.
func (a *App) poke() {
	a.mu.RLock()
	activity := a.activity
	a.mu.RUnlock()

	if activity != nil {
		activity()
	}
}
