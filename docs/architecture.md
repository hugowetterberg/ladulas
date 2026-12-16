# Architecture

How Ladulås is built and why it is built that way: the roles instances
play, the process model, every subsystem in the order content moves
through it, the protocol surface, and the record of what was decided and
what was rejected. **This is the design authority — when the code and this
document disagree, the document wins unless there is a concrete reason,
and then the reason gets written down here.**

Ladulås replaces 1Password's SSH agent and git commit signing with a
distributed approval system: desktops and phones approve — and when the
key lives elsewhere, remotely perform — signing operations for each other,
over any network the instances can reach each other on. The name is apt:
Magnus Ladulås put a lock on the barn.

| Document | What it settles |
|---|---|
| [`README.md`](../README.md) | What the repository holds, how to build and run it, every configuration flag, and what is still missing. |
| **`docs/architecture.md`** (this) | How the service is built: roles, process model, subsystems, protocol, and the decisions behind them. |
| [`docs/ops.md`](ops.md) | Running it: dependencies, ports, bootstrap order, failure modes and what to do about each. |
| [`docs/observability.md`](observability.md) | Every metric the daemon and the relay export, and what a change in one means. |

What this document does **not** cover: how to build the tree or configure
an instance (README), what to do when something is broken (ops), or what
any individual metric means (observability). It covers what the things
those documents talk about *are*.

**The section numbers and decision letters are stable identifiers, not an
outline.** Code comments cite them — `§10` appears in over a hundred of
them, `decision P` in fifty — because the reason a thing is the way it is
belongs next to the thing and does not fit in a comment. Sections may
grow, be corrected, or be marked stale; they are not renumbered, and a
decision letter is never reused. New material goes in the section it
belongs to, or takes the next free number.

Sections marked **Decision** keep the option space that was considered,
because the rejected options are the reasoning; §19 is the index of what
was resolved and when. A decision that was later reversed is recorded
where the current behaviour is described, as history, so that the current
reading comes first and the prohibition arrives with the argument that
earned it.

## 1. Problem and goals

1Password currently owns the SSH agent socket and git signing. Its approval
prompt is a local GUI, which makes it impossible to approve operations on a
machine you are not sitting at — a headless box, or a desktop reached over
SSH while away from it.

Goals:

* A desktop application that takes over the SSH agent and git signing roles
  from 1Password, with a local graphical approval prompt.
* The same application able to run headless — and completely keyless — with
  approval and signing delegated to remote peers.
* An Android (later iOS) app that approves, and can itself hold keys and
  sign.
* Desktop-to-desktop approval as well as mobile-to-desktop.
* Rich approval context everywhere: commit message, diff, and repo details
  on desktop *and* mobile.
* **No mandatory infrastructure.** Instances connect peer-to-peer over any
  IP network. Tailscale, push notifications and the tunnel upgrade are
  optional enhancements; nobody is forced to route through infrastructure
  hosted by the author or anyone else.

  This survived the tunnel upgrade (decision AX) because every path that
  depends on a relay has a relay-free alternative where one is needed:
  pairing on a LAN runs over discovery and direct TCP (decision AW), and a
  pair that upgraded to the tunnel falls back to its direct addresses when
  the tunnel cannot be raised. The upgrade is opt-in per instance, and an
  instance that never turns it on never touches a relay. What the upgrade
  adds is reach — a laptop on a café network reaching a desktop at home
  with no tailnet — not a dependency.
* A Go library that lets custom applications participate in the approval
  flow.

Non-goals (at least initially):

* GPG signing. Git is configured with `gpg.format=ssh` everywhere; one
  agent protocol covers both SSH auth and commit signing.
* FIDO/sk-* keys, PIV/smartcard passthrough.
* ~~NAT traversal.~~ **Retired 2026-10-14 by decision AX.** This said:
  "Ladulås does no hole punching and runs no relays; peers must be
  directly reachable, and when they aren't, that is what VPNs (Tailscale,
  WireGuard, …) are for. Krypton died and took every pairing with it
  because its data path ran through the company's AWS account; Ladulås's
  data path is always a direct connection between peers." Two paired
  instances that both opt in now exchange tailcat credentials and can
  reach each other's pinned TLS listener through hole-punching, or
  through a DERP relay when punching fails (§8), so "runs no relays" and
  "always a direct connection" are no longer true of an upgraded pair.

  The Krypton lesson is kept, and is the reason the upgrade has the shape
  it has: **no pairing may die with somebody else's infrastructure.** So
  the tunnel is an upgrade over the direct path and never a replacement
  for it — a LAN pairing never goes through a relay, an upgraded pair
  falls back to its direct addresses whenever the tunnel is down, and the
  relay is Tailscale's public fleet by default only because the
  alternative defaults were worse (§8). A pair whose *only* path is the
  tunnel is as durable as its DERP region, and that is said where it is
  offered rather than hidden (§8, ops.md). The rip-out that tailcat was
  first assessed for — the tunnel as the only transport — was rejected
  for making a relay mandatory on every connection, and must not come
  back without answering that.

## 2. Settled decisions

From the initial discussion:

* **SSH signing only** — no GPG surface.
* **Real remote signing** — when the key lives on the approver, the
  signature is computed there; private keys never move between instances
  as a side effect of using them. The one way key material travels is a
  portable key handed over on purpose, which is a transfer and not a
  signature (decision S, §10).
* **Phones are full peers** — they can hold keys and sign, not just
  approve. Consequence (§10): phone-resident SSH keys are
  `ecdsa-sha2-nistp256`, because Apple's Secure Enclave and Android
  StrongBox only do P-256.
* **Any network, no required infrastructure** — peers connect directly to
  their advertised addresses over whatever IP path exists. Tailscale is an
  optional hardening/reachability layer (§7), used because it's there,
  never required. Two instances that both opt in to the tunnel upgrade
  can also reach each other through tailcat (decision AX, §8), which is a
  second path and not a replacement: the direct one is always kept as the
  fallback. (This said "peers connect directly to configured hosts" until
  2026-10-14, which is still true of every pair that has not opted in.)
* **Push is optional** — a content-free wake-up optimization (§11) with a
  zero-infrastructure baseline (live connections, poll-on-open, Android
  foreground service). No hosted component is ever load-bearing — with one
  exception that is opted into and stated: a pair that has *no* direct
  path and reaches each other only through the tunnel depends on its DERP
  region (decision AX, §8). Every other pair, upgraded or not, keeps
  working when every hosted component is gone.
* **Policies + prompt** — per-key/per-peer rules (auto-approve, TTL
  grants), everything audited.
* **First decision wins** — requests fan out to all eligible approvers;
  the first approve/deny settles it and other prompts are cancelled. A peer
  reporting that it has nobody to ask is not one of those, and does not
  settle anything (decision AC, §9).
* **iOS first** (the Apple developer account is in place; everything
  builds Mac-less on macOS CI runners), Android later on the same core.
* **A rich signer binary** — `ladulas-sign` replaces `ssh-keygen` as
  `gpg.ssh.program`, so git approval prompts show the commit message, repo,
  and diff (§5).
* ~~**The rich viewer runs on mobile too** — one shared webview-hosted
  viewer bundle across desktop and mobile (§12).~~ **Narrowed
  2026-12-08**: the desktop draws itself in Fyne (decision BB), and the
  bundle is the phones' diff pane (§12).
* ~~**Project publishing** — requesters can proactively publish a project's
  markdown documentation to approvers, browsable from the approval UI.~~
  **Removed 2026-12-07** (§6): a project's documentation will reach an
  approver through sync rather than through a channel of its own.

## 3. System overview

### Roles

Every instance is the same protocol peer; behaviour differs by
configuration, not by kind:

* **Requester** — an instance where an SSH auth or git signing operation
  originates. May hold the relevant key locally (needs approval only) or
  not (needs remote signing).
* **Approver** — an instance trusted to approve a requester's operations.
  Approval direction is chosen per pairing: mutual or unidirectional.
* **Key holder** — an instance that holds a private key and is willing to
  sign with it for paired requesters. Approving and holding keys usually
  coincide, but a keyless GUI instance that only approves is valid, as is
  a headless key holder that requires a third instance's approval to use
  its keys.

A headless requester can be completely keyless: its agent lists keys that
live on its paired key holders and forwards sign requests to them.

### Components

* **The core library** — `internal/*`, implementing identity, trust store,
  transport, protocol, approval engine, agent server and key store. Every
  binary below is a consumer of it, which is what keeps the API honest; a
  mobile core is a consumer too, through its gomobile shell (§12).
* **`ladulasd`** — the daemon, and **the instance**: the SSH agent, the
  control socket, the approval engine, the peer channel and the store key.
  What runs under a systemd user unit on a desktop as well as on a
  headless box, since decision Z made the desktop a client of it rather
  than a second one. It starts the sync process and the broker as its own
  children, from its own executable (decision BO, below), so the one unit
  is the whole of it.
* **`ladulas`** — the desktop application *and* the management CLI in one
  binary, a client of a running instance either way (decision Z).
  `ladulas gui` is the desktop application — the tray icon, the queued
  prompt popups and one application window with a sidebar in it
  (decision AA) — and needs a build that has a GUI in it
  (`-tags gui`, Fyne since decision BB); it holds no keys, serves no agent and draws
  what the daemon tells it over the control socket. `ladulas agent` is the
  one verb that still *is* an instance: the same daemon with a terminal
  for a prompt, for a box with no systemd. Every other verb is a thin
  client of the same socket (§14), and with no verb at all it prints the
  usage and starts nothing (decision Y). The two are one binary because
  the CLI and the GUI are peers rather than primary and afterthought.
* **`ladulas-sign`** — `ssh-keygen -Y sign` CLI-compatible signer binary
  for rich git signing prompts (§5).
* **`ladulas-relay`** — the optional wake-up relay: platform push
  credentials and device tokens keyed by opaque instance ids, sending
  "something is pending" and nothing else (§11). Nothing depends on it.
* **Ladulås mobile** — iOS today (a SwiftUI shell over the gomobile core),
  Android with M10. Approval prompts, key generation in hardware, remote
  signing.
* **The viewer bundle** — one small HTML/JS bundle, `viewer/`, that the
  phones open for a request's diff while drawing the rest natively (§12,
  decision O). It rendered the desktop's cards and every desktop screen
  until decision BB.

### Process model

What the daemon starts, in the order it starts it. Everything here is one
process — the processes it starts beside it are decision BO's, below, and
share none of this — and there is no leader election and no work queue,
because an instance serves one account on one machine.

* **The outer half exists from start-up** and does not depend on the store:
  the audit log, the agent socket, the control socket, and the lock state
  itself. This is what makes a sealed instance answerable (§10, §14).
* **`App.Serve` binds the agent socket, then the peer listener, then the
  control socket, and only then marks the instance ready** — one goroutine
  per socket, and the ready signal is what anything unsealing at start
  waits for. The order is load-bearing: a peer listener that binds after
  the control socket would let something ask where this instance can be
  reached and get an answer that was about to change.
* **One goroutine per accepted connection**, on all three sockets. An SSH
  agent connection is served for its lifetime because the session-bind list
  is per connection (§4).
* **The passphrase prompt runs in a goroutine of its own** and races the
  control socket deliberately; whichever unseals the store first withdraws
  the other (§14).
* **The peer node adds three kinds of goroutine** when the store is
  unsealed and peering is on: the listener, one link per paired peer that
  can be dialled — each holding a presence stream open and reconnecting on
  a backoff that starts at a second and stops doubling at a minute — and
  the convergence loop, which is what makes a pairing resumable and a
  queued key handover eventually delivered.
* **With the tunnel upgrade on (decision AX), the node also runs the
  long-lived tailcat server** — a whole network stack of its own:
  magicsock, a WireGuard engine, gVisor's netstack, a DERP connection and
  their goroutines — and a second accept loop serving the peer handler
  through it. It is started in the background when the node starts
  serving, and nothing about it is offered until it is up: the server
  first, so its address is known; the allowlist rebuilt from the trust
  records and pending pairings; then the address published by being what
  every carrier offers. That mirrors the rule above that the listener binds
  before the control socket reports ready, so that "where this instance can
  be reached" is never answered before it is settled. It is not started in
  line ahead of the links, as it first was, because a first region pick can
  take half a minute and the links and listener should not wait on it. A
  server that cannot start keeps retrying on the links' backoff and costs
  nothing but the tunnel meanwhile.
* **And it raises clients to peers' tunnel servers (decision AY)**, each a
  whole network stack of the same kind: one per link, for as long as the
  link lives — a mutual pair has one in each direction — and one per peer
  the dialer calls back, raised on demand and closed by a reaper goroutine
  when nothing has used it for five minutes. A raise is always a goroutine
  of its own, in the background; no call waits on one.
* **While a pairing screen is open, a DNS-SD responder** announces it, and
  while an "Add a machine" screen is open a browser lists what is
  announced (decision AW).
* **And, with the tunnel up, a pairing server for that screen (decision
  AZ)** — a second tailcat server with keys of its own, the same whole
  network stack again, serving the PIN exchange and nothing else through
  one more accept loop, and a goroutine that closes it: a grace after the
  exchange that spent the code has answered, when the window stops
  admitting anybody, or at its five minutes. It is started before the code
  goes on screen, bounded at eight seconds, because its address is part of
  the code — beside the DNS-SD announcement rather than after it, so the
  code waits for the longer of the two and not their sum.
* **The lock-trigger watcher** is a goroutine over logind's system bus
  (suspend, session lock) plus an idle timer where one is configured, and
  it is what turns those events into soft locks or seals (§10, decision J).
* **The debug listener** is one more goroutine when an address was named
  for it, and it is the only one that can fail without the instance
  noticing (§14).

**Sealing destroys the inner half rather than flagging it.** The engine,
the vault and the peer node — links, listener,
convergence loop, the DNS-SD responder and browser, and the tailcat servers
with them — are built by unsealing and dropped by sealing, which is what
makes "the DEK is not in memory" a statement about the process rather than
a hope. The sockets and the audit log outlive it. The tunnel's order on the
way down is the pairing server, then clients, then the long-lived server
(§8, decision AZ): the server that admits anybody goes first, the links and
the dialer, which are what raise clients, stop and hang up next, and an
instance that claimed to hold nothing usable while keeping a DERP presence
and live WireGuard sessions would be lying. A pairing screen open at seal
loses its pairing server with the rest; its PIN stops working because the
node that held the window has gone.

The relay's process model is one sentence: an HTTP server, a debug server,
and no background work at all. It holds its device registrations in memory
behind a mutex and rewrites one file when they change.

### ladulasd starts its own children — **Decision BO** (2026-12-11)

**One unit, `ladulas.service`, and one binary.** `ladulasd` starts the
processes it needs by running its own executable again in a hidden child
mode (`ladulasd child <name>`), and talks to each over that child's
standard input and output. It is meant to feel like one process while
keeping what decision Z bought: separate address spaces, so that the
process holding the store key shares memory with nothing that parses what
peers send or runs what somebody else asked for.

**The executable is `/proc/self/exe`**, not a path: a child is always the
build its parent is, even after `make install` has replaced the file on
disk, so a parent and a child cannot be different versions. The hello
checks the version anyway, and a mismatch is a blocked child rather than a
restart loop. Outside Linux it is `os.Executable()`.

**The channel is a yamux session on the pipe pair, with HTTP/2 and
Connect on top** (`internal/child`). Either side opens streams; the first
byte of a stream names which of the other side's listeners it is for —
`s` for supervision, which only the parent calls, and `c` for each side's
services to the other. On each listener is an `http.Server` speaking
HTTP/1.1 and HTTP/2 with prior knowledge, which is what the unix sockets
it replaced spoke, so the Connect handlers and clients that served and
called those sockets serve and call the streams unchanged, bidirectional
streams included. Rejected:

* **A framed protocol of our own** — length-prefixed protobuf with request
  ids — is a second RPC layer beside Connect, and everything that crosses
  the channel is already a Connect service with streams in it; it would
  have meant rewriting those services' plumbing rather than moving it.
* **One HTTP/2 connection on the pipe** carries calls one way only: the
  parent calls the child's services and the child calls the parent's, and
  HTTP/2 has no server-initiated requests. Two pipes would do it at the
  cost of a fourth and fifth file descriptor for every child and a
  convention about which is which.
* **Connect over an in-process `net.Conn` per stream** is what yamux
  gives, with flow control per stream, which is what keeps a bulk sync
  transfer from starving a heartbeat on the same pipe. yamux is HashiCorp's,
  under MPL 2.0, and the transport go-plugin runs gRPC over in the same
  shape; its stream window is raised to 4 MiB because a pipe has no
  latency to hide and sync moves whole trees.

**Supervision is `ChildService`**, which every child serves: `Hello` (the
version and which child), `WatchHealth` (a stream of the child's state,
now and at every change), `Heartbeat` and `Shutdown`. A child reports
`starting`, `waiting` (for something that will come, such as the unlock),
`ready`, `degraded` or `blocked` — the states that were exit status 3 under
the old units, where restarting cannot help and a person has to act: the
reason says what to run. The supervisor adds `restarting` and `stopped`.
It calls the heartbeat every five seconds and takes a child that has not
answered for thirty for hung; a child that ends or hangs is started again
after a backoff that starts at a second and doubles to a minute, and a
child that ran for a minute starts the count again. **A blocked child is
stopped and not started again** until somebody runs `ladulas child start`
— which is how a disabled old unit is acknowledged without
restarting `ladulasd`, which would seal the store. `ladulas child stop`
holds one stopped. The parent never dies because a child did: a child's
end is a state in `ladulas status`, `ladulas doctor`, the tray (its own
rank, below a sealed store and above sync's news) and the window's
settings page.

**A child's standard error is its log**, JSON lines that the parent reads
back into records: under systemd onto the journal's native protocol with
the child's own `SYSLOG_IDENTIFIER` and pid, so `journalctl --user -t
ladulas-sync` still finds sync and `journalctl --user -u ladulas` finds
everything, structured fields intact; otherwise into `ladulasd`'s own log
with the child's name on each line. A line that is not the logger's — a
panic — is copied as a warning, and the last of them is what `status` says
a child ended with. **The parent never stops reading it.** A line over a
megabyte is cut short and the rest of it read and dropped: the first
version read it with a `bufio.Scanner`, which gives up at a line that
long, and a child whose standard error nobody reads blocks on its next
log line for good once the pipe fills — while its heartbeat, which logs
nothing, goes on answering, so the supervisor never noticed. The line a
status keeps is made valid UTF-8 and cut to a kilobyte, because the status
is a protobuf message and one stray byte in a string field fails the whole
of `ladulas status`. The read end is closed once the child has ended,
whether or not a grandchild still holds the write end.

**What a child gets is its pipes and an environment.** Nothing else is
open in it: Go opens every descriptor close-on-exec, and the child moves
the channel off descriptors 0 and 1 at once, pointing them at `/dev/null`
and standard error, so that a stray write or a program it runs cannot land
in the middle of a frame. The environment is `ladulasd`'s, which under the
unit is the operator's — the broker runs published commands with it, as
it did under a unit of its own — less systemd's handles on the main
process (`NOTIFY_SOCKET`, `LISTEN_*`, `WATCHDOG_*`, `JOURNAL_STREAM`), plus
the control socket and configuration directory the instance actually uses,
so a scratch instance's children never land in the user's runtime
directory. No child is ever handed the store key or a private key: a child
is a fresh exec, not a fork of an unlocked heap, and `PR_SET_DUMPABLE`
stays on the parent, which also keeps a child — the same uid — from
attaching to it. Children start before the unlock and wait for it where
they need it. On Linux a child is sent `SIGTERM` if its parent dies
without stopping it, and every child also stops when its channel closes.

**What rides the channels is everything that went between `ladulasd` and
a child over a socket.** The children are `ChildSpecs`' list:

* **The sync process** (`ladulasd child sync`, §8). Its channel carries
  the sync route — `WatchSyncPeers`, `DecideGitHold`, `DecideRuleProtect`
  and the calls to peers it names in `Ladulas-Sync-Peer` — one way, and
  the peers' calls `ladulasd` has admitted the other. `sync-route.sock`
  and `sync-peer.sock` are gone; `sync.sock` and `sync-mcp.sock` stay,
  because the command line, the window and agents are their clients.
  **An instance off the default data directory starts no sync process**
  unless `LADULAS_SYNC_STATE_DIR` names a state directory of its own. The
  sync state lives under `$XDG_STATE_HOME` whatever `--data-dir` says, so
  a scratch `ladulasd` started one on the user's real folders: mostly it
  lost the database's lock and restarted forever, and while the real one
  was held stopped for a migration it would have won, syncing the user's
  folders under the scratch instance's identity. Naming the default
  directory does not count as one of its own.
* **The broker** (`ladulasd child broker`, decision BD). Its channel
  carries `ladulasd`'s side of the control service that the broker calls —
  `RequestDecision`, `Status`, `RemoteExec`, `RemoteMCPSession`,
  `MCPToken` and `SaveMCPToken`, and nothing else: the channel answers only
  those, and drops a `Ladulas-Peer` header, where the control socket it
  used before answered anything a process of this user may ask, remote
  administration included — one way, and an agent machine's `Exec` and
  `MCPSession` that `ladulasd` hands it (decision BE) the other, which
  went to `broker.sock` before. `broker.sock` stays for its clients:
  `ladulas exec`, `ladulas commands list` and the `ladulas mcp serve`
  shims. It finds the sync process on `sync.sock`, as `ladulas exec`
  does: that socket is a client's door, and the broker is one of its
  clients.

Client-facing sockets stay sockets; only the doors between `ladulasd` and
its own children moved, which is what takes away a socket any process of
this user could open and be carried out as this instance.

**A call from a child is named as that child's process.** The control
socket names a caller from `SO_PEERCRED`; the channel has no socket, so
the supervisor reads the child's pid's `/proc` entry once and puts it in
every call's context, and a decision a child asks for says which process
asked as it did before.

### Connectivity model

Peers connect directly to each other, addressed as `host:port` (DNS names
fine), over any IP path — LAN, VPN, tailnet, or the open internet. The
app-level channel (§8) provides mutual authentication and end-to-end
encryption, so the network is never trusted, whatever it is.

Two instances that have both opted in to the tunnel upgrade (decision AX)
have a second way to reach each other: through tailcat, which punches a
direct UDP path when it can and relays through DERP when it cannot. It
carries the same pinned TLS as a direct connection and is not trusted any
more than the network is. It is a path, not an address (§8): it is never
written into a record's address list, and the direct addresses stay as the
fallback. Which of the two carries traffic is decided per peer, by a
precedence and not by a preference for the tunnel (decision AY): a tunnel
with a punched direct path, then direct TCP, then a relayed tunnel.

Desktops listen and accept peer connections. **Phones never listen** —
they always dial out, triggered by a wake-up push (optional), by the user
opening the app, or on Android by a persistent foreground-service
connection. This sidesteps iOS's prohibition on background listeners
entirely and makes the phone story identical on both platforms:

```
requester desktop ──(optional wake-up: relay ▸ FCM/APNs/UnifiedPush)──▶ phone
       ▲                                                                 │
       └────────────── phone dials requester directly ◀─────────────────┘
```

(The phone dials directly today. The core can carry a phone on the tunnel
as a client only (decision BA): `pkg/tunnel` opens a tunnel with a client
key and no server, and its offer names that key and no address, so "phones
never listen" holds at the tunnel as well as at the RPC layer. Using it is
the apps' change, and until a device has run it the phone dials directly.
It used to wait on a device run of a `gomobile` build that could not have
carried tailcat at all, because the engine was `internal/tunnel`.)

When the approver is a desktop, or a phone that already has a live
connection (foreground app or foreground service), the request goes
directly over the existing channel and no wake-up is involved (Home
Assistant's "local push" model).

M6 made the consequence explicit rather than implied. A requester fans a
request out to every approver it has, and there are two ways of reaching
one: dial it, or hold it until it comes. Which one a peer gets is decided
by whether it is **dialable** (`trust.Dialable`), and a phone never is,
because it never listens. So a phone gets an **inbox** — the
request waits at the requester for exactly as long as somebody is blocked
on the answer, the phone collects it when the app opens, and posts back
the same signed artifact a dialled approver would have streamed. Nothing
is stored and nothing outlives the request: a phone that opens the app an
hour later finds an empty inbox rather than a commit nobody is making any
more.

Until 2026-10-14 the rule above read "decided by whether it advertised an
address at pairing time". It now reads **a record that carries a direct
`host:port`, or a tunnel offer naming a server in a version this instance
speaks** (`trust.Dialable(record, ours)`, decision AY). A desktop reachable
only through its tunnel is then a machine that listens, not a phone, and
gets a link rather than an inbox. Whether the offer has aged out is a
reason a client is not raised and is deliberately *not* part of the rule:
deciding link-or-inbox on it would move a peer between the two every time a
beat aged an offer out. Whether this instance has a tunnel at all, and
whether the versions meet, *are* part of it, and that is a correction.

The tunnel clause was first written to read the offer alone, and was switched
off (`trust.tunnelDialling`, a constant that was false) in the step that
introduced the offer, because it had been a bug with a victim: an approver
with no peer listener is a collector, one that turned the upgrade on still
started its server and offered its address, and its requesters' `Reconcile`
moved it from its inbox to a link — a link that could never connect, since
links then took the direct path only. From that beat on, that approver was
asked nothing at all. **A path counts towards dialable when something can
take it, not when it is announced.** When links learned to dial over the
tunnel (decision AY) the clause was switched on, and the same sentence
decided its shape: a requester with the upgrade off, or on a tunnel version
the collector does not speak, cannot take that path either, and reading the
offer alone would have brought the bug straight back for exactly those
requesters. So the rule takes this instance's version, the constant is gone,
and turning the upgrade on or off reconciles. A pending pairing is dialable
by the same rule (`trust.PendingDialable`, with this instance's version)
since the pairing server (decision AZ), which is how a pending pairing is
born with no direct path between its two sides: the convergence loop probes
its addresses, takes one that answers, and otherwise settles through a
client raised for the call against the long-lived server its offer named.
Until then a pending pairing was dialable by its addresses only, because
nothing could produce one that was dialable any other way, and counting a
tunnel the settle path did not take would have made a pending peer neither
dialled nor waited for.
What changed is where the question
is asked. It used to be asked as `len(Addresses) > 0` in every place that
needed it — the link-or-inbox choice in `Reconcile`, the pairing convergence
loop, key handover, delegated-grant reporting, collection, the agent's
collecting holders and the state pill (§7) — and each of those is a place a
path to a peer that is *not* an address (§8, "A path is not an address")
would have been taken for a phone: given an inbox, woken instead of dialled,
and never reached. It is one predicate now, on a trust record and on a
pending pairing (`trust.PendingDialable`), and a path kind that is not an
address makes a record dialable by adding its own clause to it; nothing that
chooses between dialling and an inbox has to learn about it. **What must not
come back is a caller testing the address list for dialability**: the list
answers "where can a direct dial go", which is a narrower question.

## 4. SSH agent integration

Verified mechanics (against git master, openssh-portable, and
`golang.org/x/crypto` v0.54.0):

* The agent implements `agent.ExtendedAgent` — `SignWithFlags` is required
  (a plain `agent.Agent` silently drops the `SSH_AGENT_RSA_SHA2_*` flags,
  breaking RSA), and `Extension` is how `session-bind@openssh.com` arrives.
  Served with `agent.ServeAgent` per accepted connection.
* Sockets: unix socket + `SSH_AUTH_SOCK` on Linux/macOS. On Windows, claim
  the named pipe `\\.\pipe\openssh-ssh-agent` (via `Microsoft/go-winio`),
  exactly as 1Password does — Win32-OpenSSH finds it with zero config; the
  built-in "OpenSSH Authentication Agent" service must be disabled.
  git-for-windows users set `core.sshCommand` to Windows OpenSSH (same
  documented setup as 1Password's).
* **Git signing needs no signer binary to function**: with
  `user.signingkey` set to a literal public key (`key::…`), git runs
  `ssh-keygen -Y sign -n git -U -f <tmp-pubkey> <payload>`, and `-U` makes
  ssh-keygen sign via the agent. A pure agent covers commit signing;
  `ladulas-sign` (§5) is an enrichment, not a requirement.
* **Request classification is unambiguous.** A git/SSHSIG signing payload
  starts with the raw bytes `SSHSIG` (then namespace `"git"`, hash
  algorithm, and the message *digest*); an SSH auth payload is the
  RFC 4252 §7 blob (session ID, `SSH_MSG_USERAUTH_REQUEST`, username,
  service). Anything that parses as neither is denied by default.
* **There are two authentication methods, and the second is the usual one.**
  RFC 4252 §7 names the method `publickey`; OpenSSH ≥ 8.9 negotiates
  `publickey-hostbound-v00@openssh.com` whenever the server also has it,
  which in practice is nearly every server — GitHub included. The blob is
  identical with the **server's host key appended** (documented in
  OpenSSH's own `PROTOCOL`). An agent that knows only `publickey`
  classifies ordinary logins as opaque and denies them, and the symptom is
  `sign_and_send_pubkey: … agent refused operation` — which says nothing
  about why. Dogfooding found it that way; the audit entry naming the
  method is what turned it into a sentence.

  The extra field is worth more here than in OpenSSH. It puts the
  destination **inside the bytes being signed**, so it is not something
  the requesting machine says about a request — which makes it the one
  piece of §5's context that needs no "the approver's UI marks this as the
  requester's word". A key holder deciding a borrowed login parses the
  host key out of the payload itself, and a requester whose claimed
  destination is a different key is refused rather than shown to somebody
  (§15). The known_hosts *name* is still the requester's word, because
  known_hosts is on the requesting machine; it is only ever displayed
  beside a fingerprint that has been checked against the payload.
* **SSH auth prompts get host context from the payload first, and from
  `session-bind@openssh.com` otherwise**:
  OpenSSH ≥ 8.9 clients send the server's host key, session ID, and the
  server's signature over it before requesting identities — verifiable, and
  matchable against `known_hosts` for a display name. The agent keeps an
  ordered binding list per connection (forwarded hops arrive as additional
  binds with `is_forwarding=true`) and correlates auth-blob session IDs
  against it. Non-OpenSSH or older clients never bind; policy decides how
  to treat unbound sign requests (default: prompt, marked "unknown
  destination"). A binding is verified but travels *beside* the payload,
  which is why the hostbound host key wins when there is one: the
  difference is invisible on the machine that made the connection and is
  the whole question on a phone deciding for it. The binding list stays the
  path — it is what says a request came through a forwarded hop — and it is
  what answers when the payload names nothing.
* **Forwarded-agent requests always prompt**, regardless of auto-approve
  policies (Bitwarden's rule, and the right one: a hostile remote host
  holding the forwarded socket can send arbitrary well-formed requests).
* **Key management goes through Ladulås itself, and `Add` is not key
  management** (decision AU). `Lock` and `Unlock` fail: the store's lock
  state is not the agent's to change. `Add` is accepted, and what it
  accepts is a *parked* key — a credential the calling program minted,
  owns and will replace, held in this process's memory for as long as the
  program asked and written nowhere (§10). `Remove` drops a parked key and
  refuses a managed one; `RemoveAll` drops every parked key, leaves the
  managed ones standing, and reports success because the wire has no
  partial-success byte. Until 2026-09-29 every one of these failed, and
  the way it failed is the argument: `SSH_AGENT_FAILURE` is a bare byte,
  so the refusal reached nobody, and Teleport's `tsh` — which parks the
  certificate it just minted on every login, `--add-keys-to-agent=auto`
  — treated it as fatal for the whole command, `tsh version` included.
  The proxy-to-a-second-agent arrangement this bullet used to float, for
  coexistence during migration, is rejected in §10: it solves the error
  and gives up the entire point of having one agent.
* **The identity list is what can sign, not what exists** (decision N).
  Keys borrowed from a paired holder are advertised only while that holder
  is reachable and still offering them. Every other surface — `ladulas
  keys list`, the desktop window and the phones — lists them whether or not the holder is there,
  because a person looking for a key wants to know where it is; the agent
  protocol has no way to say "this one is unavailable", and ssh would
  spend one of the server's `MaxAuthTries` on it and fail with a sentence
  about authentication rather than about a phone. A *sign* request naming
  a borrowed key is still answered, and fails naming the holder (§8) —
  that path resolves a key by blob and does not go through the list.
* **One identity per key, however many machines hold it.** A portable key
  living on two holders is ordinary — decision S hands one to a phone on
  purpose, and §10 has the copy here winning over a peer's — but the agent
  protocol has no notion of "the same key, elsewhere", so a second entry is
  simply the same identity again. ssh tries each one it is handed in turn,
  so the duplicate spends one of the server's `MaxAuthTries` proving what
  the first attempt already did. The list was deduplicated against the keys
  held here and not against the rest of it, so a key two *peers* both
  offered appeared twice; it showed up the first time a second holder was
  lent a key the phone already had. Which holder signs is not decided by
  the list — a sign request resolves by blob (§8) — so collapsing the
  entries settles what ssh is told and nothing else.

* **A key is advertised because its holder says it may be** (decision T).
  The list is not everything that can sign either. Every key carries one
  setting for whether it belongs in an agent's identity list, kept where
  the key is and travelling with the public half to whoever borrows it. A
  key with it off is still a key: it signs when something names it,
  `user.signingkey` and `ssh -i` included, and no permission changed. It
  is simply not one of the identities ssh is handed and told to try in
  turn — which is worth having because ssh does try them all, and a phone
  lending four keys can put the interesting one after the server's
  `MaxAuthTries` has run out.
* **Reachable includes wakeable** (decision T). A phone holds keys and
  never listens, so "advertised while the holder is reachable" would have
  meant "never" for the holder that most needed it. A holder that collects
  counts as reachable when something will tell it there is something to
  do: a poll it is holding open, or a wake-up route it has announced
  (§11). The signature that follows is parked and pushed exactly as an
  approval is (§8). An ssh login is the one operation here with somebody
  else's clock on it — sshd closes the connection after `LoginGraceTime`,
  two minutes by default — so for authentication the wake-up is the
  mechanism rather than an optimization on poll-on-open, and a holder with
  no route is not advertised at all.

* **A public key can be offered without signing anything**, and that is
  what makes a promise askable before the login it is about (decision AO).
  RFC 4252 §7's request carries a `has_signature` boolean; with it false
  the client is asking whether a key *would* be accepted, and a server that
  would accept it answers `SSH_MSG_USERAUTH_PK_OK`. ssh uses it on every
  login to avoid spending an agent signature on a key the server does not
  want, and `ladulas ssh-grant` uses it for the same reason turned around:
  it is how the command learns which of several identities the server
  accepts without raising the approval it is trying to ask for in advance.
  `internal/sshprobe` is the implementation, and it never signs — the
  server-side test counts signatures and fails on one.

An SSH auth prompt can therefore say:

> **SSH login** as `hugo` to `bastion.example.net`
> (host key `SHA256:…`, matched known_hosts entry; via 1 forwarded hop)
> using key `work-ed25519` — requested by `builder` (headless)

A plain-agent git signing prompt can only say "sign git object
`sha512:…` with key X" — the agent sees a digest, not the commit. Hence:

## 5. `ladulas-sign`: rich git signing prompts

`ladulas-sign` implements the `ssh-keygen -Y sign` CLI contract
(`-Y sign -n git -f <keyfile> [-U] <payload-file>`, write `<payload>.sig`)
and is configured as `gpg.ssh.program`. Unlike `ssh-keygen` it talks to the
local Ladulås instance directly and attaches context:

* **From the payload file**: git hands the signer the *full commit or tag
  object* — tree, parents, author, committer, timestamps, and the complete
  message. Parsed and attached, not hashed away.
* **From the environment**: the signer runs inside the repo, so it collects
  the repo path, `origin` URL, branch, and a diffstat
  (`git diff <parent> <tree>`), with the full diff available on demand when
  the approval UI asks for it (capped; large diffs truncate with a note).

The approval prompt for a commit then shows repo, branch, author, message,
and diffstat, with drill-down to the diff on the approving device — desktop
or phone, from the same parsed diff (§12). Fallback remains stock
`ssh-keygen -Y sign -U` against the agent socket on machines where only
`SSH_AUTH_SOCK` is configured — same keys, poorer prompt.

**Hand-over is for the command lines git builds, and only those**
(decision AI). Every one of them names an operation with `-Y` — `sign` when
git wants a signature, `find-principals` and `verify` when it is checking
one — so anything reaching this program without a `-Y` was typed by a
person, and passing it on is the wrong reflex: `ssh-keygen` with no
operation flag *generates a key*. `ladulas-sign -h` therefore opened a
prompt to write a new private key into `~/.ssh` instead of saying what the
program was, and `-help`, which getopt reads as `-h -e -l -p`, opened one
to change the passphrase on an existing key. A command line with no `-Y`
now gets the usage: exit 0 when it is a help request, exit 1 and a sentence
naming what was refused otherwise. Everything git constructs is untouched.

Design detail: `ladulas-sign` submits the *raw payload* plus context; the
signing instance recomputes the SSHSIG wrapper itself. The context is
display metadata, and the approver's UI marks it as such — the payload is
what gets signed; the context rides along unverified (it originates on the
requesting machine, which is exactly the machine we distrust when it's
headless). Mitigation: the approver independently verifies that the
context's claimed commit matches the payload it is about to sign (it has
the full object, so message/author shown are provably what is signed; only
repo/branch/diff remain requester-asserted, and are labelled so in the UI).

**The verdict has to reach the screen that shows it, and for a while on the
desktop it did not.** The engine checks the object before it serializes a
request, so that the verdict is in the bytes the approval's digest covers
(§9). A request raised here is serialized after that, and the window drew
those bytes. A request that came from a peer is different: it brings its
own bytes, and the digest has to stay over them so that the requester can
check the answer against what it sent. So the desktop window drew the
*requester's* serialization, with the requester's parse and verdict in it
or none at all. A key borrowed from this machine (decision T) showed up as
"not checked" with no message, author or subject. On the requesting side
`signRemotely` never runs its own engine, so it never parsed anything,
while the holder's engine had in fact checked the commit and approved it.
Worse, a requester that sent a parse of its own choosing marked verified
had that parse drawn under the verified banner, while the holder signed the
real payload. That is the attack this section exists to stop, reopened by
the one front end that lives in another process (decision Z). The phone,
the console and the bridge were never affected: they render the request
object the engine holds.

So `approval.Request` carries two serializations. `Body` is what the digest
covers, and `Display` is the request as this instance decided it. The two
are the same bytes for a local request, and the control socket's
`WatchApprovals` sends `Display`. **Do not send a front end `Body`** on the
grounds that the card should be drawn from the bytes the digest covers.
That was the old reasoning, and it was only true of local requests. The
answer is bound to the prompt by its token (decision AM), not by those
bytes.

**How the card marks a claim.** Each row that is the requester's word, and
for a commit that was not checked each row parsed from it, carries a small
amber triangle with the reason in its tooltip. That used to be a sentence
after each such value, "— reported by the requester", plus a red banner for
an unchecked commit. On top of that the prompt's own warning said the same
thing, so a card from another machine led with two alarms. Those were
followed by a column that was half disclaimers, and the commit ended up off
the screen. A commit that was not checked is not, on its own, alarming: there
was no object to check, and it gets the marker rather than a banner. A
check that *failed* still gets a banner, though it is only ever read in the
record of the decision: a mismatch is a hard denial and is put to nobody
(§9). The title leads with which machine asked and in which repository,
"Git signature for buildbox in ladulas", because that is the question a
popup is answering before any of its rows.

## 6. Project publishing and doc browsing

**Removed 2026-12-07.** Nothing in Ladulås publishes a project or browses
one any more. The section keeps its number because a hundred comments and
decision rows cite it, and what follows is the history: what the feature
was, what it cost, and what must not come back.

**What it was.** A requester could mark a project as published to the
peers that approve for it, by hand (`ladulas projects publish`, or a sheet
in the desktop window) or automatically for any repository it asked for a
signature in. An approver could then browse that project's documentation
— from the page of the peer that published it, or from a link on the
approval card asking it to sign something in it, which carried a staleness
label saying whether the pages it held were read at the commit the change
was built on. Over its life it grew into a second file-distribution system:

* **publishing as a state rather than an action** (decision Q): marking a
  project sent nothing, an approver listed directories a page at a time,
  searched by filename and fetched what it opened, and kept what it had
  read in a cache sealed with the store key, so a page read once stayed
  readable with no signal;
* **a per-kind policy** (decision AP): every file kind carried three
  answers — whether it was *served*, whether it was *pushed* ahead of
  anybody asking or pulled when opened, and what *versions* were kept (the
  commits that touched it, plus the working-tree states since the last
  one, captured by a filesystem watcher). Markdown was served, pushed and
  snapshotted, and nothing else was served at all. An `EventService`
  stream told an approver when a document changed, and a sync loop pulled
  it;
* **the doc browser** on the desktop and on the phone: a markdown renderer
  in the shared bundle fed blocks parsed in Go, a file picker, an outline
  and in-document search, a version clock and a changes panel comparing a
  document against an earlier state of it — and on iOS a SwiftUI browser
  around a document-only webview pane (decision R).

The safety rails were sound and are worth remembering for whatever takes
its place: paths confined with `os.Root` on the serving side and checked
again on the reading side, caps on every listing and every file, markdown
parsed in Go so that the bundle had no parser in it, and every byte of it
labelled requester-asserted context rather than evidence.

**Why it went.** It was a second mechanism for moving a project's files
between the same machines. The tools being merged into Ladulås include
psync, which already keeps a project's working tree in step between
machines, with conflicts, ignore rules and a trash. Publishing duplicated
that job with its own wire protocol (`ProjectService`, `EventService`),
its own cache, its own watcher, its own version store and its own
staleness rules, and every one of those was a second answer to a question
sync answers anyway. Its replacement is a sync replica: an approver,
phones included, holds a project's documentation because it syncs a
copy of the project filtered to `*.md`, and reads it from local disk.
A desktop that syncs a project has all of it already; a phone is a
read-only replica (decision BL, §8). Between 2026-12-07 and 2026-12-10 a
phone had no way to read a project's documentation at all, which was
accepted.

**What must not be reintroduced** is publishing under another name
alongside sync: a second channel that sends a project's files to an
approver, a second cache of them, a second watcher deciding what changed,
or a second notion of which version is current. If documentation reaches
an approver it reaches it through the sync replica, and anything that
needs a project's files on another machine asks sync for them.

**What stayed.** The repository facts a signing request carries — path,
origin, branch, the commit's parse and its diff — are §5's and did not
change; only the project identifier derived from them, which existed to
link a card to a publication, is gone. `GitContext` field 6, the store
document's fields 8 and 14, `InstanceLocations` field 4,
`AnswerApprovalRequest` field 6 and `AuditEntry` field 14 are reserved.
An existing store still opens: the keystore drops the two retired fields
when it reads the document, so the next write leaves them behind. The
audit log reads lines that carry the old `projectShown` panel by ignoring
fields it does not know. The daemon removes the `projects` and `versions`
directories it kept under the data directory, which held sealed pages and
working-tree snapshots that nothing can read any more.

**Decision F — publication model** (resolved 2026-08-08):

* **F1 — snapshot push.** Publishing sends the doc set to approvers, who
  store it.
* **F2 — live pull.** Approvers fetch tree and files from the requester
  on browse.
* **F3 — snapshot + live refresh.** Publish pushes a snapshot; the viewer
  refreshes files on demand while the requester is reachable.

**Resolved: F3**, then superseded in part by decision Q, which dropped the
push because it shipped every doc set to every approver whether or not
anybody would open one; decision AP gave the push back for markdown only.
**All three reversed 2026-12-07** with the rest of this section. The
argument F3 won on — documentation readable offline — is the one the sync
replica answers, and it answers it without a second channel.

## 7. Identity, pairing, and trust

### Instance identity

Every instance generates an identity keypair at first run, distinct from
any SSH keys it may hold:

* Desktop: ed25519.
* Mobile: P-256 in Android Keystore / Secure Enclave (hardware-resident,
  *not* biometric-gated — it authenticates the channel, and per-handshake
  biometrics would be unusable; the SSH keys are the biometric-gated ones).

The identity key authenticates the transport channel (§8) and is the
**sole mandatory trust layer** — everything below in "network-layer
hardening" is optional extra. Instances are identified in UIs by a
fingerprint (SHA-256, SSH-style base64) plus a human-assigned name.

A UI may also draw a **picture generated from the fingerprint**
(`pkg/avatar`, served by the bridge so every host draws the same
face for the same key), because forty-four base64 characters are exactly
what nobody compares and a peer whose face changed is a peer worth
looking at twice. It is **decoration, not security**: nothing about it is
checked or signed, and a face two keys share is a collision in a small
hash rather than in an identity key. The characters stay on screen beside
it, and the pairing confirmation still shows both fingerprints in full
(decision O, §19).

### Pairing (trust on first use)

Pairing establishes a mutual record: peer identity key, name, the
**tier** of the pairing, and the approval directions that follow from it.

### Two tiers — **decision BF**

There are two kinds of machine, and pairing says which each side is.
**Trusted machines** — the workstation, the laptop, the phone — hold the
keys and the credentials, approve, and trust each other fully: each may
approve for, sign for and administer the others. **Agent machines** — the
boxes an agent runs on — hold nothing, and everything credentialed they
do is asked of a trusted machine and approved there (decisions BC to BE).
So a pairing is one of three things from the screen the code is on:
`trusted` (both are), `agent` (the joining machine is an agent machine),
or `this-agent` (this one is). The record keeps the tier in its own
field, and the directions are what the tier implies: both between
trusted machines, and between a trusted machine and an agent machine the
trusted one approves for the agent. **Between trusted machines the
pairing lends every key** (`may_use_all_keys`), and it admits each to
the other's **remote administration** (below, and §14); an agent machine
still borrows a key only when somebody lends it one, and administers
nothing.

**What it replaced, and why.** Until 2026-12-09 the question was decision
AD's: which way requests go — an approver for this machine, a machine to
approve for, or both — with per-key policy on top. That was a free-form
graph, and what the machines actually were was simpler; the flexibility
was never used for anything the tiers cannot say, and it left nowhere to
hang the one thing the tiers add, which is administration. The three
answers are the same three pairings — approver was `this-agent`,
requester `agent`, mutual `trusted` — so the wire enum kept its numbers
(`PairingIntent` became `PairingTier`), `--intent` and AD's words are
still read, and nothing already paired changes what it may do. **A record
paired before the tiers** reads its tier from its flags for display and
for execution, and is **never admitted to administration**: an old
mutual pairing was not a decision to hand that machine a shell, so
getting administration means pairing again — by code, or by an
introduction, which goes ahead over such a record and replaces it (decision
BV). What AD settled stands
unchanged and is the paragraphs below: one answer, on one screen, for
both sides.

**The tier is one answer, given on the side displaying the code** —
decision AD, kept by BF. Somebody there says what the pairing is for, in the three
shapes there are: an approver for this instance, an instance to approve
for, or both. The side that uses the code declares nothing; it is shown
what was chosen, on its own confirmation, and either agrees to that pairing
or does not. What each side writes down is that one answer and its mirror,
because a peer that may ask us to approve is a peer we approve for.

It was two independent declarations until 2026-08-19, one per side, with
nothing making them agree — and the ordinary result was a pairing whose two
halves said different things, because the flag defaulted to "both" at each
end and nobody was ever shown what the other had chosen. The way that
failed is [`bugs/a-peer-that-cannot-approve-vetoes-every-request.md`](../bugs/a-peer-that-cannot-approve-vetoes-every-request.md):
an instance recorded "this machine may approve for me" about a box with no
approver at all, and every request it made was then answered by that box
saying it had nobody to ask (decision AC is the other half of that fix).
The direction is not a preference to be tuned afterwards, either —
**changing what a pairing is for means removing the peer and pairing
again**, which is a limit and is meant to be one: a direction that can be
widened later is a direction nobody has to think about now, and this is the
question a pairing exists to ask. `ladulas peers allow` still adjusts an
existing record, which is the escape hatch for somebody who knows exactly
what they are doing.

Key access is a third decision, taken separately: pairing grants directions,
never keys, and `ladulas peers allow --key <label>` (or `--all-keys`) is what
lends one. Its blast radius differs from either direction's — a peer that may
ask this instance to approve is not thereby allowed to borrow its keys — and
the all-keys flag exists because a list of everything held today silently fails
to cover a key generated tomorrow.

Flow: instance A says what the pairing is for and displays a six-digit PIN
beside a QR — the Krypton pattern. B either types the PIN with A's
`host:port`, or scans the QR (or pastes the same string, the *full code*),
which carries the PIN, A's addresses and A's identity public key — and,
while A's tunnel is up, the address of a pairing server A runs for that
code alone (decision AZ, below); a B that has the key pins A's handshake
before anything else happens, which makes the visual channel the integrity
root. The two then run the PIN exchange
over the TLS channel (decision AV, below), both sides display both
fingerprints and the same sentence about what the pairing does, and *each
side's user confirms on that side*. Trust records live in the encrypted
local store (§10) and are revocable unilaterally.

This paragraph said until 2026-10-14 that the QR's key was there so that B
could "seal its response to it". Nothing ever sealed anything: what the key
buys is the pin on the handshake, and the response travels inside the
pinned TLS channel like everything else.

**The QR is drawn** since 2026-08-19 — decision AE. A desktop shows it
beside the PIN, with the full code to copy beneath them, on the same screen
the intent was chosen on; a headless box still prints the string and the `qrencode`
invocation, because a terminal is not somewhere Ladulås gets to choose the
pixels. It is drawn from `rsc.io/qr` by `bridge.QRImage`, a bitmap at one
pixel per module that the Fyne window scales up without smoothing. Until
2026-12-08 it was a route on the bridge (`/api/v1/pairings/qr`) rendering
SVG for the viewer's pairing screen, served with `Cache-Control: no-store`
because the string behind it is a secret with five minutes to live; that
screen was the only thing that asked for it, and the route went with it
(§12). The bitmap never leaves the process that draws it, so there is no
cache to keep it out of.

**A pairing is in two halves that keep different time** (decision M). The
first half is the code: `trust.CodeValidity` (5 minutes), single use, five
attempts. That window is what bounds guessing the PIN — five in a million
per code, because each attempt is one online guess at a CPace exchange and
nothing can be searched offline (decision AV) — and it is a security
property; nothing about it is negotiable. It bounded guessing a fifty-bit
secret until 2026-10-14, when the bound was the secret's length and the cap
was belt and braces; now the cap is the bound. What it buys is
the second half, and the second half has no clock on it at all — because
what remains is a person comparing two hashes on two screens, and a
person is not something an attacker can guess at ten thousand tries a
second.

So the moment the code is spent, **both sides write down a pending
pairing**: the session id, the peer's identity key and fingerprint, its
addresses, which side dialled, what this side would grant if its user
agrees, what the peer said it grants, and each side's answer so far. It
lives in the encrypted store beside the trust records, because who is
trying to pair with this machine is the same map they are. The cost is
real and is stated rather than worked around: **a sealed instance can
neither list nor answer a pending pairing**, exactly as it can neither
list a peer nor revoke one.

From there, three rules:

* **An answer is recorded here before anybody is told.** `pairings
  approve` writes it into the store and returns; telling the peer is a
  separate, retried, idempotent thing. An unreachable, asleep,
  backgrounded or restarting peer therefore costs a delay and nothing
  else.
* **Either side may drive the convergence.** `SettlePairing` carries the
  caller's answer and brings the callee's back, and either end may call it
  as often as it likes. This is not symmetry for its own sake: a phone
  advertises no address, so if only the dialler could report, a phone that
  went to sleep would strand the pairing for ever. A completed pairing
  goes on answering for the session it came out of — the session id is
  kept on the trust record — so a peer that never heard the last word gets
  it rather than being told the pairing is gone.
* **Nothing but a person ends a pairing.** No deadline denies one; a
  confirmation prompt is submitted to the engine with no timeout, and an
  engine that found nobody to ask leaves the pairing exactly where it was
  and tries again when an approver appears. The ways a pairing ends are:
  somebody says no, somebody withdraws it, or the two ends turn out to
  disagree about who they are talking to — a PIN exchange that does not
  confirm, an identity in a message that is not the one on the channel, a
  session id presented by an identity it does not belong to. Those are
  errors. Unreachable, asleep, backgrounded, restarted and slow are not.

**A refusal is held until it is heard** (since 2026-10-14, decision AZ).
Declining or calling a pairing off removes it from the pending set here at
once and tells the peer if it happens to be reachable. If it is not, the
refusal is kept in memory — identity, session, answer, reason, and the
client key the exchange admitted, which stays on the tunnel allowlist —
until the peer has heard it: both gates admit that identity (the tunnel
listener's for `SettlePairing` only, as for a pending one), `SettlePairing`
answers its session with the refusal in the words it was made in, and the
convergence loop goes on taking it to the peer on the pairing cadence by
every path a pending pairing would use, the tunnel included. Whichever end
gets through first ends the hold; one answered from it is held a minute
longer, so an answer lost on the way can be asked for again. It is bounded
at thirty-two, the oldest let go first, and a restart or a seal forgets it.
A pending pairing ended by the peer's own word has nothing to hold, and its
client key comes off the allowlist a minute later rather than at once,
because when that word arrived through the tunnel, revoking the key at once
disconnects the client the answer is going back on.

*What it replaced, and why.* Withdrawal used to **propagate by asking, not
by remembering**: the side that dropped a pairing forgot it, and a peer
that had been unreachable found out the next time it asked, "because an
instance with no record of a session says so". A tombstone kept until
delivered was rejected (decision M) because a phone has no address and
could never be handed one, so asking had to exist anyway, and two
mechanisms where one covers every case seemed worse than a less precise
reason. The flaw was that the asker never reached the question. Both doors
refuse an identity with no record and nothing pending — the bound
listener's gate in the TLS handshake unless a window happened to be open,
and the tunnel listener's gate behind an allowlist the drop had just taken
the asker's key off — so the peer was refused at the door, not told. On a
LAN this rarely showed, because the deciding side's own call usually got
through. For a pair born through a pairing server, whose only path is the
tunnel, it was permanent: a café laptop asleep when the desk declined
retried for ever, kept the desk's client key admitted, and never resolved —
and the same in reverse for a desk whose joiner never wrote its half down.
The hold is not the tombstone M rejected: it is never the only way to be
told, a phone that asks is answered from it, and delivery is the loop the
pending pairing already had. **Do not go back to dropping a refusal on the
spot while the gates refuse an unknown identity**; that is the
combination that strands the far side. What is left: a peer that stays
unreachable through a restart or seal of the side that refused is back to
the old behaviour, and `ladulas pairings withdraw` on its own side is the
remedy (ops.md).

**The pending set is bounded**, at one entry per peer identity and sixteen
in total. It is clutter control rather than a security boundary — every
entry is listed and any of them can be dismissed by hand — but it has to
be bounded by something. A second attempt from an identity that is already
pending replaces its entry, because that is one person retrying rather
than two questions; and since a code is single use, each new identity in
the set costs somebody a deliberate action at the machine displaying one.

The surfaces follow from all of this rather than being a separate
decision. `ladulas pairings list|approve|reject|withdraw` on the control
socket (§14), the same list and the same cards in the desktop window and on
the phone (§12), and `ladulas pair` reporting that the pairing is
recorded and giving the terminal back once its own user has answered —
because nothing is waiting on that terminal any more.

**Starting one is a surface too**, and was a command line and nothing else
until 2026-08-19 (§12). The window now asks the intent and displays the
code; the window holding a code is what holds the pairing window open, so
closing the screen takes the code off both.

What this replaces: a model in which nothing survived an unanswered
attempt. The pending record was in the memory of the process running the
call, the confirmation was a card on a deadline, and the dialling side
owed the listening side a report that had to land in the moment. Running
M6 on a phone found all three at once — the desktop's user approved, the
phone's card ran out, and both machines were left with nothing. The
narrow fixes for that (a budget per side, a report on a context of its
own, an error that distinguishes "unanswered" from "declined") were
correct and are still here; what they could not fix is that the pairing
had nowhere to live.

### The PIN, and the exchange that proves it — **decision AV**

**The code a person types is six digits** since 2026-10-14. Before that it
was ten characters of Crockford base32 with an address typed beside it, and
what made ten characters enough was that they were never sent: the joiner
sent `HMAC-SHA256(secret, listener key, joiner key)` and the listener sent
one back under a second prefix. That binding stopped a relay — one that got
the joiner to connect to it received a proof over its own key, which the
real listener rejected — but it did not stop the relay *testing guesses*
against the proof it held, offline. Fifty bits is what made that hopeless
inside five minutes. Twenty bits is a search of milliseconds. So a PIN short
enough to read across a room and type cannot be protected by an HMAC at all,
and **the PIN never goes into an HMAC, on any path** — that is invariant 1
below, and the one thing in this section never to undo.

**The exchange is CPace** (`internal/cpace`, draft-irtf-cfrg-cpace-21,
CPACE-RISTR255-SHA512, with the draft's §10.4 key confirmation), written in
the tree on `github.com/gtank/ristretto255` and tested against the draft's
own ristretto255 vectors. A PAKE is the construction in which each run
leaks one online guess and nothing that can be searched afterwards. SPAKE2
was the alternative and was not chosen: it needs fixed group elements whose
discrete logs nobody may know, and its one Go implementation has not changed
since 2021. The one maintained Go CPace (`the-sarge/cpace`) is unreviewed by
its own account and declares a newer Go than this module; two hundred lines
that follow the draft step by step were cheaper to review than a dependency.
It runs inside the TLS channel, never instead of it: the identity keys still
authenticate the channel (decision A), and the PIN only proves that the two
ends are looking at one screen.

How it is bound, which is where the security argument lives (the wire's
copy is the comment above `PairStartRequest` in `service.proto`):

* **Roles.** The listener is CPace's initiator and the joiner its
  responder, so the listener speaks first with a share that reveals nothing,
  and the joiner sends its share *and its confirmation tag together* — it
  commits before it has received anything derived from the key. The
  listener verifies that tag before it sends its own and before it reads
  anything else the joiner said. An attacking joiner learns nothing it can
  check a guess against until it has spent an attempt; an impostor listener
  gets one guess, the joiner's tag.
* **Party identities** are both identity keys, as each side's TLS handshake
  presented them, in SSH wire format, framed with the draft's `lv_cat`, in
  CI — joiner first, then listener. The draft recommends the initiator
  first; what it requires is that the encoding ties each identity to its
  role, which a fixed order does, and the order was settled before the roles
  were, so it was kept. A relay computes over its own key and arrives at a
  different key altogether.
* **Associated data** is `ladulas-pairing-v2/listener` and
  `ladulas-pairing-v2/joiner`: the protocol version, so it cannot be
  negotiated down, and the direction, as the older proof's two prefixes had.
  The draft's tags are already over different messages, so a tag cannot be
  reflected; the labels make the associated data differ as well.
* **Session id.** The listener mints sixteen random bytes per run and sends
  them in round one. It is not the pairing's session id, which is minted
  when the code is spent.
* **Both rounds belong to one TLS identity.** The two rounds are two RPCs
  and may arrive on two connections, so the listener keeps round one's state
  under the identity that made it and refuses a round two from any other.
  A TLS exporter binding was considered and rejected because it cannot span
  connections; a bidirectional stream could have had one, at the price of a
  streaming RPC in the pairing path.
* **What the joiner says about itself** — its name, its addresses — rides in
  round two and is read only after its tag has verified.

**An attempt is charged when it starts, and refunded only when it verifies.**
Charging only on a wrong answer, which was enough for the HMAC, is not
enough for a PAKE: any design in which a guesser can find out whether it was
right and then walk away before confirming gives it free guesses, at a few
hundred sessions a second. So round one charges, a round one never finished
counts — it is written down as abandoned after thirty seconds, or when the
same identity starts again — and only a verified confirmation gives the
attempt back. The window has **one counter, five attempts**, shared by the
PIN exchange and the older proof below, and what may be in flight is capped
by what is left, because starting is what charges. Burning the five is a
denial, not a break: more people can now do it than before, and the
displaying side shows **every failed attempt with its source**, and, when
they are spent, says *something on your network is guessing* and offers a
new PIN rather than closing quietly.

**A spent window keeps admitting until it would have expired.** A window
used to be dropped the moment its code was spent, which turned a second
joiner away at the TLS gate with nothing to say. Now a joiner that arrives
at a spent window is told **"another machine used this code — reject the
pairing on the other screen"**, because a PIN on a screen can be read by
somebody else, and the person who typed it second is the one who can tell
the person at the other screen that the card in front of them is not theirs.
The extra exposure is nothing new: the same unpaired identities could reach
the pairing service a moment earlier, while the code was live.
It outlives the screen that displayed it, too: rejecting the card ends that
screen, and that is precisely the case in which the second joiner has
something to say. A window whose attempts are spent is kept the same way, so
a joiner arriving after the guessing is told the attempts were used up rather
than refused at the handshake. A window nobody used stops admitting the
moment its screen goes away, because nobody is looking at its code any more.

**The overlap with the older proof**, for one release, is written as
invariants, because the obvious way to build it hands an impostor the PIN:
a new joiner that fell back to the older `Pair` when the new RPC was
unimplemented would send an HMAC keyed with the PIN to whoever answered.

1. **The PIN never goes into an HMAC**, on any code path. The older proof's
   functions take a `trust.Secret`, never a `trust.PIN`.
2. **A joiner holding a PIN never calls the older `Pair`.** An unimplemented
   `PairStart` is a hard failure; with a typed PIN it says the machine that
   answered may be an impostor, and with a scanned code — whose key pinned
   the real machine — it says that machine is too old for a PIN.
3. **The window also holds an independent ten-character secret**, for older
   joiners only, drawn separately from the PIN. The full code stays at
   `version = 1` with the PIN in a new field, which an older decoder
   ignores, so an older phone scanning a new QR runs the older `Pair`
   against the ten characters. A window without that secret refuses `Pair`.
4. **The older `Pair` and the PIN exchange draw on the one counter.**
5. **An older typed joiner needs the ten characters**, so they are shown,
   labelled for older versions, under the full code.

After the overlap the secret and the HMAC go, `Pair` is removed, and the
code's version moves to 2. Phones need a core release inside the overlap to
pair after it.

**What the fingerprint comparison is for now** is named rather than changed:
**a PIN that somebody else saw.** A guesser gets five in a million; somebody
who read the PIN off the screen gets it first time. That is what both
fingerprints on both cards are for, and why the displaying side's card lists
the failed attempts before the one that worked. On the QR path the PIN does
a smaller job: the key in the QR already authenticates the listener, so what
the PIN adds is authenticating the joiner — keeping a stranger who can reach
the port from raising a prompt at all — and a handshake that fails the pin
stops a wrong address from receiving a guess. A longer QR-only secret was
considered and rejected, because the listener has to take the PIN anyway.

**What is not here yet.** The displaying side's card does not yet flag a
peer name that matches an existing peer or this machine. Until 2026-10-14
this paragraph also said a joiner still needed the displaying side's
address beside the PIN; finding the machine on the local network is the
next section, and the joiner's refusal now says "machine or address"
rather than only "address".

### Finding the machine: local discovery — **decision AW**

**A desktop or a headless box joining on the same LAN picks the machine
from a list and types the PIN**, since 2026-10-14. The displaying side
announces its pairing window over DNS-SD (`internal/discovery`, on a
patched copy of `github.com/brutella/dnssd` in `internal/dnssd`, below) as
`_ladulas-pair._tcp`; the joining side's
*Add a machine* screen and `ladulas pair --join` browse for it and list
what answers by instance name. Picking one and typing its PIN dials the
address the list checked for it, over direct TCP, and runs exactly the
exchange above. The typed address and the full code both stay, for the
machine the list does not have.

**Announced only while a PIN is on a screen.** The announcement starts
when `BeginPairing` has a window and stops — with goodbye packets — when
the window is spent, abandoned, or replaced, or the node closes (so a seal
withdraws it). The window is withdrawn on arrival too, before the
confirmation is followed: from then on the screen shows a card, not a PIN.
Normal operation announces nothing; that is the deliberate departure from
Syncthing, whose local discovery announces every thirty seconds for as
long as it runs. The PIN goes on screen once the responder has probed for
the name — a second or so, bounded at three — so that the sentence under it
names what actually went out, "desk (2)" included, and a probe that failed
or was cut short by the screen closing says "not announced" rather than
"announced". One announcement at a time, and the node serialises the
announce and the withdraw: when they ran unserialised, a closing screen's
withdraw could land after a newer screen's announce and take it down,
leaving a PIN that said "announced" over nothing, and two overlapping
announces could orphan a responder nobody could stop. What goes out:

* the **instance name** as the DNS-SD instance name, because that is what
  every browser shows and what the person at the other machine is looking
  for;
* a **neutral host name minted per window**, `ladulas-<random>`, so the
  box's own host name — on a laptop, often its owner's name — stays off the
  network;
* the **addresses the peer channel actually bound** on the interfaces it
  announces on, and its port — passed to the responder explicitly, because
  left alone it announces every address on each interface, including ones
  nothing is listening on;
* TXT **`v=2`** and a **random session tag**. Nothing in it is a
  credential. The tag tells list entries from different screen openings
  apart and nothing else; anybody on the link can copy it, so it is never a
  PAKE input — the listener's own session id is (decision AV).

**On the interfaces the bind policy chose** (decisions H, AH, AR): an
interface with a bound address on it, or every eligible one when the
listener was explicitly bound to a wildcard. Container bridges and VM
interfaces are left out by the same name list the automatic policy uses
(`transport.IsVirtualInterface`), and so is the tailnet although the
listener binds it — a tailnet already has names, and an announcement that
reached every node on somebody's tailnet would be a stranger's list entry
on all of them. Loopback is left out. **The responder hears and answers on
those interfaces and no others**, which is not what the library does
unpatched: `Config.Ifaces` confines the records and the unsolicited
announcements, but upstream's responder joins the multicast groups on every
interface and answers a query on whichever one it arrived — so for the
first draft of this, a container on `docker0` running `avahi-browse` while
a PIN was up was told the name, the neutral host, the port and the tag, the
very thing the zeroconf libraries were rejected for below. Joining the
groups on fewer interfaces would not have been enough either: a socket
bound to `*:5353` is handed datagrams for groups any socket on the host
joined, on any interface, so the patched connection also drops what
arrives elsewhere. A listener bound nowhere on a local
network announces nothing, and the PIN screen says why in one sentence
(`PairingProgress.announcement`); the PIN is shown either way.

**Browsed only while somebody is looking.** The core holds one browser;
`BrowsePairings` subscribes to it for as long as its stream is open, the
last subscriber leaving stops the browse and forgets everything heard, and
sealing closes it and ends every listing. A desktop screen is a page that
polls, so the front end holds the stream on the page's behalf under a
ten-second lease that each poll renews, and leaving the screen stops it at
once. A browse queries and listens on the interfaces eligible when it
starts and nowhere else — unpatched, the library put the question on
`docker0` and `tailscale0` too — so a machine that joins a network while
its screen is open finds what is on it when the screen is reopened.

**Nothing heard is believed, and three rules stand between an
announcement and a dial**, because anybody on the link can announce any
name, add records to the real host's name, or send a goodbye that takes the
real entry out of a joiner's list:

* **The interface is checked.** The browse is confined to the eligible
  interfaces, and each answer is checked again on `IfaceName` with the
  announcer's eligibility rules, since an interface can change under a
  browse that is still running.
* **The address belongs to that interface.** An entry's address must be
  link-local, or private and inside a subnet of the interface it was heard
  on; IPv6 link-local carries that interface as its zone. Otherwise a forged
  SRV and A record could point this daemon at any host:port anywhere.
* **One address per entry, resolved once.** The list carries the single
  address a join dials; a join names the entry, the daemon resolves it when
  the join starts, and a refusal ends the attempt. That is the joiner's half
  of decision AV's cap: one exchange per press, never the same PIN at
  another entry or another address, never an automatic retry.

**Duplicates are shown, not resolved.** One window heard on two interfaces
is one row. Two rows claiming one name — counting a responder's conflict
rename, "desk (2)", as the same name, and counting rows rather than tags,
since the tag is copyable — are both listed and both flagged, with a
warning to pick neither and use the full code when unsure. Choosing between
them is exactly what a forged announcement wants done for it. A refused PIN
says the person may have picked the wrong machine, and a spent code says
"another machine used this code" as before.

**What announcing leaks**: the instance name, the neutral host name, the
box's addresses on that link and the pairing port, for as long as an *Add a
machine* screen is open. If the daemon dies without saying goodbye, peers'
caches keep the record until its TTL runs out (two minutes for the SRV and
address records, seven and a half for the PTR and TXT the library sets). A LAN attacker is told exactly when a window opens and
can race the real joiner to type the PIN — which is what the fingerprint
comparison is now for (above).

**Phones never browse and never announce.** They pair by the QR, which
carries the displaying side's identity key and so pins the right machine
from the first byte; a phone accepts no peer connections, so it never shows
a code somebody else dials. Discovery is Go code in the daemon and nothing
else — `internal/discovery`, reached from `pkg/peer` only through the
`PairingAnnouncer` interface, so the responder and its netlink dependency
stay out of the gomobile build. This reverses the plan §8 and §19 used to
carry, that mDNS would arrive with the mobile milestone so the phone could
find `desktop.local`: the camera is a better channel than any list.

**Why DNS-SD and this library.** Syncthing's own local discovery (UDP
21027, broadcast and multicast, a device id and addresses) would have been
easy to copy. DNS-SD won narrowly: no port of our own, it coexists with the
responder most Linux desktops already run, and standard tools debug it
(`avahi-browse -r _ladulas-pair._tcp`). `brutella/dnssd` is pure Go,
maintained, probes and renames on conflict, sends goodbyes, and runs beside
Avahi; port 5353 is shared with Avahi through `SO_REUSEADDR`, which Go sets
on any UDP socket bound to a multicast address. **It is carried in the tree
as `internal/dnssd`, v1.2.14 with a patch**, because it was chosen for
restricting itself to named interfaces and turned out to restrict only what
it publishes unprompted: its responder answers queries on every interface,
its browser asks on every interface, and its `Respond` leaked both sockets
when the context ended during the probe — which a PIN screen opened and
closed within a second does. The patch takes interface names in
`NewResponder` and `LookupType` and filters the connection's sends and
receives to them, closes the connection on that early return, and adds
`Responder.Ready` so the screen can wait for the probe; `doc.go` lists it,
and moving to a newer upstream means re-applying exactly that list. A
`replace` directive pointing at a fork was the other way to carry it, and
was rejected because `go install …@version` refuses a module whose
`go.mod` has one. Rejected: `grandcat/zeroconf` (unmaintained) and its
`libp2p` fork, which answer on any interface and send goodbyes that can
evict Avahi's own host records from peers' caches; `hashicorp/mdns`, which
has no goodbye, no probing and no live browse; and Avahi over D-Bus, which
is sound but needs the daemon and the system bus, and announces into
`docker0` and `tailscale0` by default.

### Introductions and the mesh — **decision BV** (2026-12-13)

**A trusted machine introduces the machines it is paired with to each
other**, so that a phone, a workstation, a laptop and two agent machines
take one PIN pairing each rather than one per pair. Trusted machines are
introduced to each other, and agent machines to every trusted machine.
Two agent machines are never introduced, by anybody: the introducer does
not send it, and the recipient refuses it, which is the first place that
rule is enforced at all.

**Nor are two machines that never listen** (2026-12-15). A pairing is
settled, and a paired machine reached, by one side dialling the other,
and a phone dials and is never dialled (§3), so two phones introduced to
each other were both shown a card, both said yes, and then waited on both
screens for good with nothing anywhere saying why. The introducer skips
a pair when neither side has a direct address or a tunnel offer naming a
server; a recipient that never listens refuses an introduction of such a
machine; and a phone ends a pending pairing of that kind on its own loop,
without a refusal, which is how the ones introduced before the rule go
away. Two phones have nothing to pair for anyway: each approves for the
machines that listen, and those are introduced to both.

**An introduction is half of a pairing made by somebody else.**
Introducer T, paired with A and X, sends A what its record says about X —
key, name, direct addresses, tunnel offer, the tier as A is to record it,
and when T paired with X — and X the same about A, both under the one
session T's ledger keeps for that pair (decision CF, below). Each writes
a pending pairing as if a PIN exchange had just succeeded, with
`introduced_by` naming T, and from there it is an ordinary pending
pairing (above): the person on each side confirms on that side,
`SettlePairing` converges the two answers, and `completePending` writes
the records. T's word replaces the PIN, the way a scanned code pins a
key. A dishonest T can only introduce a key it chose, and the card says
plainly that there is no code and whose word it is. Until the second side
has its half, its gate refuses the first side's identity at the
handshake. The first side reads that as unreachable and tries again, so
the halves may arrive in either order. How the halves are kept, settled
and ended when the two cannot settle it alone is decision CF.

**A record from before the tiers does not stop an introduction.** A
recipient answers "already paired" only for a record with a tier of its
own. Over one paired before the tiers it writes the pending pairing as for
a stranger, asks as for a stranger, and `completePending` replaces the old
record by fingerprint once both sides have said yes; until then the old
record stands and keeps working. The key is the one already paired, so
the introducer vouches for nothing about identity here, only for the tier.
Until 2026-12-13 such a record answered "already paired" like any other,
and since a pre-tier record can never administer and pairing again was
the only way to replace it, that pair was stuck: the mesh introduced them
on every run, each recipient turned it away, and nothing anywhere said so.
That is how a headless box and a phone paired before the tiers never
meshed. **Do not reinstate a blanket "already paired"**; an introduction
over a tiered record still changes nothing.

**Who may introduce is written at pairing**: the sender's record must be
tier TRUSTED, or THIS_AGENT on an agent machine, which is the same rule
as remote administration (`trust.Administers`). A record from before the
tiers never qualifies. **The introducer can never answer for the
recipient**, because the confirmation goes through `confirm` like every
pairing's, and the engine never offers a peer-origin request to a remote
approver (`pkg/approval/inflight.go`).

**Two introductions are accepted without a card**, because each is a
decision somebody has already made:

* An agent machine accepts a trusted machine introduced by one of its own
  approvers. Everything it does is decided by those approvers already, so
  one of them adding another adds no new trust. A headless agent machine
  has no local approver, so asking would mean `ladulas pairings approve`
  over SSH, which is the chore this exists to remove.
* A pairing made with **"bring in my other machines"** (`--no-mesh` turns
  it off, and it is on by default) sets `accept_introductions_until` on
  both records for `IntroductionWindow`, an hour. The machines then
  introduce each other to the machines each is trusted for, and each
  accepts the other's introductions in that hour without asking. The
  consent was given on the pairing screen, by the person at each machine,
  choosing it at that moment. Both sides get the window, not only the
  joining one: the side that displayed the code chose mesh on its own
  screen.

**Notices wait in an outbox** (`notice_outbox` in the store) until the
recipient has answered them. A machine that can be dialled is sent its
notices on the convergence cadence (`MeshService.DeliverNotices`). A
phone collects its own on every poll (`CollectNotices`). Any answer
counts as delivery, and a recipient that is no longer paired has its
notices dropped. One introduction or settlement is queued per recipient,
kind and session, replaced in place, and a full outbox gives up
introduction traffic before a revocation: the ledger sends a lost
introduction again, and nothing sends a lost revocation again.

**Revocation travels.** `RevokePeer` on a trusted machine queues a
revocation notice for every machine it is trusted for, and each removes
the record without asking. Revoking is the safe direction: an unwanted
revocation costs a pairing. A recipient does not pass it on, because the
revoking machine told everyone it is paired with, which in a mesh is
everyone. `--local-only` keeps a revocation on one machine.
**A revocation is remembered** (`revoked_peers`). An introduction of a
machine revoked here, on a pairing the introducer made before the
revocation, is refused, so a machine that has not heard yet cannot bring
it back. A pairing completed here clears the memory, because that is the
person at this machine deciding to trust it again. **Revocation does
not cascade** to the machines the revoked one introduced, since the
usual reason to revoke a machine is that it was retired, not that it
lied. Revoking lists them, and `--cascade` revokes them too.

**What it costs.** A compromised trusted machine can introduce an identity
of its choosing to every machine it is paired with. On a trusted machine
that still needs a person to agree. On an agent machine it is accepted,
and stays after the introducer is revoked. That is what the auto-accept
costs, and travelling revocation is the answer to it. A pairing is still a
local act: `Mesh` is on the socket and not on the remote-administration
list, and an introduction is not a pairing made remotely. It is a notice
whose only effect is a pending pairing that this machine's person, or an
agent machine's own rule, answers.

### Introductions settled by the pair — **decision CF** (2026-12-16)

**An introduced pairing is the two machines, not a session.** Each name
for it — a session — is only somebody's word for the same pair, and the
mechanism below is arranged so that no two words can strand it.

**The introducer keeps a ledger** (`introductions` in its store): one
entry per pair it introduced, with one random session reused by every
run until somebody asks again on purpose, and how each side last said it
stands. Running `ladulas mesh` again, or an Observe loop running it a
hundred times, re-sends a half only to a side that needs one, under the
same session. A closed entry stays closed: one closed by a person's or
an agent machine's "no" until `ladulas mesh --again a b`, which retires
it and opens a new one marked `asked_again`; one closed for any other
reason (paired, expired, one-sided, refused by a rule, revoked) is
reopened by the next plain run.

**A recipient holds one pending pairing per subject**, whoever
introduced it. Each introducer's word is an alias on it — introducer,
session, whether it keeps a ledger, and whether the other side reports
to it — at most eight, one per introducer, a newer session from the same
introducer replacing its own older one. The pending pairing's own
session never changes, because the prompt, the watchers and a held
refusal are keyed on it; it answers to its own session and every
alias's. A second introducer's word is added only when it agrees about
what the pairing is: a different tier, or a pairing under way by code,
is answered `DEFERRED`, and the key and the tunnel client key stay those
the first introduction pinned, so a second introducer cannot swap what
is admitted.

**Settling matches by identity.** `SettlePairing` from a newer caller
names every session its pairing holds and the tier it records the
responder at. A responder holding an introduced pairing with the
caller's authenticated fingerprint settles against it when the tiers
mirror, whatever sessions either holds, and says so (`by_subject`).
Against an older responder the caller tries each of its aliases'
sessions in turn. A session held here for somebody else is answered as
if it were not held at all: "gone", not "belongs to another identity",
which told anybody let in to ask that the session was in use.

**Each side reports to its introducer, unprompted**, on the contacts
that already exist: in the answer to a delivery, and in the first
request of a phone's collection, and only to a machine that administers
it. A report lists its alias from that introducer on each pairing under
way, every pairing it holds (with the sessions it came out of, its tier
and its age), and every decline it remembers. A side that reports is
marked `reports_introductions`, and the introducer dials it for a report
on the convergence cadence while it has an open entry, with nothing
queued. From the reports the introducer does what only it can do:

* **Relays a yes.** When both sides have said yes, each side that has
  not heard the other's answer is sent `IntroductionSettled` with it,
  so two machines that cannot reach each other still pair. A recipient
  takes a settlement only from an introducer whose alias it holds under
  exactly that session; from anybody else it is dropped.
* **Relays a no, and remembers it.** A side's decline is sent to the
  other and closes the entry.
* **Ends what will not happen.** A side that holds the other from a
  pairing older than this introduction, or at another tier, has not said
  yes to it: "PAIRED" counts as a yes only when the record came out of
  this introduction's session, or out of an introduction younger than
  this entry (ages, never the two machines' clocks), at the tier
  introduced. Otherwise the entry closes one-sided and the side still
  waiting is sent "ended", so it is neither paired without its peer's
  person nor left to wait. An end from one introducer removes only that
  introducer's alias.
* **Sends a lost half again**, at most every ten minutes, to a side that
  reports holding nothing about the other, and only to sides that
  report. An explicit run sends once more to the rest.

**"No record" ends a half only when nobody will settle it.** A half whose
partner answers `GONE` holds on while one of its introducers keeps a
ledger, is still paired here and administers this machine, and said at
hand-over that the partner reports to it; that introducer will settle or
end it. Otherwise the half drops, as before. A half holding on is not
held for ever: an introduced pending pairing, and an open ledger entry,
both end after thirty days with nothing settled.

**A decline is remembered by subject** (`declined_introductions`, thirty
days, 256 at most), whichever side said it, so that the next run of
anybody's mesh, the ledger's re-send, or an agent machine's standing
rule does not ask again. Only a person's or an agent machine's decision
writes one; an introduction refused by a rule (unmeetable, a tier, a
revocation) is recomputed every time and never remembered. Only an
introduction marked `asked_again` passes one, and a pairing completed
with the subject forgets it.

**Revoking either machine closes the entry**, and a recipient that
revokes an introducer takes that introducer's alias off every pairing
under way, ending those left with none.

**Older machines in the mesh.** An older recipient reports nothing, so it
is never sent a settlement and never sent its half again except by an
explicit run, and its partner's half carries `partner_reports = false`
and drops on "gone" as before. A newer recipient keeps an older
introducer's session as that introducer's alias, so an older core
running its mesh in a loop is one alias, not hundreds. A notice's result
is read by the kind of notice it answered: an older core's "does not
understand" to a settlement is nobody's refusal.

**What it replaced, and what must not come back.** Until 2026-12-16 an
introduction was an event: each run minted a fresh random session and
queued both halves, and the two sides settled only by dialling each
other. On 2026-12-16 that cost a morning. lazlo was offline across a run
and came back holding a different session from Nord; goldie held an
older random session against a newer one and each side asked the other
about a session it had never heard of; Observe's loop ran the mesh
hundreds of times and queued hundreds of rival sessions; and a phone that
could not reach its partner showed an approved card on one side and
nothing on the other. Three patches that day (a newer introduction
replacing its own older half, a crossed introduction answered "under
way" rather than "gone", Observe not introducing) each closed one
ordering and left the next. **Do not reintroduce:**

* **a random session per run** — the pair's session lives in the ledger
  and outlives runs;
* **"no record" as the end of an introduced half** while an introducer
  that will settle it stands behind it — "gone" means both "ended" and
  "not here yet", and only the introducer knows which;
* **a tie-break between introducers** — the second revision of this
  design chose one introducer's session by fingerprint, and a pair
  deadlocked when the winning introducer went away. Aliases make every
  introducer's word name the same pairing instead.

### Across networks: the pairing server — **decision AZ**

**A full code reaches a machine on another network** since 2026-10-14,
when both machines have the tunnel upgrade on (§8, decision AX). A café
laptop and a desktop at home have no direct path, no tailnet and no port
forward between them, and neither discovery nor the code's direct
addresses can help; the tunnel can, and the code carries a way into it.

**The code cannot carry the long-lived server's address.** The displaying
side does not know the joiner's tailcat client key until the joiner's
`MEOW` arrives, so the long-lived server would have to admit anybody for the
length of the window, and its address — which lasts as long as the
instance's keys — would then be a bearer capability. So **displaying a code
while the long-lived server is up starts a second tailcat server for that
window** (`peer.Tunnel.StartPairing`, `pkg/peer/pairserver.go`): a node key
and pre-shared key made for it and never stored, any client key admitted
(`AllowClient` set, never nil and never an empty `KeySet`, which admits
everybody and nobody respectively) **up to eight distinct keys and none
after** (`PairingServerClients`), because each admitted key is a WireGuard
peer inside the process that signs, and a **pairing-only mux**: the pairing
service mounted alone, behind a gate that admits any identity while its own
window is open and permits `PairStart` and `PairFinish` and nothing else —
not `SettlePairing`, which belongs to the long-lived listener, and not the
older proof, since a joiner that found this address speaks the PIN. Its
address goes into the full code (`PairingCode.tunnel_address`, with the
tunnel version it speaks), and nowhere else.

**Only when the long-lived server is up**, and the code says why when it is
not: the screen and `ladulas pair` print *off-network pairing unavailable:*
and the reason (`PairingProgress.off_network`) — the tunnel off here, its
server not up and why, or the pairing server not starting inside its eight
seconds — started beside the local-network announcement, not after it,
since the code waits for both and in sequence their bounds added up past
what the desktop gives the first message. Otherwise a joiner could complete
the exchange and have nowhere to settle. Its region is picked from the DERP map at the moment the code is
shown, and is **the long-lived server's persisted region when the map
cannot be fetched or measured in a few seconds**, so that displaying a code
does not depend on the map's host; the pick is not persisted, since nothing
records a pairing server's address.

**Spent and closed are different moments.** Spending the code refuses new
exchanges at once, on every listener — that is the window's (§7 above),
not the pairing server's. The pairing server stays up until the exchange
that spent the code has returned its last message, the listener's
confirmation and the pairing session, and then for a short grace so the
response leaves the tunnel before the tunnel does, all bounded by the
window's own five minutes. A window that closes unused, one replaced by
another, the tunnel switched off, a seal and a shutdown all close it at
once. **Closing on spend, the obvious implementation, is the one not to
reintroduce**: it tears down the connection carrying the response, and
leaves the displaying side with a pending pairing the joiner never heard
about, which nothing times out (decision M).

**The joiner tries the code's direct addresses first, all at once**, each
handshake pinned to the key in the code so none can reach anybody else,
and takes the first that completes; only when none does does it raise a
tailcat client against the pairing server and pin the handshake through
it. With a pairing server to fall back on, the direct phase is held to
three seconds: off the network the code was shown on those addresses are
silently dropped, and each would otherwise spend the full ten-second dial
timeout before the path that works was tried. **Once `PairFinish` has been
sent the joiner finishes the join whatever its caller does** — the
listener writes its half down when the tag verifies, so a join cancelled
there (the desktop's wait running out, a command line interrupted) would
leave a pending pairing at the other end with nothing to settle against. Either way the PIN exchange starts only once the pin has held, so a
wrong address never receives a guess. **Joining through the pairing server
needs the joiner's own upgrade on and its long-lived server up**, and is
refused before anything is sent otherwise — "turn on the tunnel to pair
across networks" — because the pair it would make could have no tunnel and
no direct path, and could never settle. The joiner's client is raised with
its own long-lived client key, since the pairing server admits any key, and
the pairing server's address is held to the region rule (§11) like every
other relay a peer names. **The dialled address is never recorded**: the
joiner writes down the listener's advertised direct addresses and its
long-lived `TunnelOffer`, and the card on each side says *via pairing
server* where it would otherwise show an address — the in-netstack one is
nobody's.

**On spend both sides admit the other's long-lived client key and hold its
long-lived offer** (decision AX's pairing carriers, unchanged): the keys
arrived inside a PIN exchange bound to both identity keys, read only after
the tag verified. Declining or withdrawing the pairing removes them, once
the other side has heard (the hold above: for this pair the tunnel is the
only way it can ask). Both
sides, because either may settle and either may dial — and for a pair born
this way the long-lived tunnels are the only path there is, which is why a
pending pairing now counts a raisable tunnel as dialable (§3) and
`SettlePairing` goes through a client raised for the call when no direct
address answers a probe. The long-lived listener's gate already admitted a
pending identity with the key it offered, for `SettlePairing` on its own
session only.

Considered and not chosen: keeping the pairing server up, restricted to the
joiner's key, until the pending pairing resolves, and sending the long-lived
offer only in the completing `SettlePairing`. That keeps the long-lived
address from unconfirmed peers altogether, but a pending pairing has no
clock (decision M), so the pairing server would have to survive seals, with
its key persisted, for as long as nobody answers.

### What a peer's state says, and what it must not

Every surface that lists peers shows one word for reachability, and all of
them get it from `trust.DescribeState` — the desktop's pill, the STATE column
of `ladulas peers list`, the badge on the phone. It was three copies of the
same `switch` in three packages before that, which is how they drifted.

**"Not connected" and "not available" are different facts, and which one a
missing link means depends on who does the dialling.** A machine listens on
`host:port`, so this instance dials it: no link is a machine that is not
there, and `connecting` while it tries and `offline` once a dial has failed
are both honest. A phone listens to nothing at all. It reaches *us* — when
somebody opens the app, when a push wakes it, when it polls (§11) — so a
phone with no link is a phone in a pocket, which is the ordinary state of a
phone and says nothing whatever about whether it can be asked to sign. Its
keys are one notification away (decision T), and calling it `offline` claims
the opposite.

So a peer that is not dialable gets **when it was last here**
instead: `last seen 4m ago`, `connected` while it is holding a call open, and
`waiting to hear from it` when this instance has heard nothing yet. That is the
question somebody actually has in front of them — a phone seen a minute ago and
a phone seen in March want different things done — and it is the same
distinction decision N already draws for the keys such a peer holds, which are
listed whether or not their holder is reachable. It said `connecting` forever
before this, on a dial that was never going to succeed against a device that
does not listen.

The age is said by whoever draws it, against their own clock: a view that
is kept carries `last seen` and the instant (`trust.DescribeStateWords`,
`PeerView.LastSeenAt`), and the window adds "4m ago" as it draws and as the
minutes pass (§14, decision CE, "Time is absolute").

**A peer that only asks this instance to approve is described the same way**,
for the same reason: nothing here dials it either, because it approves
nothing for us, so it is there when it comes to us — to ask, or to sync. It
reads `connected` while it holds a call open, `last seen 4m ago` once it has
hung up, and `listening` when this instance has heard nothing from it since
it started. Until 2026-12-15 it read `listening` whatever was known, which put
an agent machine that had called a minute ago and one silent since March
under the same word, and — worse — said `listening` about a machine that had
held a sync stream open all morning while the sync view called it connected.
`listening` is kept for the unknown case rather than `waiting to hear from
it` because the fact there is what this instance is doing, and an agent
machine with nothing to ask is not something to wait for.

Whether the peer is dialable is what tells the two apart, because it is what
the dialling is decided on: nothing can dial a peer that is not (`trust.Dialable`,
§3). Until 2026-10-14 this read "nothing can dial a peer whose record carries no
address", which is still how a phone looks — an address is the only path there
is. It says dialable because the address list stopped being the only thing the
rule is written for, and a surface that derived reachability from the list would
call a peer reached some other way a phone in a pocket. So the daemon computes it
from the record and sends it, as `PeerStatus.dialable`, and every surface reads
that: `trust.DescribeStatus` is `DescribeState` over the wire type, and the
window, `ladulas peers list` and the phone all describe a peer through it rather
than each carrying the same adapter. A client talking to an older daemon, which
leaves the field unset, takes a non-empty address list as proof
(`trust.StatusDialable`); that half stays true however many path kinds are added,
because a direct address is always a way to dial.

The path a connected peer is on is reported the same way, as `PeerStatus.path`:
`direct` — a pinned TLS connection to or from one of its addresses — `tunnel
direct` for the tunnel over a punched UDP path, `tunnel relayed <region>` for
the tunnel through a DERP relay (decision AY), and empty for a peer not in
contact. The ordinary path is not named on the pill, so a peer that read
`connected` still does; a path that is not the ordinary one is named after it
(`connected, tunnel relayed fra`). The word goes through `DescribeState` and
`PeerView.Path`, which this section makes the single source, rather than into
each surface separately; the desktop's peer sheet shows it as a row as well.

What is known about a peer's tunnel is a third word, sent as
`PeerStatus.tunnel` and chosen in one place, `trust.DescribeTunnel`, from the
record and what the raise is doing (`trust.TunnelFacts`). The set, in the order
the function asks: "tunnel off here", "peer offers no tunnel", "peer withdrew
its tunnel", "version mismatch (ours …, theirs …)", "peer offers a client key
only"; then, when the peer is on the tunnel, the path word itself ("tunnel
direct", "tunnel relayed <region>"); then what is holding the tunnel back —
"tunnel address stale, no direct path" (raises failing for a peer whose tunnel
is its only carrier, the withdrawn-region case), "tunnel offer stale", "fallback
to direct, because <reason>" (traffic left a tunnel that failed in use and is
waiting out its dwell), "tunnel in backoff until <time>"; and the ordinary
answers, "direct <address>" (on direct TCP, which a relayed tunnel yields to)
and "tunnel offered". Until 2026-10-14's second step it described only what
this instance held, because nothing dialled over the tunnel; the path words
were promised then and arrived with the dialling (decision AY), through the
same function as promised. `ladulas peers` and `ladulas status` print it as a
column and the desktop's peer sheet as a row.

**Where the answer comes from for a device that dials in**, since none of
the dialling machinery ever hears from it: every call a peer makes goes
through one of the two authorisation chokepoints — `authorize` for a peer
asking this instance to approve, `approverFor` for an approver collecting
work or fetching the rest of a diff — and both record the contact
(`peer.Node.saw`). A long poll for parked requests also registers as a
call *held open* (`peer.Node.holding`), which is as connected as a device
that does not listen ever gets, so a phone with the app open reads as
`connected` and one in a pocket reads as when it was last used. **So does
every call through the sync door** (`syncHandler`, decision BI): a sync
stream is held for as long as the pair is up, so a machine syncing with this
one is connected for as long as it is. Before 2026-12-15 the sync door only
stamped the contact, and the peer table and the sync process each kept their
own idea of who was connected — the merge had joined the channel and not the
bookkeeping. A new door on the peer channel that carries long-lived calls
registers them with `holding`, or the two views part again. Everything
a phone does is one of those calls: collecting what is parked for it, and
announcing the keys it holds. (`approverFor` was called `publisherFor`
while project browsing existed, which was the first call to run in that
direction; it never checked anything about publishing.)

It is in memory and not in the store. Presence is worth nothing after a restart
and stamping the encrypted store on every poll would be a write a second for a
fact that expires — which is also why the unknown case says `waiting to hear
from it` rather than "never": after a daemon restart, "never" would be a claim
about the phone when the truth is a claim about this instance. **A nil timestamp
is not a zero time**, either: `AsTime()` on an absent one gives the epoch, which
is how a phone nothing had heard from was reported as `last seen 20683 days
ago`.

A surface that wants to say more than the word has the fields to do it —
`PeerView.Dialable`, `PeerView.Path` and `PeerView.LastSeen` — and the desktop's peer screen uses
them to say, in a sentence, that a machine which reaches us is not a machine
that is missing.

### Optional network-layer hardening

Ladulås runs on any network; when it happens to be a tailnet, it can use
it (all of this is optional and auto-detected, never assumed). Two of the
three are still design rather than code, and are marked so — the `transport.Gate`
hook exists and admits everything until the WhoIs half is built:

* **Same-user gate** (*not yet built*): with a local tailscaled available,
  incoming connections could be checked via LocalAPI `WhoIs` and restricted
  to the same tailnet user's devices (Taildrop's rule) before any protocol
  bytes are processed. The gate seam is in place; the WhoIs lookup behind it
  is not, so today it admits every identity to the pairing surface and the
  app-level trust check is the whole of the door (§8, §15).
* **TOFU labelling** (*half built*): WhoIs node names would make pairing
  prompts confirmable — "new identity `SHA256:…` connecting from tailnet
  node `hugo-phone`" beats a bare fingerprint. That half needs the WhoIs
  lookup and is still design. The other half needs nothing: an instance can
  find its *own* node name by asking the resolver what its own tailnet
  address is called, and advertise that instead of the number, so the name is
  what the peer records and shows (§8, decision AH). Reverse DNS and a forward
  confirmation, no dependency, no daemon socket — and it is corroboration in
  the same sense as everything else here, because the identity key is what a
  pairing is checked against and an address list that has been lied to costs
  a failed connection rather than a wrong peer.
* **Bind policy** (built, decisions H, AH and AR): the listener binds where
  the user says, and where nobody has said it binds the tailnet and the
  local network together rather than every address it can find. Binding to
  public interfaces is an explicit opt-in — listening on the open internet
  is supported (the channel doesn't trust the network), but it should never
  happen by accident.

App-level identity keys stay authoritative in all cases: a compromised
Tailscale control plane can insert a node that WhoIs vouches for, which is
exactly the attack the app-level TOFU layer survives. Trust decisions key
on the identity key; the tailnet `Node.StableID`, when present, is recorded
as a corroborating attribute only.

## 8. Transport — **Decision A**

The app-level channel provides end-to-end mutual auth bound to identity
keys and assumes nothing about the network underneath. **Resolved: A1
(pinned TLS) with connect-go as the RPC layer (Decision D).**

**Option A1 — TLS 1.3 with self-signed certs and pinned-SPKI TOFU
(recommended).** Each instance wraps its identity key in a self-signed
cert. Server side `RequireAnyClientCert`, client side
`InsecureSkipVerify: true`; both run a custom `VerifyPeerCertificate`
pinning the SHA-256 of the peer's `RawSubjectPublicKeyInfo` (SPKI, not the
cert — reissuing a cert around the same key doesn't change the identity;
Syncthing's mistake avoided). Stdlib crypto; works natively with both
ed25519 (desktop) and P-256 (mobile) identities — the deciding argument;
Syncthing-proven trust model; and HTTP-shaped, so the RPC layer (below)
comes for free.

**Option A2 — Noise_XX (`flynn/noise`).** Cryptographically the most
elegant TOFU handshake (static keys exchanged encrypted, neither side needs
prior knowledge). But: X25519 statics only — P-256 mobile identities don't
fit at all and ed25519 needs conversion tricks, so mobile hardware keys
would have to endorse a software Noise key; plus DIY framing, rekeying,
multiplexing, and RPC; small single-maintainer dependency, no public audit.

**Option A3 — SSH protocol as transport (`x/crypto/ssh`).** Best
out-of-box fingerprint UX (`ssh.FingerprintSHA256`) and built-in channels.
But client/server asymmetry fits symmetric peers badly, request payloads
are opaque bytes so a message schema is needed anyway, and it drags in
SSH's whole negotiation surface.

**RPC layer on A1: connect-go over the mutually-authenticated TLS.**
Protobuf-defined RPCs on plain `net/http` (the pinned `tls.Config` plugs
straight in), full streaming support for the long-lived
approval-subscription stream, and far lighter than grpc-go. Alternative:
hand-rolled length-prefixed framing — adequate at these message rates, but
buys nothing except owning correlation/cancellation/versioning ourselves.

**Reachability and discovery.** Peers are configured as `host:port`; only
listeners (desktops/headless boxes) need to be reachable — phones always
dial out. Until 2026-10-14 this said "no NAT traversal is built in (§1
non-goals)"; two instances that both opt in to the tunnel upgrade now have
tailcat's (below, decision AX), as a second path beside the direct one and
never instead of it. A pairing on a LAN
does not need an address typed: the displaying side announces its window
over DNS-SD while the PIN is on screen, and a joining desktop or headless
box picks it from a list and dials the address it heard (decision AW, §7).
That is for pairing only — an established peer is still dialled at its
recorded addresses, never rediscovered. This paragraph planned, until
2026-10-14, an optional mDNS announcement "so the phone can find
`desktop.local` without typing an address"; that plan is superseded,
because phones pair by the QR, which carries the identity key a list
cannot, and so never browse at all. tsnet (an embedded Tailscale
node) stays available as an *option* for exotic embedders of the library,
but is not load-bearing — and embedding tsnet via gomobile on Android is
currently broken anyway (tailscale/tailscale#17311).

**What is bound and what is advertised are two lists** (decision AH). They
were one until 2026-08-21, and one list cannot be both: what a socket is
opened on is a fact about this machine, and what a peer is told to dial is
an instruction to another one.

The automatic policy binds **the tailnet and the local network together**,
tailnet first, and loopback only on a machine that has neither — having
first passed over every interface that is up but not running, and every
interface whose name belongs to a container runtime or a virtual machine
(decisions AH and AR). It used to bind all of them at once. On a desktop
with Docker and libvirt installed that was fourteen listeners, eleven of
which no peer could reach, and the same fourteen addresses were handed to
every peer that paired with it. The interface rules are what fixed that,
and they are the part of decision AH that stands unchanged.

**Between 2026-08-21 and 2026-09-04 the tailnet was bound alone when there
was one.** The argument was sound as far as it went: the tailnet reaches
the peer from anywhere and the LAN address only from the same building, so
a peer holding both spent reconnection attempts on the one that could not
work. What it cost was the bootstrap. A tailnet that is down, or that
NetworkManager and tailscaled are still arguing over, is a machine that
cannot be paired with from the next room, although its LAN address is up,
reachable and typed into the phone — because that address was neither
bound nor advertised, and `ladulas listen set` was the only way to it. The
tailnet here has been flaky enough for that to be the ordinary case rather
than the exception, and a default that needs the flaky component to work
before anything can be set up is the wrong default. So both are bound. The
cost that was the reason for one tier has meanwhile been paid down on the
dialling side: the address that last worked is tried alone until it has
failed three times, so a phone away from home does not sweep the LAN
address on every round, and when it does the failure reported is the most
informative rather than the last (below). What must not come back is
loopback beside them: that is the half of the 2026-08-21 list that told
every peer to dial itself, and it is still advertised only by an instance
that has nothing else.

What gets advertised is that list with two changes. A tailnet address is
advertised under its **node name** first — `horatio.tailnet.ts.net:7373`
before `100.74.235.31:7373` — which is the string a person recognises on the
other machine and is stable in a way the address is not; the address stays
behind it, because the name resolves only for a peer whose MagicDNS is on.
And loopback is advertised only by an instance that has nothing else, since
telling a peer on another machine to dial `127.0.0.1` is telling it to dial
itself.

`--peer-no-tailnet-names` (`LADULAS_PEER_NO_TAILNET_NAMES`) turns the name
off and advertises the bound list as it is. It is a diagnostic, not a
preference, and so a daemon flag rather than a stored setting: with it a
peer dials only the numbers it was given and never asks a resolver, which is
how a fault in the name lookup or in the IPv6 path a name can resolve to is
told apart from one in the channel. It was added on 2026-10-16 while
looking at a phone whose Tailscale stopped passing traffic after Ladulås
had used it — the extension kept sending and stopped receiving, and a
toggle cured it — and it says nothing yet about whether the name was
involved.

Which it did, and the consequences were not confined to a wasted
connection. **An address that answers with our own identity is not an
impostor**: the dialler compares the pin it met against its own before it
compares it against the peer's, and an address that turns out to be this
machine is skipped rather than reported. And when every address fails, the
one reported is the **most informative** — a peer that answered as somebody
else over a connection that was refused, and a refusal over a name that would
not resolve — rather than the last one tried, which by construction is the
one nobody expected to work. All three of those are one bug's three parts,
written up in `bugs/an-identity-mismatch-that-was-a-loopback-address.md`: an
unreachable peer reported "the peer is not the expected identity", naming
fingerprints that did not match because one of them was ours, and the store
that was actually sealed went unmentioned. Do not report a peer's identity as
wrong on evidence gathered from a socket on this machine.

**The name is looked up when somebody asks, not when the channel binds.**
That is a correction rather than a refinement: it was resolved once, inside
the bind, and whatever the resolver said in that instant was what every
later reader got. Binding is the worst moment to ask. It happens seconds
after the daemon starts, which on a machine where NetworkManager and
tailscaled are still arguing over the tailnet link is exactly when MagicDNS
is not there — and the failure is silent by design, because the address is
the documented fallback. So an instance would come up advertising the
number, keep advertising it for as long as the channel stayed up, and a
pairing made in that window would write the number into the peer's trust
record — and, until decision AQ, for good, since nothing refreshed one. A
convenience that degrades under a transient fault is fine; one whose
transient fault is written down permanently is not.

Asking at the point of use makes it self-healing, and a small cache in
front of the resolver is what makes that affordable — five minutes for a
name that resolved, thirty seconds for one that did not, because a name is
stable and a failure is a question worth re-asking soon. Only the pairing
paths and `ladulas listen` ask; `ladulas status` and the window's poll
report what was **bound**, so nothing on a four-second timer touches a
resolver. A lookup that finds nothing logs once at `debug` rather than once
per question — the original bug went unnoticed because nothing said
anything at all, and a feature that degrades in silence is one discovered
by comparing two screens.

**A peer says where it can be dialled every time the two are in contact
anyway, and its word replaces the list (decision AQ).** A trust record used
to keep the addresses the peer advertised at the moment of pairing and
nothing ever wrote them again, which made the record a photograph of one
moment on one network: the wrong number above was carried for good, a
machine that later began advertising its LAN address stayed dialled over
the tailnet alone, and a list pruned of docker bridges on the peer stayed a
dozen long here. The only repair was `peers forget` and pairing again,
which spends a human ceremony on bookkeeping. There is no new RPC for it;
the list rides on calls that are already made. An approver says it on every
presence heartbeat, which is the stream a requester holds open to it. A
requester says it as it opens that stream, which is the one time an
approver — a machine that only ever dials a requester back, for a diff
or to collect — hears from it. And a requester says it on every
`FetchPending`, because a phone holds no stream and is dialled by nobody,
and the poll is the one call it reliably makes (§3). The receiving side
rewrites its record when the set differs, and reconciles so its links work
from the new one. Three rules keep it from being a way to lose a peer. An
empty list says nothing and changes nothing: nothing that arrives over the
wire empties a record, and an instance with its channel off is not thereby
forgotten as a machine that once listened. The address this instance is
reaching the peer on right now with a direct dial stays on the list whether
or not the peer names it, for the reason a pairing puts the dialled address
first — reaching a machine is better evidence than being told about it, and
a typed address through a forwarded port is one the peer does not know it
has. ("With a direct dial" was added on 2026-10-14; see the next paragraph.)
And the peer
is authenticated by the channel and can only rewrite its own record's dial
list, with every address on it still dialled against its pinned identity,
so the most it can do is send this instance's connection attempts somewhere
that will not authenticate as it — which advertising an address at pairing
already let it do.

**A path is not an address (2026-10-14).** Everything above assumed that the
way a call reached a peer and the address it dialled were one fact, because
the only way to reach a peer was a TCP connection to one of its addresses. A
link's and the dialer's `preferred` is the address that last worked; the
reached-address rule keeps it on the list; the joining side of a pairing
writes the address it dialled first. All three are right for a direct dial,
and each goes wrong for a path that is not one. Nothing on such a path
updates `preferred`, so the last direct address before the switch would be
kept and re-added on every beat — a laptop that moved off its home LAN onto
another path at home and then went to a café would carry `192.168.1.10` for
good, which is exactly the pruning decision AH exists for, undone — and when
that path dropped the presence loop would spend three rounds on the one
blackholed address before sweeping. Setting `preferred` to the other path's
endpoint instead would write that string into `TrustRecord.Addresses`, where
the direct dialler tries to connect to it; and a pairing reached through a
relay would record the relay's short-lived address first, for the life of
the pairing.

So a call reports the **route** it took — a path kind, and for a direct one
the address — and only a direct route touches the address machinery
(`pkg/peer/path.go`). A link that comes up over any other kind keeps its
`preferred` but marks it unverified: not put first, not tried alone by the
presence loop, and not reported as the reached address, so a fallback sweeps
the whole record instead of trusting a stale guess, and the next direct
success puts things back. The dialer, which has no presence loop, simply
forgets it, so its next direct call races. And **only a direct `host:port`
is ever written into an address list** (`trust.DirectAddresses`): the
dialled address and the advertised list at pairing, on both sides, and the
list a beat carries. Every address a pairing or a beat produces today is
one — the dials are TCP dials, which take nothing else — so this keeps out
nothing that could have worked. The kinds were in the code before a second
one was, so that the rule did not have to be discovered in three places when
it arrived. The second is the tunnel (below, decision AY): its server
address is a field of its own on the record (`TrustRecord.tunnel`), never an
entry in `Addresses`, never `preferred` and never the reached address, and a
call through it reports `pathTunnel` with no address at all. Rejected:
letting a path's endpoint stand in for an address, which is each of the
three failures above.

**The tunnel upgrade (decision AX, 2026-10-14).** Two paired instances that
both have tailcat, and have both turned the upgrade on, exchange tunnel
credentials over the pinned channel and can then reach each other's peer
listener through [tailcat](https://github.com/tailscale/tailcat): a
WireGuard tunnel that finds its peer through a DERP relay, punches a direct
UDP path when it can, and stays relayed when it cannot. Decision AX built the
listening half and the bookkeeping, and for one step an offer was held,
admitted and described while links still took the direct path; decision AY
is the dialling half — raising clients, the path order, switching without a
presence change — described after the listening half below.

*Pinned TLS stays inside the tunnel.* The tunnel never authenticates an
instance. Every connection through it runs the same TLS 1.3 handshake, each
side pinning the other's SubjectPublicKeyInfo, with connect-go above it, as
a direct connection does; decision A1 is unchanged, and tailcat is judged
only as a NAT traversal layer under it. The tailcat keys — one server node
key, one client node key and a WireGuard pre-shared key per instance,
generated once and kept in the encrypted store beside the identity key
(`TunnelSettings`) — are transport credentials: they decide who can *reach*
the handshake, never who is on the other end of it. On a phone that
difference is real, since the identity stays in the Secure Enclave: a stolen
store reaches the handshake and cannot complete it as the phone. This is not
decision A2's rejected shape, a software key the identity endorses once and
that then does every handshake in its place — the node keys are exchanged
*under* an authenticated session, and nothing ever accepts one instead of
the identity. Trusting the node key as the identity was considered and
rejected: it loses the hardware-resident phone identity and the
fingerprint-based pairing confirmation, and hands channel authentication to
an experimental stack whose own security policy says its threat model
"hasn't historically included malicious adversaries".

*What the tunnel's own crypto buys is not relied on.* Tailcat's pre-shared
key gives post-quantum confidentiality and keeps the DERP operator out of
the tunnel; the pinned identity already does the second, and Go's TLS 1.3
negotiates hybrid X25519MLKEM768 by default, which does the first — for as
long as nobody sets `CurvePreferences`, `GODEBUG=tlsmlkem=0` or a FIPS
build, because a peer that drops the hybrid falls back to plain X25519
*without any error*. So the invariant is a test,
`TestHandshakeNegotiatesHybridKeyExchange` in `pkg/transport`, which
handshakes a real client against a real server and asserts
`ConnectionState.CurveID == X25519MLKEM768`. The pre-shared key stays on
anyway: it is tailcat's default and costs nothing.

*Turning it on is a public exposure in decision H's sense, and is described
as one.* Decisions H, AH and AR keep the TCP listener off public interfaces
unless somebody opts in; the long-lived tailcat server makes the same TLS
listener reachable from anywhere through DERP and hole-punching, for any
key the allowlist admits. The allowlist is defence in depth on an
experimental stack, not a stronger outer door than the TLS handshake. So
the upgrade is **off until turned on**, per instance — `ladulas tunnel on`,
`SetTunnel` on the control socket, or the switch in the desktop's instance
settings — and every surface that offers the switch shows two sentences
beside it, from the daemon so they cannot drift: what turning it on exposes,
and what the DERP operator learns (`app.TunnelExposure`,
`app.TunnelMetadata`). The cost of the layering is a second handshake, an
MTU of 1280 and a gVisor TCP stack per connection.

*The offer.* `TunnelOffer` carries the versions an instance speaks (ours,
not tailcat's — bumped whenever the pinned tailcat changes its address or
wire format incompatibly, so a peer on an older build stays direct rather
than failing), its long-lived server address (`tc…`, region and pre-shared
key embedded; empty on a phone) and its client node public key. It rides
wherever decision AQ already puts addresses — `WatchRequest` and every
`PresenceEvent`, `FetchPendingResponse` — plus pairing (`PairRequest` and
`PairResponse`, `PairFinishRequest` and `PairFinishResponse`) so a new pair
has it from birth, and **`FetchPendingRequest`**, because a phone holds no
stream and its own offer would otherwise have no way back except a
re-pair. Three states, and the second is the reason for the third: *absent*
says nothing and changes nothing, as an empty address list does; *present
with no versions* withdraws — the peer clears the fields it holds, takes
the client key off its allowlist and stops raising — and a build without
tailcat or with the upgrade off sends this form on every carrier, so that a
user turning the upgrade off, or a reinstall from a build without it, does
not leave every peer raising a tunnel that will never come up; *present
with versions* is an offer. A withdrawal from a peer that never offered is
not written down, because it is every upgrade-off instance's ordinary beat
and recording it would turn "offers no tunnel" into "withdrew its tunnel".
A node whose server has not started yet sends nothing rather than the
withdrawal: the address it will have is the one it had, since keys and
region are persisted, and a beat saying "withdrawn" while the server came
up would cost every peer its allowlist entry for nothing. The same holds
for a node that is closing its tunnel at seal or shutdown, which takes a
moment while tailcat tears down its engine: it is going away, not turning
the upgrade off, so it says nothing too. The first version cleared the
tunnel before closing it and sent the withdrawal in that window, which
turned every seal and restart into "withdrew its tunnel" on its peers.

The record is rewritten **on change only**, by AQ's rule — an offer rides
every beat, and a store write per heartbeat is the cost §7 rejects for
presence — with `tunnel_updated_at` beside it. The offer is stored on
`PendingPairing` as well as `TrustRecord`, because convergence happens
before there is a record, and moves onto the record when the pairing
completes. **Stale offers age out**: one that no beat has re-confirmed for
`peer.DefaultTunnelStale` (fourteen days), or one that the peer's direct
contacts have kept contradicting by carrying no offer at all for longer
than ten minutes (a peer reinstalled from a build older than the offer),
stops being raised until the next offer arrives. Kept contradicting,
because a peer whose server is starting sends nothing for a moment as
well; the first version counted a single absent beat, and so aged every
peer's offer out on every unseal, every DERP-map retry and every re-save
of the setting.
The confirmation is kept in memory, like presence, and falls back on
`tunnel_updated_at` after a restart. **The exception is a peer with no
direct address**: its tunnel is the only carrier the next offer could
arrive on, so ageing its offer out would strand the pair for good with
nothing gained — §8 first said every stale offer stops, and that was
corrected before it was built.

*The allowlist.* The long-lived server admits the client keys of the trust
records and of the pending pairings, and nothing else; the set is rebuilt
from both every time a server starts, which is every unseal. It is built
against tailcat's `AllowClient` hook (on `main` at `52fbad3`, not yet in a
tagged release) with a concurrency-safe `KeySet`, so admitting a key and
revoking one cost nothing: a peer's rotated key replaces the old one, a
withdrawal removes it, and a revoked peer, a declined pairing and a
withdrawn one are removed and their client dropped with
`DisconnectClient` — which stalls the client's connections rather than
resetting them, so they time out. Revocation does not depend on it: the
trust record is gone, so the next handshake fails the gate whatever the
allowlist says. Keys arrive only over pinned TLS or inside a completed PIN
exchange, read only after the proof verified (decision AV), so "admitted
only over an authenticated channel" holds; both sides admit on spend,
because in a desktop pair either side may settle and either may dial. On
tailcat v0.7.0 the allowlist was add-only and revocation meant restarting
the server, dropping every other peer's tunnel once; that restart design is
not built, and pinning `main` is why.

*The tunnel listener has its own gate* (`transport.Server.ServeTunnel`,
`peer.tunnelGate`). The tailcat server's listener on the peer port is
served by the same handler behind a narrower door. It admits an identity
with a trust record, or with a pending pairing written down here, and only
when the tailcat client key the connection came from (`Server.PeerKey`) is
the one that identity offered — so a leaked client key reaches nothing an
unpaired identity could use, and a paired identity comes in through its own
tunnel only. It **never** admits an identity because a pairing window is
open: that admission belongs to the bound listener and the pairing server
(§7, decision AZ), and a door reachable from every DERP region that let
strangers in while a PIN was on screen would be a guessing surface open to
the world. A
second check per request refuses the pairing RPCs to everybody, and
everything but `SettlePairing` to an identity that is only pending;
`SettlePairing` checks for itself that the session is the caller's own.
And `RemoteAddr` is the path rather than the in-netstack address that looks
like a tailnet one — "tunnel, direct" or "tunnel, relayed via DERP
<region>" — because every prompt and pairing card shows it.

*The region is part of the pair's contract.* A tailcat address embeds the
listening side's whole DERP region, and a client reaches a server only
through it. For a pair with a direct path a changed address costs nothing —
it goes out on the next beat over the direct fallback — but for the pair
the upgrade exists for, a café laptop and a home desktop with no tailnet,
the tunnel is the only carrier and a changed address has no way to arrive.
So the region is **persisted and never re-picked implicitly**: the first
start fetches the DERP map, picks the nearest region by latency and stores
it before the server starts, and every later start sets `Server.Region`
and fetches no map at all — re-picking on each start, the library default,
would strand every off-LAN pair on every unseal. The server is started in
the background, never in `Serve`'s path: a first pick can take half a
minute against a DERP map that does not answer, and the links and the peer
listener — which decision AJ's budget is spent waiting on — must not wait
for a feature whose lateness costs nothing but itself. Nothing is offered
until it is up, so the order "server, then offer" holds either way. A
node that has closed its tunnel takes no new one, so a toggle racing a
seal cannot start a server, holding the store's tunnel keys and a DERP
presence, that nothing would close. The default fleet is
Tailscale's public one, through tailcat's map at
`https://tailcat.dev/derpmap.json`: free, throttled, logging metadata, and
the default anyway, because a tunnel that stays off until somebody runs a
`derper` is one almost nobody turns on, and a relay of our own as the
default is author-hosted infrastructure on the path, which §1 objects to
most. `ladulas tunnel derp-map <url>` points the next pick at a self-hosted
map; `--repick` forgets the region deliberately, and says that it strands
every pair whose only path is the tunnel. The grace period that would keep
the old region serving beside the new one until every peer has the new
address is not built; until it is, a re-pick is a deliberate break. A
peer-supplied region is something this instance would connect to, and is
held to §11's rule before it is written down. A relay in this instance's
own DERP map passes as one of ours; the map is the one a region pick
fetched, or, for a tunnel that did not pick this run — a client-only one,
or a server whose region was persisted earlier — one fetched in the
background for the purpose (decision BA). Before that such a tunnel knew
its own region or nothing, and refused a self-hosted relay the configured
map names. A refused offer is dropped rather than remembered as refused,
so the next beat or poll that carries it is checked against the map again.

*Where the code is.* `pkg/peer` declares a `Tunnel` interface, and
`pkg/transport` the listener, connection and gate it serves through, so
that no package a phone links without asking links tailcat. `pkg/tunnel` is
the only package that imports it (decision BA; it was `internal/tunnel`
until a phone needed it). `internal/app` builds a tunnel through a factory
a binary hands in (`app.Config.Tunnels`), `internal/tunnel` is that factory,
and `cmd/ladulasd` and `cmd/ladulas` (for `ladulas agent`) are what hand it
in; a phone's core calls `tunnel.Open` with a client key only. Every other
package under `pkg/` reaches no `tailscale.com` package, and
`internal/phonebuild` fails the tests when one does (§21). The interface was
first drawn in strings, byte slices and integers on the belief that
`gomobile` would bind it; it never binds anything here (§21), and the shape
is kept because it is a fine shape, not because it is required. A build
with the `notailcat` tag has no tunnel and sends the withdrawal form. The
module's `go` line is 1.27.1, which tailcat requires; `go mod tidy` ignores
build tags, so this moves every `pkg/` consumer to 1.27.1 too. A nested
module for the binaries would have kept the root at 1.26.5, and was not
taken: a two-module repository for one release's toolchain gap is more
cost than the gap. The dialling half (below) adds `Tunnel.Raise`, which
returns a `peer.TunnelClient` (ping, dial, close, deadlines as Unix
nanoseconds), and `Tunnel.ClientPath`, the server's view of one client key,
both in the same bindable terms; and `transport.NewTunnelClient`, which is
`NewClient` with every connection opened through a tunnel.

**Dialling over the tunnel (decision AY, 2026-10-14).** The listening half
made a tunnel something a peer could offer; this is what takes it. Every
rule here exists because the obvious version of it breaks something the
direct path already does well.

*Who raises a client.* "The side that dials" is not one side. Three things
dial: a requester's link to each approver; both sides of a mutual pair,
since `Reconcile` links every peer that may approve; and an approver dialling
back to a requester through the dialer, for diffs and collection (and,
until §6 was removed, for documentation and its sync).
So **every side that issues RPCs to a peer raises its own client** to that
peer's server address (`pkg/peer/raise.go`, `tunnelPath`), and every side
with a server admits each peer's client key, which the listening half
already did. A link holds its client for as long as it lives — a mutual
pair has one in each direction, which is expected. The dialer raises one on
demand, only for a peer whose offer names a server this instance can raise
against, and a reaper closes it after five minutes unused
(`DefaultTunnelIdle`): `CloseIdle` drops pooled connections, and a raised
client is a whole network stack under them, so it needs a reaper of its
own. The reaper's idle test and its teardown are one hold of the tunnel's
lock, so a dial-back that takes the client in between is never handed one
that is about to close. Turning the upgrade off (`SetTunnel`) drops every
dialer's client at once rather than at its next call: each is a whole tailcat
stack with its DERP and WireGuard sessions, and switching off a public
exposure (decision AX) should end it. Without the dialer's client, a
dial-back would fail off-LAN in exactly the case the upgrade is for: the
approver at home fetching the rest of a café laptop's diff would dial the
laptop's unreachable direct addresses. The engine count is one server, one client
per peer and direction in use, and one pairing server while a code is
displayed with the tunnel up (§7, decision AZ).

*Raised in the background, proved by the pinned Ping.* A raise builds the
client against the server address, waits for tailcat's own MEOW
acknowledgement, runs the pinned TLS handshake through it against **the same
fingerprint** a direct connection pins, and calls `Ping`. Only a pinned Ping
that succeeds over the tunnel counts as established; a tunnel that comes up
and reaches somebody else is a failed handshake, not a new peer. The region
rule is applied again at the raise, since the local DERP map it is held
against may have changed since the offer was written. The Ping carries this
instance's offer and its answer carries how the far server sees this client
(below). `Ping` answers any paired peer for this, not only one that may ask
for approvals — it used to require the requester direction, and the
dial-back that raises a client is an approver calling a requester, which by
construction may not ask it for anything. Liveness and the tunnel's path are
all it says, and the pairing entitles a peer to both.

*No call waits on a raise.* A call uses whichever path is established. A call
made with no established path **races** the raise against the direct probe
(`Node.arrange`, `pkg/peer/route.go`): a raise is started if none is under
way and the backoff allows, the probe — the same bare TCP connect race
`reachableFirst` has always run — runs beside it, and the first to win
decides the order, inside a five-second window. A direct address that
answers wins at once; a raise that comes up punched wins at once; a raise
that comes up relayed waits for the probe, because direct TCP outranks it;
and with neither, the addresses go first with the tunnel behind them,
resolved when it is tried, so a raise that finishes while the addresses time
out is still used. The raise's own timeout (twenty seconds) bounds only the
background attempt. This holds for all three call shapes: the link's
presence, the link's calls, and the dialer's calls. A sequential "raise, then
fall back" was the obvious alternative and was rejected: it would spend
decision AJ's ssh login budget per holder, turn decision AT's cheap
fall-through to the next holder into a wait, and push a woken phone past its
wake grace into the loud alert.

*An embedder may make the connections itself.* `peer.Options.Dial` (and
`transport.ClientOptions.Dial` under it) is the one function every direct
TCP connection to a peer goes through: each address the probe races, and
each connection a direct client's calls run over, held to `DialTimeout`
like the default. Nil is a plain `net.Dialer`. Pairing's first contact and
the tunnel do not go through it, since neither is a direct connection to a
peer the node already knows. It was added on 2026-10-16 so that the phone
could serialise its connections, or refuse those to a named machine, while
finding out what about its traffic stops an iOS Tailscale extension from
receiving (the phone's own architecture has the diagnostics); nothing in
this repository sets it.

*A path change is not a presence change.* The link's presence stream is
held on one path at a time, and the link moves between paths
**make-before-break**: the new `Watch` is opened over the better path and its
first beat received, the link's path is moved, and only then is the old
stream closed. When the path it is on breaks, every other path gets one
attempt before anything is declared lost. Neither goes through
`link.failed()`. That is the point: `failed()` is the link going down — it
empties the offered keys, so the SSH agent's list goes blank for the length
of a reconnect and an ssh started in that window gets "no identities", and
the next success pushes grant activity and logs a new link. A switch done
that way was the obvious implementation, since a stream that ends already
calls it; the switch and the fallback are written to avoid it, and log "the
link to a peer changed path" or "fell back to another path" instead of
"linked to a peer". A call that happens to succeed over the other path while
the stream holds one does not move the link either: which path the link is
on is the stream's to say (`link.called`). The same goes for the offered
keys a beat refreshes: a `ListKeys` that broke on the way, or a tunnel target
not up to ask through, leaves the set as the peer last said it, and only a
refusal empties it. Clearing on any failure, as the single-path link did,
blanked the agent's list whenever a beat raced a tunnel failure during a
fallback — the very blank the switch is written to avoid.

*Not answering is not an answer.* A request-path call whose only target is a
tunnel that is not up — a tunnel-only peer asleep, or its tunnel in backoff
— has asked nobody, and returns an error saying so (`TunnelError` wrapping
"the tunnel is not up"; for a key holder, `ErrHolderUnreachable`). It does
not call `link.failed()`, since presence is the link's own loop's to judge.
For a while it returned no answer and no error: the approval engine reads a
nil error as a final word, so one sleeping tunnel-only approver denied every
request the instant it was asked and dropped the other approvers' prompts
with it, and `RemoteSign` stopped at a nil response instead of falling
through to the next holder as decision AT says. Likewise a call that runs
out its *own* deadline through the tunnel says nothing against the tunnel and
does not tear it down: a diff fetch outliving thirty seconds over a slow
relay used to drop the tunnel the link's presence stream was riding on.

*Which path wins.* **A tunnel with a punched direct path, then direct TCP,
then a relayed tunnel**, re-evaluated on beats. A relayed tunnel can always
be raised while DERP is up, so "the tunnel whenever it is up" would send a
tailnet pair, or a LAN pair whose punching failed, through a throttled relay
with a direct path that answers in milliseconds beside it, and give the
DERP operator every pair's traffic timing. So a relayed tunnel yields to any
direct address that answers the probe, and carries traffic when none does.
The dialling side learns which kind it has from the listening side: the
server reports its `Server.Status()` view of the caller's client — punched,
or relayed and through which region — on every `PresenceEvent` and in the
`PingResponse` (`TunnelPathReport`). That is cheaper than probing with
`DiscoPing`, which is all the dialling side has of its own, and it is said
by the side that knows. A fresh tunnel counts as relayed until a report
says otherwise, because tailcat starts on DERP and punches a few seconds
later. A link hears on every beat. The dialer holds no stream, so once a
heartbeat, when a dial-back on the tunnel would otherwise re-race the probe,
it Pings through the tunnel instead and takes the answer's report
(`tunnelPath.refresh`): a tunnel that has punched since the raise then keeps
the call ahead of direct TCP, and one still relayed goes on to the race. It
used to learn only from the raise's own Ping, which runs before punching and
so nearly always said relayed; a dial-back read relayed for its whole life,
lost the precedence to any direct address that answered, and paid the probe
once a heartbeat. Bulk flows follow the same path as presence and approvals; splitting
them is not worth a second path machine. *Rejected:* direct first, tunnel
only when direct fails — it sends nothing through DERP for pairs that can
reach each other, but gives up the tunnel's punched path for pairs whose
direct TCP path is fragile, which is the address machinery's whole history.

*On a phone, the tailnet ranks last* (2026-12-07). A phone's node sets
`peer.Options.TailnetLast`, and for it the order is **a punched tunnel,
then a direct address outside the tailnet, then a relayed tunnel, then a
direct address inside the tailnet.** The reason is the iOS app: a dial to
a tailnet address there goes through the Tailscale network extension,
which hangs under the app's load, while the tunnel is tailcat in
userspace with none of the extension's limits. So for a phone, "direct
TCP" to a tailnet address is the least healthy path it has, not the
second best, and the tunnel's credentials having been exchanged ahead of
time (the offer on every beat) is what lets it step around a hung
extension without a new trust step. A tailnet address takes no part in
the phone's race, since answering a TCP connect is exactly what a hung
extension can still do; it stays in the list behind the tunnel as the
last resort. Where no tunnel can be raised, the ranking does not apply
and a tailnet address is ordered like any other. A desktop leaves the
option off: its tailnet is the kernel's, and the order above stands.

*Preferred while it works, never exclusive.* When the tunnel cannot be
raised, calls take the direct dialler under its existing rules. The strict
reading — once upgraded, never dial direct again — was considered and
rejected: a laptop and a desktop on the same Wi-Fi with the uplink down
could not approve a commit, and the day the public DERP fleet is throttled
or withdrawn every upgraded pair would stop until somebody did something,
which is Krypton's failure and the case §1 was written to prevent. And the
first thing done over a direct contact after a raise or the tunnel has
failed is to say the offer again, so an allowlist entry the far end lost
heals itself: a link's stream carries the offer whenever it opens, which
covers a fallback, and otherwise a Ping carrying it goes over the direct
address (`Node.reoffer`).

*Hysteresis and backoff.* A tunnel that failed while in use is torn down and
is not preferred again until it has been raised again and has held for a
dwell of three minutes (`DefaultTunnelDwell`); while it waits out the dwell
it is the fallback position, used only when nothing direct answers. Without
it a tunnel flapping on a bad uplink drags a link between paths on every
beat. Raises that fail back off between the presence loop's floor and
ceiling, never past the ceiling — so a desktop unsealed after a long seal is
back on its tunnel within a minute — and the backoff resets when the peer's
presence comes back over any path, or the tunnel has held for the dwell.

*How a failure is reported.* A tunnel that was never reached has its own
error type (`transport.TunnelError`) and its own rank in the failure
ranking, above an address that refused and below anything that answered.
Before it had one, a raise that timed out and a refused direct address tied
— both "nothing answered" — and the later won, so the report would read
"reach 192.168…: connection refused" and hide that the tunnel was the path
expected to work. A tunnel that got an answer — the wrong identity, a gate
refusing the client key — ranks as the answer. A call through the tunnel
that fails on the way, rather than in an answer, tears the tunnel down
(`transportFailure`): a refusal or a not-found came back over a path that
works.

*What it shows.* The path word (`tunnel direct`, `tunnel relayed <region>`)
and the tunnel's state word (§7) come from `trust.DescribeTunnel`; `ladulas
status` prints both, plus an **inbound tunnels** section listing the peers
whose clients are connected to this instance's server as the server sees
them (`StatusResponse.inbound_tunnels`); and `ladulas_peers` carries a `path`
label, with raises, failures, switches, fallbacks and re-offers counted in
`ladulas_tunnel_events_total` (observability.md).

*Not in this step.* Phones on the tunnel, whose core half — a client-only
tunnel and its offer — arrived with decision BA. This list also named settling a
pending pairing over the tunnel and the pairing server until both arrived
with decision AZ (§7), and the dialer hearing whether its tunnel has punched
in its first draft, which it asks once a heartbeat now, above.

**A link is not up until the peer has said something.** The presence stream
is what tells this instance whether there is anybody to ask before it has
anything to ask, and it used to be treated as established the moment the
client returned it. It is not: connect hands back a stream as soon as the
request has been queued and keeps the transport error for the first
`Receive`, which its own comment on `CallServerStream` says outright. So a
laptop asleep with its lid shut was logged as "linked to a peer" every
twenty seconds, marked online, and sent the grant activity that a link
coming up hands over — and, worse, the loop over the peer's addresses never
advanced past its first entry, because the address that could not be reached
never reported that it could not be reached. The first heartbeat is free
evidence and costs nothing to wait for: `Watch`'s handler sends one before
it waits on its ticker, so a stream that yields nothing is a peer that is
not there.

**Failing over is rationed rather than free.** Once the loop works, a peer
that is merely asleep charges a dial timeout for every address in its trust
record — and a record written before decision AH holds every address the
peer could see, including its container runtime's, fourteen of them on an
ordinary desktop. So the address that last worked is tried alone for three
consecutive failures before the rest of the record gets a turn. A peer
coming back on the address it left on never reaches the sweep; one that has
genuinely moved is found inside the minute the backoff ceiling promises.
The call paths do not ration it — a signature somebody is waiting for tries
everything it has, because it is not on a timer and there is no next round.

**A pooled connection is a claim about the network, and a host that knows the
network changed says so.** A call with no link keeps one client per peer and
remembers the address that reached it, so the second page costs no handshake
and no race; and the connection under that client is HTTP/2, so the listing,
the poll and the sync manifest all ride on it together. That is also how it
fails: a phone that was woken for an approval opened a connection to the
address that won the race, iOS suspended the process, and four minutes later
the app came back and wrote its first request into a connection the tailnet
had long since forgotten — every project row on the screen said "could not be
reached" with the same `read tcp` error, while the peer pill beside them said
"reached", because the fresh probe found the machine that the stale
connection could not. Two things answer it. `transport.IdleConnTimeout`
(90 s) is the general rule: a connection nothing has used for that long is
not reused, which catches the long absences — a lid closed overnight, a
laptop moved between networks — on every kind of host. `Node.CloseIdle` is
for the host that knows better than a timer: a phone coming to the
foreground calls it before anything else is dialled, and it drops every
pooled connection while keeping the client, the links and the remembered
address, because the network moving says nothing against the address that
worked and everything against the socket that was open to it. The link's
presence stream is left alone — it is a live request, not an idle
connection, and one that died with the network is found by its own read
failing, which is what the backoff is for.

**A raised tunnel client is the same claim, one level down** (decision BA).
A phone carrying the tunnel holds a whole tailcat stack per peer it has
raised against — a DERP connection and WireGuard sessions — and iOS cuts a
suspended app's sockets without a word, so a client kept across a
suspension looks established and reaches nothing, and the first call
through it waits out its timeout before the race falls back. CloseIdle
cannot reach it: it drops pooled connections, and the client is the stack
they run over. `Node.DropTunnelClients` closes every raised client, the
links' and the dialers', and keeps the tunnel, the offers and the
addresses each client was raised against, so the next call that wants a
tunnel raises one and races it against the direct path like any first
call. The phone calls it going to the background and coming back. Before it
existed the apps did the same thing by handing the node a fresh tunnel,
which withdrew the offer and re-made it and reconciled every link each
time the screen locked, and still left the links' clients alone: a link's
client was dropped only when the peer's address changed, which a new tunnel
on this side is not. `SetTunnel` drops the links' clients now as well as
the dialers', so `ladulas tunnel off` ends every raised client at once.

**The far end says which path a phone's held call came in on.** A phone is
never dialled, so its status on a desktop comes from the calls it holds
open there (§7), and those were described as `direct` without looking,
which was true until a phone could collect through the desktop's tunnel
listener. `transport.PeerIdentity.Tunnelled` marks a call that came through
a tunnel listener, and a held call that did is described by the server's
own view of the client — `tunnel direct`, or `tunnel relayed <region>` —
unless a direct call is held beside it.

The protocol (sketch — to be specified precisely in a follow-up):

* `PairStart` / `PairFinish` — the two rounds of the PIN exchange, which
  spend the code and carry the direction the displaying side declared
  (decision AV); `SettlePairing` converges on the pending pairing that
  produces (decision M). `Pair`, the ten-character code's HMAC proof, stays
  for the overlap release only.
* `ListKeys` — keys a peer offers this requester (public halves +
  metadata), letting a keyless agent answer `SSH_AGENTC_REQUEST_IDENTITIES`.
* `AnnounceKeys` — the same list, sent the other way, by a holder that
  cannot be dialled. A phone is the side that can always dial, so it says
  what it offers rather than waiting to be asked, the way it already says
  where it can be woken (§11). The requester remembers it exactly as it
  remembers an answer to `ListKeys` (decision N).
* `RequestApproval` — typed request (ssh-auth | git-sign | key-list |
  pairing | admin) with the parsed context from §4/§5; streamed so the
  requester can cancel on first-response-wins.
* `RemoteSign` — payload + key ref; returns the signature. Implies an
  approval on the key holder per its own policy (§9). The key holder rebuilds
  the SSHSIG wrapper and re-classifies the payload itself, so the prompt it
  shows is a parse of the bytes it is about to sign rather than of the
  requester's account of them (§5). A holder that cannot be dialled is
  asked through the inbox instead: the same request is parked, the wake-up
  is sent, and the signature comes back on `AnswerPending` beside the
  decision — one road, two directions of dialling, and the holder's
  reconstruction and its engine are the same code either way.
* `FetchDiff` — the rest of a diff the caps cut short, asked of the requester
  about a request it currently has out to the asking peer, and only then.
* `MakeStrict` — the marks a card offers on what a request hands over,
  asked of the requester under `FetchDiff`'s rule, by label; it only
  tightens and answers nothing (decision BS, §10).
* `FetchPending` / `AnswerPending` — the inbox (§3, M6): an approver that
  cannot be dialled asks a requester what is waiting for it, and posts its
  decision back. Both are authorized by the same half of a pairing as
  `RequestApproval` and carry the same bytes and the same signed artifact;
  what differs is only which side dials. `FetchPending` takes a bounded
  wait, so a phone with the app open is a long poll rather than a
  refresh button. A parked request may also carry the payload to sign, and
  then the answer carries the signature: that is `RemoteSign` for a holder
  in a pocket, and nothing else about the inbox changes for it.
* `Ping/Presence` — liveness for the "skip the wake-up" fast path.

All requests carry a random request ID; responses are signed by the
approver's identity key so approvals are auditable artifacts, not just
channel messages.

### Sync rides the peer channel — **Decision BI** (2026-12-10)

psync's daemon moved in as `internal/sync`, and with it a peer protocol of
its own: mutual TLS on `:8486`, an Ed25519 identity and self-signed
certificate per machine, pairing by trust on first use, an address book and
a connection loop. **All of that is gone.** A machine is its Ladulås
identity to sync as to everything else, and sync's trust is the Ladulås
pairing: every paired machine with a tier (§7, decision BF) syncs, trusted
or agent. A record paired before tiers existed syncs as an agent machine,
whatever its flags read as (`peer.SyncTier`): an old mutual pairing was
not a decision to hand that machine a shell, which is why
`trust.Administers` refuses it too, and a trusted machine's git
configuration is applied unheld (decision BJ). Until 2026-12-10 the flags
decided, so an old mutual pairing's hooks went into place unasked;
re-pairing into a tier is what makes a machine trusted to sync.

**`ladulasd` terminates the peer TLS for sync too, and the sync process
never makes a handshake.** Sync's services (`ladulas.sync.peer.v1`, and
sync's own admin mount under `/ladulas.sync.admin/`) are procedures under
`/ladulas.sync.` on the one peer listener. The node authorizes the caller
against its trust record, removes whatever the caller sent under the
`Ladulas-Sync-*` header names, writes the fingerprint, name, tier and
whether the caller administers this machine, and proxies the call over
HTTP/2 to the sync process over its channel (decision BO). Outbound, the
sync process makes its call to `ladulasd` over the same channel, naming
the peer in `Ladulas-Sync-Peer`, and the node carries it over the paths it
uses for every call (`Node.ForwardSync`, decision AY's order). It
carries procedures under `/ladulas.sync.` and nothing else: the call goes
out as this instance, so a route that carried any path would be a second
door to signing, approvals and remote administration, beside the ones
with their own checks. Until 2026-12-10 it carried whatever path it was
given. The same
channel's `SyncRouteService.WatchSyncPeers` tells the sync process who it
is and whom it syncs with, and that the store is sealed when it is. Until
decision BO the two directions were unix sockets beside the control
socket, `sync-peer.sock` and `sync-route.sock`: any process of this user
could open the route and have its calls carried out as this instance, as
far as `/ladulas.sync.` went, and the channel is no door to anybody but
the sync process `ladulasd` started.

The rejected shortcut, recorded so it is not taken later: **the sync
process asking `ladulasd` to sign its handshakes.** The transcript hash is
opaque to the signer, so a compromised sync process could complete *any*
handshake as the instance, the approval surface included. The other
options weighed in the plan (an identity key out of the store, a sync-only
leaf certificate, a TPM-held identity) each broke a sentence of §3 or §10
or decision A2; the proxy breaks none.

**Sealing stops sync for free**: the peer node is torn down with the
store, so no call arrives and none leaves, and the route answers
`sealed`. The sync process keeps its peer rows through a seal — they
anchor the watermarks and rule cursors, and forgetting them would make
every unlock a first sync — and waits for the unlock before it opens its
database at all, since the identity its rule history is versioned under
is in the store. The cost is accepted: after a cold boot a headless box
syncs only once somebody has unlocked it (§10, decision J: suspend and
session lock do not seal).

**Bulk sync takes no relayed tunnel.** A sync call is marked as bulk, and
`callOver` skips a tunnel whose path is a DERP relay (`ErrRelayedOnly`),
and cancels a call already riding a punched tunnel if the tunnel falls
back to a relay mid-stream; a peer whose only path is relayed is
unreachable for sync and reachable for approvals. Tailscale's public DERP
fleet is a shared, rate-limited free service, and a first sync of a
`node_modules` through it is bad citizenship.

**A sync stream is kept alive, and one that goes quiet is ended.** Each
side's `SyncHello` says how often it will send something
(`keepalive_ms`, 20s by default), and it sends a `Keepalive` when it has
nothing else to say; a side that hears nothing from a peer that promised
for six of its intervals ends the stream, and the dial loop opens a new
one. The deadline runs only while the reader waits in `Receive`, so a
slow apply, which also holds the peer's sends back by flow control, never
counts against the peer. A peer whose hello does not set the field — an
older build, a phone's replica — is sent nothing and timed by nothing.
Until 2026-12-11 there was no liveness at all, and the stream crosses
five processes (two sync daemons, two `ladulasd`s and the peer channel),
so its end could be lost on one hop: guppy closed its stream with lazlo to
open it again with a folder whose first scan had finished, and lazlo never
heard. The dial tie-break then made it permanent: when a stream with a
peer is already registered, a dial from that peer is refused unless this
side's own dialed stream loses to the smaller fingerprint, and lazlo's
won, so guppy's redial every 15 seconds was refused as a duplicate — at
debug level, so nothing showed — and the pair stayed apart until
something closed lazlo's streams for another reason. The rejected fix:
**letting an incoming dial replace an established stream** on the theory
that a peer dials only when it holds none. After a mutual close both
sides wake and dial at once, and a losing dial that lands just after the
winner's stream is established would knock it over, which can repeat; the
keepalive leaves the tie-break alone and finds a dead stream on either
side, whether anyone redials or not. A refused dial is now logged at info.

What is left of psync's peer layer is the peer row, a cache of what
`ladulasd` lists plus what `Hello` learned — the protocol range, and
whether the machine runs sync at all. A paired phone runs no sync
process and never answers `Hello`, so it stays "requested" and the
engines never dial it; it opens streams of its own as a read-only replica
(decision BL, below). Who may administer a
machine's sync follows the tier: psync's per-peer admin grants are
written from `trust.Administers` and can no longer be granted or revoked
by hand. psync's `ProbePeer`, `AddPeer` and `AcceptPeer` and its
`GrantAdmin` and `RevokeAdmin` were refused for a while and are now gone from
the local API, with the window's pairing screens: pairing and tiers are
Ladulås's, and the sync pages say so. Peer IDs in git ref names and conflict file names use the
fingerprint without `SHA256:` in base64's URL-safe alphabet, since git
refuses a colon and reads a slash as a level (`refs/ladulas-conflict/`).

**The sync process is `ladulasd`'s child** (decision BO), `ladulasd
child sync`, for decision Z's reason: it parses trees and packs that peers
send, writes thousands of files and runs git, and none of that belongs
beside the DEK. It goes by `ladulas-sync` in the journal and in `ps`'s
eyes. Its state is `$XDG_STATE_HOME/ladulas/sync` and its local API
`sync.sock` beside the control socket. **It migrates its own schema when
it opens its database**, after a `VACUUM INTO` backup (corrected
2026-12-13). From decision BI until then it did not: psync had, at
start-up, so that a headless box would sync before anybody logged in, and
when sealing took that reason away the house rule — a migration is a
deliberate step, never a side effect of a restart — was applied, so the
sync process refused a database with migrations pending by reporting
itself blocked until somebody ran `ladulasd sync migrate` and `ladulas
child start sync`. That rule was misread. It is for services that run as
several instances over one shared database, where a migration at start-up
turns every replica's restart, scale-up and rollback into a schema change
and can hold all of them up for as long as it takes. The sync process is
the only thing that ever opens its database, which lives on the machine
beside it, so none of that applies, and what the rule cost here was a
blocked sync after every deploy that added a table, until somebody logged
in and ran the step. **Every migration that can be done safely at start-up
is done there**: the schema, and the rename of `.psync` to `.ladulas-sync`
(decision BN). What still blocks is what a restart cannot fix: a database
a newer build wrote, and psync running. **It takes psync's `psync.lock` as
well as its own**, where
psync has left a state directory, so neither daemon can start beside the
other: two syncers on one parent folder is the way to lose data.

**What talks to it is `ladulas sync`**, psync's client commands under the
one command line, with no `psync` alias (its users are Hugo and at most
one colleague). What is left to run by hand is `ladulasd sync migrate`,
which brings psync's configuration across (below) and otherwise does what
start-up does, in a package of its own, so the `ladulas` binary links none
of the daemon. The `ladulas-sync` binary, with `run` and `migrate`, went with its
unit (decision BO): a second binary is a second build that can drift from
the one `ladulasd` is. psync's
`--remote` became the root's `--on`: `ladulas --on lazlo sync status` is
lazlo's sync, carried by this machine's sync process and admitted on
lazlo by the tier, as every other `--on` is (decision BF). psync's
`systemd unit` command went with psync's own unit; there is no unit of
sync's own at all since decision BO.

**Sync's MCP tools are on a unix socket, reached through a stdio shim.**
psync served them over plain HTTP on `127.0.0.1:8485`, open to every local
user by its own admission, and defended it against browsers with Host and
cross-origin checks. The sync process serves the same tools on
`sync-mcp.sock` beside its local API, with the same access control (a 0700
directory, a 0600 socket), and an agent runs `ladulas sync mcp`, which
carries the session between its standard input and output and the socket
message for message — the pattern BG uses for published servers, so the
tools and every decision about them stay in the daemon. `ladulas sync mcp
install` registers it with Claude Code as `ladulas-sync`. The Host and
origin checks went with the TCP listener: no browser and no other user can
open the socket.

**psync's configuration comes across at the first `ladulasd sync migrate`,
and its history does not.** The migrate that creates the database reads
psync's (read-only, under psync's lock, so psync is not running) and
copies the parent folders, the rules that stand, and the projects this
machine opted out of or paused; it lists psync's pairings for re-pairing,
and stops and disables `psync.service` and `docat.service`, because two
syncers on one parent folder lose data. Rules keep psync's IDs and
modification times and arrive unstamped, as rows from before rule
replication did, so the daemon stamps them as its own at start-up and
every machine's copy of a rule meets the others' as one rule. It runs in
the migrate rather than at daemon start, even since the schema is migrated
at start (2026-12-13), because it is more than a migration of sync's own
state: it copies parent folders that then start syncing, on a machine
where somebody may have stopped psync on purpose, and stops and disables
other programs' units, which nothing should do unasked; and migrate is
the deliberate step every migrating machine takes with the daemon stopped,
and it records itself, so it happens once.

### The phone is a read-only replica — **Decision BL** (2026-12-10)

**A phone syncs, as a read-only, filtered replica, over sync's own
stream.** It replaces the doc browser §6 removed: a phone reads a
project's documentation from its own copy, offline, with no publishing
step and no peer having to be up. By default it takes `*.md` from every
project the trusted machine it syncs from has, and a project can be
switched to full sync on the phone.

**There is no second protocol.** A phone speaks `SyncService.Sync`, the
stream two sync daemons speak, as the dialling side, and says in its
hello that it is a replica (`SyncHello.replica`: include patterns for
the projects it does not take in full, `ProjectState.full` for those it
does). The serving engine announces only the entries the filter sends —
files and file tombstones whose base name matches, everything for a full
project, and never anything under `.git/` or a symlink or directory —
and serves content only at a path the filter matches, whatever the
replica asks for. Each update still covers the sequence numbers it
skipped, so the replica's acknowledgement moves the window and releases
tombstones as any peer's does. **The filter is on the serving side** so
that a phone never receives what it did not ask for, and the replica
checks it again before it writes.

**A replica receives and never sends.** The serving engine ends the
stream if a replica announces an index, and never asks one for content.
So a phone cannot be the hole the tiers describe (decision BJ): nothing
on it reaches a trusted machine through sync, and it needs no conflict
handling of its own. Editing on a phone, if it is ever wanted, is a later
decision.

**The phone dials out and never listens.** It never answers `Hello`, so
no engine dials it; it opens a stream through its own node with
`Node.CallSync` while the app is open (or its foreground service runs),
and the trusted machine's `ladulasd` admits it like any sync call
(decision BI). A stream that carries a project in full is bulk and takes
no relayed tunnel; when a relay is the only path, the replica opens the
stream again with every project at its include patterns, which is small
enough for a relay, and leaves what full sync put on the phone in place
until a direct path is back.

**The portable half is in `pkg/`, and the Linux engine wraps the same
pieces.** Sync's peer protocol moved from `internal/sync/gen/peer/v1` to
`pkg/protocol/syncpeerv1`, and `pkg/replica` holds the filter both sides
apply, the replica's index and the content-addressed fetch: small files
whole, large ones in byte ranges, each written to a temporary file,
checked against the BLAKE3 hash the index announced and only then
renamed into place. Its index is SQLite through modernc's pure-Go driver,
which builds for android and ios without cgo (`internal/phonebuild` holds
it there), and is a cache: a database of another schema version is
dropped and made again, and content already on disk with the announced
hash is not fetched twice. The watcher, `treefs`, conflicts, the trash
and git sync are two-way, run on Linux and macOS (decision BZ), and stay
in `internal/sync`.

**A resume point holds only for the source and the filter it was taken
under.** A project switched to full, or back from a relayed stream at the
include patterns, is announced again from the start of the source's
index; turning full off removes what the patterns do not match. What
this leaves, stated: a file outside the patterns that is deleted on the
source while the phone is held to the patterns, and whose tombstone the
source releases meanwhile, stays on the phone until full sync is
switched off and on.

### The project is the shared noun — **Decision BK** (2026-12-10)

Three of the merged programs had a notion of a project and only psync's was
a real identity across machines: a directory directly inside a parent
folder, matched by the folder's shared ID and the directory's name, at
whatever path each machine keeps it. **That is the project, everywhere.**

**A git card names the synced project.** `ladulas-sign` asks the
`ladulas-sync` beside it which project the repository is in
(`GetStatus`, resolved by `app.ProjectAt`, two seconds at most, nothing
when sync is absent) and sends it as `GitContext.synced_project`: the
name, the folder's ID, where the repository sits inside the project, and
the machines that take part in it. The card shows it among the asker's
claims — "ladulas, synced with lazlo and guppy" — instead of only a path
on a machine the approver may never have seen, and always with the
caution `approval.SyncedProjectCaution`: **the approver's own copy came
from the asker through sync, so it is no second witness to what is being
signed.** It is better context, not verification, and like every
requester-asserted field it is disclosed rather than trusted (decision
X). Nothing matches on it: no grant scope or policy rule reads it.

**docat's working directory becomes (project, path).** docat carried the
requester's cwd across on the assumption that the operator keeps
checkouts at the same paths, rewriting `~/` to make it mostly true.
`ladulas exec` now sends the synced project its directory is in beside
the path (`ExecRequest.project`), and the executing broker asks its own
`ladulas-sync` where that project is here (`broker.Projects`, matched by
the folder's ID and the project's name) and runs in its copy, at the same
place inside it. Only a project the executing machine does not sync falls
back to the path as sent, and the path inside a project cannot climb out
of it. A published command's `cwd_allow` can name projects —
`project:ladulas` allows that project in whichever parent folder holds it
here — beside the directory roots it always had. Whether a directory is
allowed is still checked after it is resolved, and the card shows the
directory that was checked.

**Chat rooms are per project, and rebuilt rather than migrated.** docat's
rooms were named by whoever made them, and kept by signed join records,
incarnation counters and tombstones because docat had no shared notion of
who belongs; joining took the operator's approval. Here a room is a synced
project and its members are the machines that take part in it, as file
sync sees them when a message is posted or arrives, so there is nothing
to join, leave or sign. The chat lives in `ladulas-sync`
(`internal/sync/chat`), which knows the membership and already has the
route: each machine keeps the messages it wrote and those delivered to it
(`chat_message`), pushes its own to every member over sync's peer service
`ChatService.Deliver`, machine to machine through `ladulasd` and never
through a third machine, and remembers how far each member has them
(`chat_delivered`), so a member that was away is sent what it missed. The
author is the caller `ladulasd` identified, never a field of the request,
and so is the name it is shown by: the receiver's own pairing record, so
that an agent machine cannot speak in a room as the workstation (until
2026-12-10 the sender's word for its name was shown). A receiver refuses a caller that does not take part in the project
there. Like the rest of sync, chat rides no relayed tunnel and stops while
the store is sealed. `ladulas chat post`, `monitor`, `log` and `rooms`
name the room by the working directory or `--project`; `docat chat` says
where it went. No old room survives: nobody's rooms had to.

### Sync answers to Ladulås's name — **Decision BN** (2026-12-11)

psync moved in under its own name in more places than its package
paths, and every one of them is a thing a person meets on a machine that
no longer runs psync.

**Nothing that runs identifies itself as psync any more.** The journal
showed `ladulas-sync`'s lines as `psync[pid]` because its journal handler
wrote `SYSLOG_IDENTIFIER=psync` itself; it writes `ladulas-sync`. The
reflog message of a ref sync moves and the `.keep` file of a pack it is
installing say `ladulas-sync`, and a keep psync wrote is still removed as
one of its own. The local API's header naming the machine a call is for
is `Ladulas-Sync-Remote`, and its base URL's host `ladulas-sync.local`.
Database backups start `sync-`, and psync's `psync-` ones are counted and
pruned with them. The tray, the window, the CLI's errors and the test
switches (`LADULAS_SYNC_TEST_*`) say Sync or `ladulas-sync`.

What keeps psync's name is what reads psync's own state, because it is
about psync: the importer (`internal/sync/psyncimport`), the lock that keeps
a psync daemon from starting beside `ladulas-sync` (decision BI),
`--psync-state-dir`, the `psync_import` record, the one-time import of
psync's desktop preferences (`sync-psync-preferences-imported`), the
`.psync` fallback below, the hint that `claude mcp remove psync` drops
psync's old MCP entry, and `Psync-Remote` beside the remote-admin header
while windows from before the change may still be running (below).

**Nothing on the wire changed name with it.** The proto packages were
`ladulas.sync.*` from the move, and the MCP server, the unit, the sockets,
the state directory and the environment variables were Ladulås's. The
remote-admin header goes only between `ladulas` and the sync process on
one machine, and is dropped before a call is forwarded to a peer. So two
machines on builds either side of this change sync with each other as
before.

**But one machine runs both names for a while, so the header is read and
sent under both** (corrected 2026-12-11, in review). "Installed together"
is not "running together": `ladulas gui` is a second process that a
restart of the unit does not carry (decision Z), so a window started
before the upgrade sends `Psync-Remote` to a new `ladulas-sync`, and one
started after sends `Ladulas-Sync-Remote` to a daemon not yet restarted.
As first shipped, the receiving side ignored the name it did not know and
served the call **on this machine** — a rule deleted or a conflict
resolved here while the window said "Managing X's sync". Now the
forwarder takes either name (`remoteadmin.TargetOf`; two that disagree
are refused), strips both before forwarding, the admin mount refuses a
second hop under either, and `ladulas` sends both (`SetTarget`). A new
client through an old daemon to a new peer is then refused as a second
hop instead of served locally, which is the failure to want. The legacy
name can go once no build before decision BN runs anywhere.

**The per-folder directory is `.ladulas-sync`, and psync's `.psync` is
read in its place until the folder is migrated.** Every parent folder
has one: the temporary files of an apply, the conflict losers, the trash
(deleted secrets included) and the clock file a scan stamps, in a
directory mode 0700 whose presence is also the marker that the folder is
really there and not an empty mount point. It sits in the folder a person
works in, so its name is seen.

* A folder has **one** state directory at a time, chosen by
  `pathsafe.ChooseStateDir`: `.ladulas-sync` when it is there, `.psync`
  when only that is. The fallback is to the whole directory, never to a
  file in it, so there is no trash in each and no conflict found in one
  and resolved into the other. `PrepareFolder` keeps the one a folder has
  and makes `.ladulas-sync` only in a folder with neither.
* The sync process renames `.psync` to `.ladulas-sync` in every parent
  folder it knows (`scanner.MoveLegacyStateDir`) as it starts, under its
  locks and before anything scans; `ladulasd sync migrate` does the same
  with it stopped. Until 2026-12-13 only migrate did, as the deliberate
  step a deploy takes; see decision BI for why that went. The rename is within the
  folder, so every conflict and trash row still finds its file. It never
  merges: a folder with both names keeps both and uses the new one, and
  the journal says so; a folder with neither, as when its disk is not
  mounted, or where the rename fails, goes on from whatever it has and the
  journal says that too, at every start (until 2026-12-11's review it said nothing of a
  folder with neither, so an unmounted disk kept `.psync` silently). A
  folder whose rename has not happened yet loses nothing: it keeps
  working from `.psync`. Rows store only names under the directory — a conflict's and
  a trash item's ID, a transfer's `tmp_name` — never a path through it,
  so nothing in the database names `.psync`.
* **Both names are reserved project names, for good.** A folder that was
  never migrated has `.psync`, and a machine on an older build still uses
  it, so neither may ever be announced, received or scanned as a project.
* The directory is never synced, so the rename is a local affair: two
  machines on different builds during the rollout each use their own
  folder's directory and send each other nothing that names it. An older
  build put back on a migrated machine finds no `.psync`, takes the folder
  for an unmounted disk and leaves it alone — it neither scans it into
  tombstones nor fills it from a peer — until the newer build is back.
  Nothing an older build does on its own makes a `.psync` there: only
  adding the folder does. So a folder must not be removed and added again
  on an older build put back on a migrated machine: that build would make
  `.psync`, and, not reserving `.ladulas-sync`, scan the trash and the
  conflicts in it as a project and offer it to its peers.

The rejected alternative was a fallback per item, new things written to
`.ladulas-sync` and old ones looked up in `.psync`: it would have kept two
trashes and two conflict stores alive per folder indefinitely, for a
rename that one `rename(2)` does atomically.

### Sharing a parent folder, and the seed — **Decision BW** (2026-12-13)

Until now a folder reached another machine by its ID: copied by hand, or
looked up on a machine this one administers, and joined there with
`JoinFolder`. **A folder is now shared from the machine that has it**: the
folder page's Sharing tab and `ladulas sync folder share` list every paired
machine that syncs (a phone does not: it takes every folder as a replica,
decision BL), say which have the folder, and share it with the others.

**An agent machine joins at once; a trusted machine is invited.** The
sharing machine administers an agent machine (decision BF), so it calls
`JoinFolder` on the agent machine's admin mount, as its own window could,
and the call is in the agent machine's audit log. Where a trusted machine
keeps its files is for whoever sits at it, so it is sent an invitation
over the peer API (`FolderInviteService.Invite`), stored there
(`folder_invite`) and shown on Sync's Home, to be accepted at the path
suggested or another, or declined; the inviter keeps `folder_invite_sent`
and shows the machine as invited until it has the folder, declines (the
decliner calls `Declined` back) or the invitation is withdrawn. Only a
trusted machine invites, and only a trusted machine is invited: an
agent machine asking a trusted one to take its files would be a request
for agent-written content in a trusted tree, which is what decision BJ's
holds are for. An agent machine shares nothing.

**`ShareFolder` refuses a call that came through remote admin.** It calls
other machines as this one, and a machine that administers this one does
not thereby administer the machines this one does: a trusted machine
managing a second one's sync could otherwise have the second join its
agent machines to anything. So a folder is shared from its own machine's
window, and the tab says so when it is managing another.

**The suggested path mirrors the home**: the folder's path relative to
this machine's home, sent as `~/Projects` and expanded by the receiving
sync process against its own home (`JoinFolderRequest.path` takes a
leading `~/`), since the sending side cannot see the other home. A folder
outside the home is suggested at the same absolute path.

**The seed: "our copy wins" until the first sync is done.** Sharing can
start the other machine off seeding, which a stale checkout there needs:
otherwise its newer mtimes win the first sync and its leftovers come back
everywhere. A seed is a row on the joining machine (`folder_seed`: the
machine it seeds from, and whether to mirror), written as the folder is
registered and before its first scan starts, and only for a folder the
machine did not have: once a folder's versions have been announced, a seed
would let peers' versions undo changes they have already seen. While it
seeds:

* **the joining machine announces nothing for the folder** and says so in
  its hello (`FolderState.seeding`), so no peer waits for an index from it.
  Every version it has of the folder is then one no other machine has seen;
* **a peer's version concurrent with a local one wins, as it stands**
  (`applier.seedWins`): not merged, since the local version was never
  announced and merging it would only send the peer's version back as a
  change of this machine's. The local content is kept as an ordinary
  conflict loser (reason `seed`), open in the conflict list so that it can
  be picked back; a local file a peer deleted goes to the trash
  (`seed-deleted`) instead of winning as an edit;
* **the machine it seeds from ends it**: a sender whose hello sets
  `serves_seeds` sends `RoundDone` once everything it had when the stream
  opened is announced, and the seeding machine, once its project workers
  have applied what came before it, ends the seed, reopens its streams and
  announces what it has left — identical files under the peer's version,
  edits made since, files only it has.

**No other machine decides anything differently.** The rejected design
was a symmetric rule in `remoteWins`, "a seeding peer's version loses":
every peer, third machines included, would have to know who is seeding,
and one on an older build would decide the other way and the two would
diverge. Receive-only keeps the decision on the one machine whose versions
nobody has. A sharer on a build before this one sends no `RoundDone`, so
the seed then waits to be ended by hand (`ladulas sync folder end-seed`,
"End seed now"), which skips the mirror pass. So does a seed whose sharer
never connects.

**What it costs**: an edit made on the seeding machine during the seed,
to a path a peer then sends, loses to the peer's version. It is kept as a
conflict loser, but it is a surprise, and the folder page says the folder
is seeding.

**The mirror pass trashes what no peer has, and nothing a peer may have
without announcing it.** With mirror, at the end of the seed the joining
machine moves to the trash the files and symlinks whose version is its own
alone (`onlyOurs`: no peer contributed to it, so no peer announced it),
then the directories left empty. A sharer's index updates leave things out,
and the absence of an announcement is not the absence of the file, so the
pass keeps:

* **ignored paths**: rules replicate, so the joining machine applies the
  same ones, but only once it has them. `RoundDone` carries the sharer's
  rule position, and the pass waits until rule sync has followed the
  sharer that far (`rulesync.Engine.Reached`), or a freshly joined machine
  with none of the folder's rules would trash its `node_modules`;
* **large files held back** (`Gate.Withheld`) by either side: the sharer
  holds a file back by the size of its own copy, which the joiner cannot
  see, so to a seeding peer it sends the names it withholds
  (`IndexUpdate.withheld`, no content), and the joiner also keeps what its
  own gate would hold back;
* **anything with a `.git` component**: git sync carries refs and packs;
* **projects the sharer paused, opted out of, or does not have**: their
  entries are never announced, and the pass would otherwise delete every
  project only the joiner has. Those are synced as new projects after the
  seed;
* **the state directory**, never a project (decision BN).

A file edited since its last scan is left to the scanner, as an edit. The
pass runs between "caught up" and "announce", so nothing it removes was
ever sent, and the scanner records the removals as it records any local
deletion. Mirror is offered unchecked: a wrong exclusion deletes a file,
into the trash, where keeping the joiner's files costs only stale files
reappearing everywhere.

### The files at the top of a parent folder — **Decision BX** (2026-12-13)

A parent folder's directories are its projects, and until now anything
else lying in it — a notes file, a script, a symlink — was skipped without
a word: it looked synced, like everything around it, and never left the
machine. Moving Syncthing's folders across, which have such files, would
have left them behind. **They are the root project**, `.`
(`pathsafe.RootProject`), one per parent folder: flat, since every
directory there is a project of its own, and never holding a reserved
name. Everything a project has applies to it — index, versions,
conflicts, trash, history, rules, pause, status — and the window calls it
"Files in the folder", listed first and hidden while it has none.

`.` because joining it to the folder's path is the folder, no directory
can be called that, and `CheckProjectName` refuses it already: every
place that takes a project name from outside stays closed to it unless it
was changed to take `CheckProjectRef`.

**Its directory is the parent folder, and nothing may reach through it.**
A peer's entry for it must be a single unreserved name and never a
directory (`pathsafe.CheckRootEntry`), and is skipped otherwise; a file is
served from it only under such a name, so that a peer cannot read a
project through it — one this machine opted out of or paused included —
or the state directory. It is never gone as a whole: a peer's
`project_gone` for it is ignored, since moving it to the trash would take
the folder. Opting out is refused (`ErrRootProject`), for the same
reason; pausing keeps the loose files on one machine. The scanner reads
one level and skips directories and reserved names; activity gives it no
watch of its own — the parent folder's watch reports a file event to it
and a directory event to the projects, as before — and no scheduled
scans either: that watch sees every change to a flat tree, resting or
not, so it is scanned at every start instead.

**A name that is a file on one machine and a project on another: the
directory wins**, on both. A peer's project arriving where a loose file
has its name moves the file aside under a conflict name, where it stays a
root entry and syncs on, and records a resolved conflict; a peer's loose
file arriving where a directory has its name is not written, and is
recorded the same way.

**It reaches only a peer that knows it.** A build from before this ends
the stream over an index update for a project named `.`, and a phone's
replica would too, and would delete its whole copy of the folder on
`project_gone`. So the root project's state travels in its own field of
the hello, `FolderState.root`, never among the folder's projects, and is
announced only to a peer whose hello set it. Setting it also says the
sender has scanned it, which is the upgrade's first-scan gate: on a
folder scanned before this build, the loose files already exist on
several machines that never exchanged them, and must merge by hash as a
first sync does, which needs them indexed before a peer's arrive. No
protocol version was spent on it, as decision BW's `serves_seeds` was not.

**It is no project anywhere else.** `ladulas-sign`, `ladulas exec` and
chat ask `app.ProjectAt`, which reports no project for a loose file or the
parent folder: a card or a run there names none, as outside every folder.
That also fixes what it did before, which was to name a loose file as a
project called after the file. A chat room is a real project
(`CheckProjectName`, locally and from peers), and `project:.` is not
offered as a `cwd_allow` entry, since as a directory it is the whole
folder, every project in it included. Sync's MCP tools take a loose file,
or the parent folder itself, as the root project.

**Fixed on the way: `.git` is a reserved project name.** A parent folder
that was itself a git repository synced its `.git` as a project named
`.git`, in which no path has a `.git` component: objects, refs, the index
and lock files went as plain files around git sync, and hooks and config
around decision BJ's hold. Such a project's rows are dropped by a
migration, the directory left alone; a peer on an older build that still
announces one has its updates acknowledged and dropped, rather than its
stream ended. **And the default ignores cover OS and editor droppings**
(`.DS_Store`, `._*`, `Thumbs.db`, `desktop.ini`, `.*.sw?`, `*~`, `.#*`),
in every project: they matter most at the top of a folder, and are wanted
nowhere.

What is left out: a phone gets no loose files yet, which needs the
replica to map the root project to a directory name of its own; and a
Syncthing folder's `.stignore` is ignored by default rather than read, so
its patterns are rules to add by hand.

### Sync on a Mac — **Decision BZ** (2026-12-14)

Neither psync nor Ladulås had run on macOS; goldie, a Mac, was left out
because psync did not build there. The two-way engine now builds and runs
on darwin, as a headless `ladulasd` under launchd. What each Linux
primitive became:

* **The swap and the no-replace rename** are `renameatx_np` with
  `RENAME_SWAP` and `RENAME_EXCL` (`treefs_darwin.go`), the same atomic
  guarantees `renameat2` gives. Off Linux and macOS they still return
  `ErrUnsupported`, so nothing is ever applied half-way on a platform
  nobody has looked at.
* **Durability** has no `syncfs(2)`, and `fsync(2)` on a Mac stops at the
  drive's cache. Each received file is fsynced as it is finished
  (`treefs.SyncFile`, a no-op on Linux), and the batch's one barrier is
  `fcntl(F_FULLFSYNC)`, which makes the drive flush the cache those files
  are in. The batching (`durabilityQueue`) is unchanged.
* **Watching** is FSEvents (`watch/fsevents_darwin.go`). fsnotify's macOS
  backend is kqueue, one descriptor per watched *file*, which runs out
  long before a tree of projects is watched. One FSEvents stream covers a
  hierarchy; a directory added below one already streamed costs nothing,
  events are filtered back to the directories added, and dropped events
  arrive as `ErrOverflow`, which the caller already answers with a rescan.
  There is no watch budget to ration (`watch.Unlimited`). It is cgo against
  CoreServices; a darwin build without cgo falls back to kqueue.
* **Timestamps**: darwin has no `UTIME_OMIT`, so setting a file's mtime
  writes its access time back as it was read.
* **Logging**: there is no journald; the daemon logs to the file launchd
  gives it.

**A volume that folds names keeps a peer's case variant as a conflict.**
APFS is case-insensitive and normalisation-insensitive by default, so
`Notes` and `notes` are one entry on a Mac and two on a Linux peer. Applied
as two, the second would be swapped with the first — the same entry — and
a different file's content would replace it. So, on a volume that folds
names (found by a probe file in the folder's temporary directory, so a
case-sensitive APFS volume behaves like Linux), a peer's *new* path that
folds onto a different live path here, or has a directory on the way that
does, is fetched and kept among the conflicts with the reason `case`, and
not applied; this machine's entry stays. The peers keep their copy, and
the clash is resolved where both names fit, by renaming one. Within one
batch the first spelling in path order wins. An untracked local entry the
index could not warn about is caught when the file is put into place, and
restoring a `case` conflict into a path that finds another entry is
refused.

**A difference of normalisation alone is one file, and takes the peer's
spelling.** The composed and decomposed forms of `å` are the same name to
APFS and two names to ext4. A Mac's decomposed copy — Finder writes them,
and goldie's came from its Syncthing years — meeting a peer's composed
name is not a clash: the Mac renames its entry to the peer's spelling and
the peer's version is applied over it as usual, the old content going to
the trash as overwritten. The seed's mirror pass on such a volume never
trashes a path that now finds an entry spelled otherwise. *History:* the
first build kept the two apart like a case clash, and on goldie's first
sync the mirror pass then trashed the Mac's spelling as one no peer had,
so five files with å and ö in their names were in neither spelling until
their conflicts were restored. Do not treat normalisation as a clash.
Case is different: `Notes` and `notes` are two names to every tool on
Linux, and nothing says which a person meant.

**A name written decomposed on a Mac is composed before it leaves.** The
scanner on a Mac renames an entry it has not indexed live before, whose
name is decomposed, to the composed spelling — when the composed name finds
the same entry, which is what makes the rename invisible to every program
there. So a name Finder writes reaches the peers composed, as Linux, git
and the web write it. A decomposed name that came from a peer, or was
indexed before, stays as it is: composing it would send a rename back, and
on Linux a name is its bytes — a peer's program wrote it that way, and
git may track it so. Linux never renames for spelling. On a volume that
folds names, a peer's deletion of one spelling never trashes an entry here
spelled otherwise, since a rename made here may have just given that entry
the other spelling.

What is left, stated: a peer renaming a directory only in case
(`docs` to `Docs`) arrives on the Mac as new paths that clash and
deletions that apply, so the files land in the trash and among the
conflicts rather than in the renamed directory — nothing is lost, and the
rename has to be made on the Mac too.

**Running it.** `make install-headless` and `make install-launchd`: a
per-user launchd agent (`contrib/nu.wetterberg.ladulas.plist`) that starts
`ladulasd run`, which starts sync as its child like everywhere else. The
sockets are the daemon's defaults without `XDG_RUNTIME_DIR`, under
`~/.ladulas`, where every client looks too. There is no
`systemd-ask-password`, so the store comes up sealed and `ladulas unlock`
in a terminal opens it. A macOS job in CI (`.github/workflows/macos.yml`)
builds the daemon and runs sync's tests, because nothing on Linux can
compile the FSEvents watcher or find out what APFS does with a name.

Not done yet: the desktop application and the SSH agent on a Mac have not
been run; the scanner's idle I/O class has no macOS counterpart
(`setiopolicy_np` is not in `x/sys/unix`), so a scan competes at normal
priority.

## 9. Approval engine and policies

One engine serves both local prompts and remote requests; local GUI
approval is simply an approver that happens to share the process.

**Request lifecycle**: agent/signer produces a typed, parsed request →
policy evaluation → if a rule auto-approves (or auto-denies), done, logged
→ otherwise fan out to eligible approvers: local GUI if present (and the
store not locked, §10), connected peers with approval rights, wake-ups for
reachable-but-sleeping mobile approvers. First decision wins; everyone else gets a cancellation.

**How long a request waits, and why the two kinds differ** (decision AJ).
SSH authentication gets ~90 s, because it is not this instance's clock:
the far server's `LoginGraceTime` is typically 120 s, so a budget past that
is a login that fails after the person answered it. Signing gets **an
hour**, because nothing is counting at the other end — `ssh-keygen` and git
block happily — and the two costs are not symmetric. A request that waits
too long costs a terminal somebody has walked away from. One that gives up
too early costs the commit: git aborts, the work is repeated, and the
person answering is punished for having been in another room. It was five
minutes, which is long enough to walk to the kitchen and not long enough to
be in a meeting.

**A third budget belongs to a request that asks only for a promise**
(decision AO). `ladulas ssh-grant <destination>` asks about a login before
there is one, and nothing is holding a handshake open while it waits — no
sshd counting, no git blocking, only a command that was run on purpose. So
it takes the signing budget rather than authentication's ninety seconds,
and that is the whole reason the shape exists: the ~90 s is not a number
this design chose and is not one it can raise, so the way to give an
approver an hour to answer a login is to ask at a moment when nobody's
grace period has started. The wording on the card says which of the two it
is, because the answers differ.

Two numbers elsewhere are the same number and move with it. A request
collected out of an inbox by a phone (§8) is capped at what the budget is,
having been capped at fifteen minutes against a five-minute budget where it
never bit; a shorter cap takes the prompt off the phone while the requester
is still waiting, which is the case the hour exists for. And the approval
wait histogram's last bucket is the budget, so a request that ran the clock
out is a bucket rather than an overflow ([observability.md](observability.md)).

**The budget is the one thing in the policy a surface may change.**
`Settings` and `SetSignTimeout` on the control socket read it and write it;
`ladulas policy sign-timeout` is the terminal on the same two calls, and
the desktop window's Settings screen and any other host draw it from the instance view,
with the bounds the instance will accept — at least 30 s, at most a day —
the way a grant offer carries its `max_ttl` (decision V). Writing it goes
through the daemon, which is the only process that touches the policy
document (decision L), and it re-reads the file before writing so that a
hand edit waiting for a reload is adopted rather than silently reverted.
Requests already waiting keep the budget they started under: a deadline is
set when a request arrives, and a clock that jumps under somebody reading a
diff is a clock that cannot be trusted for the one thing it is for.

**It is one field and not a policy editor, deliberately.** The policy
decides what is approved without asking anybody, so a settings screen that
could write rules would put an auto-approve rule one mis-click from every
process running as this user. A number that decides how long somebody has
to answer cannot approve anything by itself. (*Qualified 2026-12-09 by
decision BC, below:* tool and secrets requests have rules of their own,
in `rules.db` since decision BP and `tools.json` before it, which the
desktop and the terminal do write. This paragraph
still holds for everything the signing policy decides, and nothing a
screen writes reaches a signature.) Adding a second setting here
is deliberate work, and that is the point. The bounds are on the surfaces
rather than on the document: a hand-edited `policy.json` stays unbounded,
because somebody editing the file has said what they mean. The other
settings the desktop's screen changes — where the peer channel listens and
whether the store opens from the keychain at login — are the daemon's
stored settings and not the policy's, and none of them decides an approval
(decision AS).

**An answer settles one card, and the others are withdrawn** (decision AM).
The engine cancels the losers the moment a decision arrives, and each
cancelled approver takes its own card off its own screen — which only
works if exactly one approver's `Decide` returns the answer. An answer
arriving on the control socket therefore names the *prompt* it answers and
not the request: a request id names the question and every card drawn for
it, so an answer under one was handed to every screen showing it, every
approver returned it, and nobody reached the branch that withdraws
anything. The desktop's popup went on asking after the terminal had
answered and the commit had been signed. An approver id is no
discriminator either — two terminals both call themselves `terminal` — so
the daemon mints a token per card, sends it with the prompt, and matches
the answer against it.

**The set of approvers is not fixed when the request goes out** (decision
AL). An approver that registers while a request is waiting is asked about
it too, and so is a local prompt the moment a soft lock is lifted from
one — because the question is the daemon's and a front end is a screen
that answers it, not a party whose standing depends on having been in the
room when it was asked. Attaching grants nothing: the socket's uid check
is the whole authority (§14), the deadline stays the request's, and the
answer is signed and logged the same either way.

What the old behaviour cost was the obvious thing: a signature blocking a
terminal could only be answered by something that was already running, so
`ssh` in and start a terminal approver and the screen was empty. It was
not a rule anybody wrote down — it was where the fan-out kept its count.
That count is the part to be careful with, and it now moves under a lock:
`prompt` denies with `NO_APPROVER` only once every approver **it has
asked** has gone, the tally is re-read each time round the loop, and a
request that has been settled takes no more joiners. Decision AC is the
bug that lived in exactly that arithmetic, which is why the same file says
so twice.

**A peer saying it has nobody to ask is not a decision** — decision AC. It
is a report about the peer, and it goes where an approver that could not be
reached goes: the request is denied only when every eligible approver has
gone that way, and until then the prompts that are up stay up. The
distinction is not academic. A peer runs this same engine, and a peer with
no approver of its own denies with `NO_APPROVER` the instant it is asked,
because nothing was asked of anybody — so under "first response wins" it
took the race against a desktop prompt waiting on a human, every time.
Pairing an instance that could not approve stopped being a second way to
get an answer and became a veto on the first, deterministically, for every
signature on the machine. That is
[`bugs/a-peer-that-cannot-approve-vetoes-every-request.md`](../bugs/a-peer-that-cannot-approve-vetoes-every-request.md),
and decision AD is the other half of the fix: a pairing like that is now
harder to create by accident.

Only `NO_APPROVER`, and only from a peer. A peer's timeout means somebody
was asked and did not answer, which is a fact about the request; a policy
denial, a hard rule and a human saying no are all decisions. An approval is
never discarded whatever it says about its source.

**A pairing confirmation is offered no promise.** "Approve for a while" is a
scope and a clock over signing with a key, and a pairing has no key, happens
once, and always prompts — so a grant over one could never be spent, and
the offer was three buttons and a clock under a question whose whole content
is "is this the machine on the other screen". The engine sizes the offer
from the policy for kinds that can carry one and sends none for the kinds
that cannot (pairing, and a key listing, which is the same shape of
nothing); an answer that asks for a promise anyway is answering a question
it was not shown, and gets none.

**A pairing confirmation has no timeout at all** (decision M). Every other
kind is waited for by something that cannot wait — a handshake with a grace
period, a git command holding a terminal — and giving up is the kindest thing
to do to it. A pairing confirmation is waited for by a record on disk, and
giving up on it throws away half of a decision somebody is in the middle of
making at two screens. So it runs on its caller's context alone and ends when somebody answers
it, when another approver answers it first, or when it is withdrawn. An engine
that finds no eligible approver does not deny it either: the pairing stays
where it is, and the prompt goes up again when an approver appears (§7).

**Policy vocabulary** (converged from Krypton's 3-hour grants, Secretive's
temporary unlock, Tailscale's `checkPeriod`, `ssh-add -c`):

* per use — always prompt;
* TTL grant, scoped — "this key to this host for 3 h", "git signing in
  this repo for the rest of the day", granted from the prompt itself
  (a **Session** or **Machine** button, and then a clock);
* auto-approve — allowed without asking, recorded in the activity list,
  and announced only when announcing is on or the rule sets `notify`
  (decision CA; it used to announce every time, Secretive's pattern);
* deny rules — e.g. "this key never signs for forwarded connections".

Hard rules that policies cannot override: forwarded-agent requests always
prompt (§4); requests that parse as neither SSHSIG nor RFC 4252 are denied;
pairing changes always prompt; a grant request that did not come from this
machine is denied (decision AO).

**A promise can be asked for before the thing it is about** — decision AO,
and it exists because of the one clock in this design that belongs to
somebody else. An ssh login is bounded by the far server's
`LoginGraceTime`, so an approval that has to reach a phone has about ninety
seconds to be noticed, read and answered, and the ordinary reason it is not
is that the person is driving or in a meeting. `ladulas ssh-grant
<destination>` asks the same question with no handshake waiting on it.

It connects to the server first, and that is not a convenience. A grant's
scope is matched by strict equality against what the login derives, and two
of those fields are the *server's* answer rather than ours: which key it
accepts, and — through ssh's own configuration resolution — which user. A
scope assembled from a guess produces a promise that covers nothing, which
is worse than an error because it looks like it worked. The connection
costs nothing to approve: RFC 4252 §7's query form offers a public key with
`has_signature` false and the server answers `SSH_MSG_USERAUTH_PK_OK`,
which is what ssh does before it asks an agent for anything.

The host key is verified against known_hosts and an unknown host is
**refused**, rather than shown to somebody to decide about. The fingerprint
learned here becomes the scope of the promise, so a probe that accepted any
key would let a machine in the middle name itself as a grant's destination.

What is left asserted cannot widen anything, and the reason is worth
keeping beside decision X's. The fingerprint is this machine's word at the
moment the promise is made, because nothing has been signed yet — but the
promise is *spent* only against the host key proven inside a real login's
payload. A fingerprint that names a host the requester cannot reach
therefore mints a promise covering **no** login rather than the wrong one.
What the assertion costs is the approver's understanding of which host they
agreed to, which is why the card shows the label only beside the
fingerprint and says where the fingerprint came from.

Three things follow from the scope having to match.

* The request wears `REQUEST_KIND_SSH_AUTH` and carries a `grant_only`
  flag, rather than taking a kind of its own. A scope pins the kind, so a
  kind of its own would mint a promise that could never cover the login it
  was made for.
* **There is no plain approval on it.** A yes with no length attached would
  settle the card having authorized nothing — there is no payload behind it
  — so the answer routes refuse one and leave the request waiting, the way
  an over-long length is refused, and every surface draws the lengths
  without an Approve button.

  **The lengths then have to move into the answer row and wear the
  affirmative colour**, which is not decoration. On an ordinary card the
  reach buttons are the quieter alternative to "Approve once" and sit in a
  row of their own below it; take the Approve away and what is left in the
  answer row is a lone red Deny, with the actual answer looking like a
  secondary detail underneath it. The card then reads as something that
  ought to be refused — the opposite of what is being asked. So on a grant
  request the reach buttons are lifted into the row beside Deny and
  coloured as the approval they are.
* It is local only, by the hard rule above. One arriving over the peer
  channel would be a peer naming a host key of its choosing to mint a
  promise over a key it borrows. Nothing legitimate is refused: a peer
  wanting a standing promise asks for one at a prompt and has it delegated
  (decision P).

The length asked for with `--for` is a suggestion and nothing more. It
joins the lengths the offer puts one tap away, so that an approver can
agree to what was asked for without setting a clock, and it is dropped in
silence when it exceeds this instance's own maximum — a length trimmed to
fit is not the promise anybody asked for, and the bound stays the
instance's (decision V).

**Where a TTL grant lives follows the key it is about** — decision P,
argued in full in §19:

* **The requester's own key**: the grant is *delegated*. The approver
  signs a scoped, expiring artifact naming both instances, the requester
  keeps it and applies it in its own engine, and nothing needs to be
  reachable while it runs. This is not a weakening — the daemon holding a
  local key can already sign without asking anybody, and the scope goes on
  binding the programs at the agent socket exactly as before.
* **A key in an approver's hardware** (§10, decision N): unchanged, and
  unchangeable. The private half never moves, so the holder makes every
  signature and a grant can only spare its user the reading, never the
  approving. On iOS it cannot even spare them the Face ID prompt, which
  the Secure Enclave demands per signature.

**Which of the two a request is, is the door it came through.** A peer
that asks only for a decision holds the key and will sign with it itself;
a peer that sends the bytes along has no copy and is borrowing (decision
T). Nothing else on a request tells them apart — the key, the requester
and the kind read the same either way — so the origin carries it:
`OriginPeer` for the first, `OriginPeerSigning` for the second, and a
promise is handed over for the first only.

It asked a different question until 2026-08-13, and got the wrong answer
for an ordinary case. The test was whether *this* instance held the key,
as a stand-in for whether the requester did — and a portable key handed
from a phone to a laptop (decision S) is held by **both**. So the phone
kept every promise it made about that key, and the laptop went on waking
it for permission to use a key already in its own store: an hour-long
grant that answered from the phone once per signature, lighting its screen
each time, which is the exact cost decision P exists to remove. **A key
being here says nothing about whether it is also there**, and the
holds-it test must not come back.

**A promise about a portable key several machines hold travels with the
key** — decision AG. Decision P has two branches and there is a third case
that falls through both. A portable key handed from a phone to a laptop
(decision S) is held by both; a machine that holds no copy and borrows it
can be delegated nothing, and "the private half never moves, so the holder
is in the loop per signature" is a statement about hardware keys and not
about this one. So the promise stayed on the machine that made it and every
borrowed signature woke that machine — the cost decision P exists to remove,
in the shape decision S created.

An **endorsement** is that promise written down so the other holders can act
on it: a holder's signed statement that one named requester may borrow one
named key, within a scope, until a time. It is honoured under two conditions
that do different work, and each closes a hole the other does not.

* **It is signed with the key it is about**, as an SSHSIG under the
  namespace `endorsement@ladulas`. That proves the issuer held the key, and
  it is what makes the mechanism safe rather than merely authenticated: a
  holder promising unattended use of a key promises nothing it could not do
  itself. Without it an approver holding no copy could write a standing
  cheque on somebody else's key.
* **It is signed with the issuing instance's identity key too**, and honoured
  only from a peer this instance would have taken a live approval from. The
  key signature alone proves that *some* holder wrote it and not which, and
  possession of a key is not the same thing as being trusted to decide — a
  key sold with an old laptop, or shared with a colleague, would otherwise
  commandeer every other holder's willingness to sign unattended.

Together they reduce the security argument to one sentence worth keeping in
view: **an endorsement can produce no outcome that a live conversation with
the same approver could not have produced.** What it removes is the round
trip, not the trust decision.

Three more checks are made where the promise is spent, and each answers a
way it could go wrong quietly. The requester is checked against **the
identity the channel authenticated**, never against anything in the message
— `signForPeer` has already replaced the requester field with it before the
engine sees the request — so a copy presented by anybody else names somebody
else and matches nothing. The scope is matched by the same strict `covers()`
a grant uses. And the promise is refused if it runs longer than **this
instance's own `grant_ttl_options` maximum**, which is the one bound nobody
else can raise: an issuer that wrote itself a month is refused by a holder
that tops out at eight hours, and the request raises an ordinary prompt.

**Which way each half travels is the design.** The endorsement goes back to
the requester with its answer and is presented to whichever holder it
borrows from next, because that is the only road that works when the issuer
and the acting holder have never been awake at the same time. The
**retraction** never travels that road — the requester is precisely the
party with no reason to stop presenting a promise — so it is pushed between
holders and gossiped onward by every instance that learns one, is honoured
from **any** holder of the key whatever the trust records say, and is
remembered until what it takes back would have expired anyway. Honouring a
retraction nobody wanted costs a prompt; ignoring one that was meant costs a
signature.

**And an endorsement is published as well as carried**, to every holder this
instance knows of — a peer that advertises the key (decision N), a peer it
was handed to, the peer it came from (decision S). Not because publishing is
what makes it work, but because a holder that was never told has a promise
it will honour and cannot see, and **a promise nobody can see is a promise
nobody can retract.** Which holders could not be told is written onto the
grant rather than smoothed over, for the reason a revocation nobody could
deliver is. What publishing cannot reach is a holder further down a chain of
handovers this instance was not part of, which is the honest limit of it and
the reason the requester carrying its own copy is the mechanism.

**A grant is made to whoever asked, and "whoever" is a session** — decision
U. A scope has always held the key, the kind, the destination and the
repository; it now also holds the session the request came from, so
"approve for an hour" is a promise to the editor or the terminal window
somebody was working in rather than to the whole machine. A promise made
where there is no session to name — a request that arrived from a peer,
which is every request with no local process behind it — covers what it
always covered, so a grant already in a store does not change meaning.

**How far it reaches and how long it runs are two questions, and the
approver answers both** — decision V. The prompt offers the two reaches,
worded as the promise they would make:

* **Session** — "this kitty window", "emacs". The scope decision U
  describes.
* **Machine** — "any session on guppy". The same scope with the session
  taken out of it, which is exactly what `covers()` has always read as "any
  session on that machine". Widening a promise therefore reuses the
  meaning grants had before decision U rather than adding a second one: a
  delegate running older code applies one correctly without being told
  anything new, and nothing on the wire changed.

  **It was worded "anywhere on guppy" and that is not to be reinstated.**
  The word named the one part of the scope that widening does *not* touch:
  the key, the kind, the repository, the destination host and the user name
  all stay pinned, and only the session is dropped. On a git signing prompt
  that reads as a promise about the machine when it is a promise about one
  working directory — a wider promise than the one being made, offered in
  words that describe a wider one still. What actually widens is who may
  spend it, so that is what the button says.

Then a length, on a clock, bounded by the longest length the policy
offers (`grant_ttl_options`, default 8 hours). The four fixed lengths are
still there as suggestions worth one tap, and are no longer the whole of
what may be agreed to. **An answer that says nothing about reach means the
session**, which is the narrower of the two — a surface that forgets to
send it promises less than it meant rather than more.

The bound is what a free length costs. A duration taken straight from a
caller would let anything that can reach the bridge mint a promise of its
own length, which is why the answer route used to accept only a length the
prompt had named; the bound is that rule as a maximum instead of a list.
A request past it is refused rather than quietly approved without the
promise — an answer that is not the answer somebody gave must not be the
one that gets acted on — and the request stays waiting, which is the state
it can still be answered from.

The console approver keeps the four lengths and the session, and has no
way to make the wider promise. Choosing a length on a clock and saying who
a promise is for are for a screen with a picker on it; a console that grew
a syntax for both would be asking somebody to spell out, in the dark, the
thing the wording is there to make plain.

The program at the socket is deliberately *not* what a grant binds to. It
is a helper: `ssh` for every login and `ladulas-sign` for every commit,
which reads the same whether the person is in an editor or a terminal. The
session tells them apart, and a session is also the harder thing to
counterfeit — a process cannot join one it is not descended from, where any
program can be at a given path. It is still context rather than
authorization (§16, `pkg/peercred`): what it bounds is accidents and
unrelated programs, not a daemon that lies about its own `/proc`. Neither
does any other grant.

**Part of a scope is the requester's word, and a promise takes it on trust
— decision X.** The provable/asserted split (§5) governs the *bytes being
signed*: the commit object is proven against the payload digest, a bound
login's host key is proven against the payload. It does not govern the fields
a scope *matches on*. A grant scoped to a repository pins
`git_context.repository_path`, which is the requesting machine's word and is
marked as a claim on the card (§5); a policy `approve` rule may
match on the same field, and on the destination label and the calling
executable, none of them proven. For a request from a peer borrowing a key
(`OriginPeerSigning`), those fields are entirely the borrower's to set.

This is not a hole so much as the shape of the concession. A scoped
auto-approve is a decision to trust that peer with that key for that class of
operation; against a *compromised* peer the repository narrowing never
constrained anything, because the peer picks the value — it only ever
constrained an honest one. The `session_id` in a scope is the precedent
already in the design (decision U): it too is the requester's word, kept as a
scope field for the pragmatic reason decision V records, not because it is
proven. So the fix is not to strike asserted fields from the scope — that
would take the scoped grant, which §16 names as an approval-fatigue
countermeasure, away with them — but to make the trust **explicit** where the
promise is made. On a manual prompt the asserted lines are already marked;
where the prompt offers "approve for a while" for a request from another
machine, the offer carries a note (`GrantOffer.Trust`) naming what the
promise would take on the peer's word, with the fuller account behind a
disclosure. A person weighs an asserted field once when approving; a timed
promise spends that judgement ahead of time, and the surface says so before
it is made rather than after. This is disclosure, not proof, and it is
deliberately so: the honest limit is §16's — a compromised requester at
approval time is defended only by the approver reading what is in front of
them, and a promise is that reading, made early.

The narrower relative was closed outright rather than disclosed, because it
had no fatigue trade-off to weigh: an SSH auth grant used to pin the
destination *label* (asserted) and to gate on the requester's `Bound` flag, so
a promise made to one labelled host could be spent on another wearing the same
label, and a hostbound login claiming to be unbound fell under an unbound
promise. It now pins `destination_fingerprint` — the host key proven inside the
signed payload — and ignores both the label and the `Bound` flag for matching
(`scopeFor`/`covers` in `pkg/approval/grants.go`); the label rides along
only for the promise sentence. A login whose payload names no host keeps an
empty destination, covered only by a grant equally without one, exactly as
before. The cost is that a pre-hostbound session-bind-only login, whose proof
is not in the signed bytes, now scopes as unbound rather than to its host — a
less specific promise, never a wider one. This is why the trust note stays
scoped to the repository: it is the one asserted scope field left, the
destination having become proven.

**A promise that is still running can be given more time** — `ladulas
grants extend <id> <duration>`, the button above "Revoke this grant" on
the phone, or *Extend* beside *Revoke* on the desktop's grant card, which
opens a clock bounded by the longest promise the instance makes; the bound
travels on `Settings` as `max_grant_ttl` so that a surface's clock stops
where a grant offer's does (since 2026-09-04 — the route was there a
fortnight before anything on the desktop called it). It is the same
promise afterwards: the same identifier, the
same scope, the same account of what it has covered, running until later.
The length is counted from now rather than added to what is left, which is
what somebody setting a clock means by it and what lets the ceiling on
making a promise be the ceiling on extending one — an extension can top a
promise back up to the longest this instance offers, and never past it.
The rendered sentence is re-rendered with it, which is why a grant
remembers who it was promised to: a row reading "for 15 minutes" on a
promise with three hours on it is exactly the quiet untruth this list
cannot afford.

**Extending one that was handed over is a delivery, and the order is the
mirror of revoking's.** The approver re-signs the delegation under the
same identifier with the later expiry, sends it to the machine holding it
— on the reconciliation call, where a re-issued delegation already
replaces the one held, ledger and all — and amends its own record only
once that has landed. A holder that cannot be reached means the extension
did not happen and says so. The two failures are opposite in shape and
both matter: an undelivered revocation leaves somebody signing who should
have stopped, and an undelivered extension would leave the approver's list
promising more than the machine acting on it will do. Both are a list that
lies; the order is what stops each of them. A promise the approver keeps
needs no delivery at all, because the machine that asks comes back for
every signature anyway.

**Both halves are listable, and from both ends.** A promise made here is a
grant — `ladulas grants list`, the status pane's "Live grants", the
phone's home screen — and it can be taken back here. A promise made about
this instance by somebody else is a delegation: `ladulas delegations
list`, its own section in the status pane and on the phone, naming who
made it, when it runs out, how much has been done under it and how much of
that its approver has not been told yet. There is no revoking one from the
holding side, which is the difference the two lists exist to show.

The listing was missing until 2026-08-13, and its absence was the sharp
edge of the same seam: `grants list` reads the promises this instance
made, held delegations live in another part of the store, so a machine
could self-approve signatures for an hour with nothing locally that even
named the permission it was using. A grant that never says what it did is
a grant nobody can audit; one that cannot say what it *is* is worse.

A requester that self-approved under a delegation **reports what it did**
when the two are next connected. Those entries are an account received
rather than a decision made, and are recorded as such: the surfaces group
them under the grant that allowed them, with a count on the grant and the
individual uses in its detail view, because a signature covered by a
standing permission is something the grant did rather than an event of
its own.

**Audit log**: every decision — who asked, what was shown, which rule or
which approver decided, the approver's signature over the response —
appended to a local log on both requester and approver. (Format: JSONL
first; signing chain/tamper-evidence is a later refinement.)

"What was shown" is the whole card and not only the request behind it,
because those are not the same thing. The request is in the log and the
prompt is a deterministic rendering of it, so a card can be drawn again
from what is written down. (Until 2026-12-07 one part of it could not: the
documentation panel of §6 was the approving instance's own state at the
moment, so the host that drew it handed it back and the entry kept it as
`projectShown`. The panel went with publishing; entries that carry it
still read, because the log ignores fields it does not know.) What follows
is that **a decision can be opened again**: the activity list is a way
back to the card that was answered, drawn by the renderer that drew it at
the time, with the decision and the log's own recorded prompt beside it —
rather than a summary written after the fact, which is what a record of
what somebody was told must not be.

**The list is what this instance decided** (2026-12-15). A request
withdrawn before this instance answered it (`DECISION_SOURCE_CANCELLED`:
the requester gave up, or another approver answered first) is logged but
not listed. Until then the list took every logged decision, so a request
approved on the phone that had also reached the laptop as a copy
(decision BY) showed on the laptop as "denied", twice when two copies
arrived: nothing was refused, and nothing was decided there. And a refusal
nobody made says what happened — "timed out", "no approver", "failed" —
rather than "denied", which made a person saying no indistinguishable
from a person not being there. Both are `pkg/bridge`'s `activityFromAudit`
and `describeDecision`, which the bridge's listing and the Observe
`activity` topic share.

### Tools and secrets: the second kind of rule — **decision BC**

*Added 2026-12-09, step 2 of merging docat, ttrun and psync into
Ladulås.* The engine decides two kinds of request that are not
signatures: `REQUEST_KIND_TOOL_USE`, an agent asking for a tool to be
run with this machine's credentials (an MCP tool call through a
published server, or a published command), and
`REQUEST_KIND_SECRET_RESOLUTION`, an agent asking for an env file's
secret references to be resolved and handed to its command. Nothing is
signed. The answer is the whole of what is asked for, and the program
that asked runs the tool, or resolves the secrets, or does not.

**How a request comes in.** `ControlService.RequestDecision`, on the
uid-checked control socket: `SignPayload` with the key, the payload and
the signature taken out. The caller is a program on this machine —
docat's holder then, the broker now, over its channel (decision BO) — and
needs no credential beyond reaching the socket, which is the uid check
every call there rests on (§14). The requester is this machine and the
process at the socket; the agent machine the request is about is a field
of the operation (`AgentContext`), the relaying program's word, and is
never the requester, because nothing has proved it is anybody. A daemon
too old to know the call answers `Unimplemented`, which is the version
check. Cancelling the call withdraws the card from every screen, which is
how a caller racing its own prompt takes this one down.

**Hard rules of their own.** One whose operation does not say what it
would run is denied. A tool or secrets request that arrived over the peer
channel goes to a person and never to a rule: that is the holder asking a
paired phone (or another trusted machine) to decide, the holder's own
rules have already had their say, and this machine's rules are about what
it runs with its own credentials. Neither kind is
`grantable`: a grant scope is strict equality, and the only fields a tool
request has that survive that are the machine and the command — "every
`gh` from that machine for eight hours", made from a prompt on a phone.
Standing permission is a rule.

**Rules are per kind, and so is who may write them.** The signing policy
and its grants are never consulted for these kinds, and these kinds'
rules are never consulted for a signature. They are docat's rule engine,
ported into `internal/toolrules` with its semantics intact: a rule is a
match — globs over command, server and tool, argv token by token with
`**` for the rest and an excludes list, `where` over the request's own
JSON, env file and references — and either a class or an effect; deny
wins over allow regardless of order; an expired rule is skipped; a glob
that does not compile fails the evaluation and denies, because guessing
which way a broken rule would have decided is not the engine's to do; a
match naming a command line but no env file reaches command runs only,
so a rule about running a command cannot decide whether its secrets are
handed over — an env file's secrets, which go to the agent machine; the
secrets a published command is configured with go to the command and are
approved with the run (decision BQ). Two departures: a secret resolution is never read-only,
whatever a class rule says, since what an approval hands over is the
values; and docat's chat kind did not come. Read-only auto-approval is a
setting beside the rules, off by default.

**Where the rules live.** Since decision BP (§10), in `rules.db` in the
data directory, one signed row per rule, loaded at the unlock and gone with
the seal; `ladulas rules export` writes them as JSON and `ladulas rules
import` reads that JSON back, which is how they are edited by hand. *Until
2026-12-11* they lived in `tools.json` beside `policy.json` — docat's
`rules.json` with one setting beside the list, so one file read as the
other — and a hand edit was a supported way to write them: every write from
a screen started from the file as it stood, so an edit not yet reloaded was
adopted rather than reverted, as the signing budget's write does, and a
file that did not parse was refused rather than replaced, since writing the
rules in force back over it with one rule added would have deleted every
rule written by hand, deny rules among them. What that cost is why it
went: any process running as the user could append an allow rule to a
file the daemon would then adopt on the next write from a screen, and
nothing could tell that rule from one a person wrote. The first unlock on a
build with BP imports `tools.json` and renames it `tools.json.imported`. Do
not bring back a hand-edited rule file: export, edit and import is the same
convenience without a file the daemon trusts because of where it is.

**Unlike the signing policy, these rules are written from a front end**:
the desktop application's Rules page and rule sheet, which checks the
rule being written against the request in front of you as it is typed
(the page and the sheet's argument selector are below),
`A` on a tool card in `ladulas tui`, which shows the proposed rule
and saves it on a second press, `e` there, docat's rule editor with
the same live check (decision BH), and `ladulas rules` on the command
line, docat's `hpc rules`, with `export` and `import` (`ImportToolRules`)
for editing them as a document. Never from a phone. The rule RPCs are on
the control socket and nowhere else — not the peer channel, and not
`pkg/bridge`, which a phone serves — so a phone can approve a request
once and cannot write a rule, which is the right asymmetry for a pocket.
The argument above (decision AJ) against a screen that writes rules is about
signatures and stands for them: a rule that approves a signature unseen
is what this project exists to prevent, and a rule that approves
`kubectl get pods` is what docat existed to provide.

**The desktop's Rules page, and writing a rule from a request.** *Added
2026-12-11.* The page lists what the rules are about rather than the
rules: a row per command (`match.command`), a row per MCP server
(`match.server`) and an Other row for the rest, each with its count, and
a row opens that group's rules as `RouteRules` with the group's key as
the ID (`command:kubectl`), sliding in from the right and back out again
— the only pages that slide, since they are the only ones walked down a
level. There a rule is drawn rather than spelled out: its effect as a
pill, its command line as chips (literal, glob and `**` told apart), its
other conditions as chips of their own. It used to be one list of every
rule with its match as raw JSON, which stopped being readable at about
the size docat's own rule files reached. The rule sheet opened over a
waiting request with a command line carries docat's argument selector:
the request's command line, the pinned arguments highlighted, `**` after
them and the rest dimmed, with ← and → pinning one fewer or one more,
starting from the literal prefix (`LiteralArgs`) as docat's did. **The
daemon makes every proposal**: `ToolRules` takes `argv_prefix`, and
answers with the proposal at that many pinned arguments
(`WithArgvPrefix`) and with the request itself as `ToolRuleSubject`, so
the window draws the command line from the request's own fields rather
than from a card's text and never reimplements `ProposeMatch`. The match
as text stays one link away, for what the selector cannot say.

**A saved rule settles the requests it decides.** *Added 2026-12-11.*
Until then a rule was evaluated once, at submit, so a rule written from
a card answered the next request like it and left the one on the card
waiting for a person: write the rule, then approve the request it was
written from, which was asking twice. Now every change to the rules in
force — a save, a delete, the read-only setting, a reload, docat's
import — has `toolrules.Store` tell the engine (`OnChange`), and
`Engine.ReconsiderToolRequests` puts every waiting local tool or secrets
request in front of the rules again, through the same function submit
uses (`toolRuleDecision`), so the two cannot drift: a deny rule denies
with the rule's reason, an allow rule or read-only auto-approval
approves only while somebody is here, and a peer's request is left to
the person it was put in front of. The decision is not written anywhere
on the side. It goes into the request's own loop in `prompt` as one more
thing the loop selects on, so it is settled exactly as an approver's
answer is — audited, logged, every card withdrawn by the cancel, the
requester answered — and a person answering at
the same moment is the race between two approvers, settled by whichever
the loop takes first; the other is dropped. It is not announced, as an
approval by rule at submit is (§9): the request was on a person's
screen, and the rule that settles it is nearly always the one they wrote
there a second before, so the notice only told them what they had done.
For the first hours it was announced. A rule that decides nothing
new changes nothing on the screen, and the warning on a card that says
a rule was held back by away mode stays as it was written.

**A rule needs no name from a person.** *Added 2026-12-11.* The rule
sheet used to ask for an id, which said nothing the match did not. Now
`SaveToolRule` names a rule sent without one from its match
(`toolrules.MatchID`): the server and tool, or the command and the
literal arguments before the first glob, `secrets` in front of a rule
about env files, `rule` when the match names nothing usable — made
unique among the rules in force with `UniqueID`, so a new rule is added
rather than replacing one that happens to share the name. A rule sent
with an id keeps it, which is what editing one is, and what
`ladulas tui` and `ladulas rules` still send. The response's `saved_id`
says what the rule was saved as, and the candidate check `ToolRules`
makes no longer counts a missing id as a problem with a rule being
written.

**Away.** docat's holder was "up" only while its terminal was open, so a
closed terminal stopped every rule; a daemon is always up, and a rule
that allows would run with nobody at the desk. So **the engine is away
whenever no local front end is attached** — no desktop application and
no `ladulas tui`, the `LocalPrompt` handlers `WatchApprovals` registers —
**or the desk is soft-locked**, which is decision J's own claim that
nobody is here. While away, allow rules and read-only auto-approval do
not answer, and the card says which rule would have; every request goes
to a person, which in practice is a phone. Deny rules keep answering:
refusing needs nobody's attention. A phone answering from a pocket is not
being at the machine. `Status` reports it (`away`), and the tray says it
as a menu line linking to the rules rather than as an icon of its own,
since with the window attached it is only ever on behind a soft lock.

**What the card says.** A row is marked as somebody's word only when it
is: the session, the env file's path, the command a resolution's values
are for and where that runs, and the read-only classification. What this
machine acts on is not — the command line and directory it runs, the
server, tool and arguments it forwards, and the references it resolves
and hands over — because approving is approving exactly those. Until
2026-12-11 every row was marked, and the caveat under each value of a
card that is all such values buried the one that mattered.

The agent machine is a fact when the peer channel proved it, and only
then. `pkg/peer` names it from the channel's proof and sets
`machine_proven` on the request's `AgentContext`; every socket a program
on this machine can reach clears it on the way in — `broker.sock`'s
`Exec` and `MCPSession` (`broker.Unproven`), and the control socket's
`RequestDecision` and `ResolveEnv` — and only the broker's channel to
`ladulasd` carries it through. A program on the trusted machine can still
name any agent machine it likes, and that is drawn as its word. A desktop
card names the agent machine and session in decision W's "by which
program on which machine", with the relay's own process behind the (i),
and a mark only for what is somebody's word. On the desktop a mark is an
amber triangle beside the value, saying whose word it is on hover. A
secret resolution carries a warning that approving hands over the values
themselves. The phones draw these kinds through their generic details
arm, which is what it is for.

### Env files resolved by the holder — **decision BD**

*Added 2026-12-09, step 3 of the merge.* ttrun's job — run a command with
an env file whose values are `{{local://…}}`, `{{vault://…}}` and
`{{api://…}}` references — is `ladulasd`'s. Its pipeline came in as
`internal/resolve`, a package rather than a dependency on a ttrun
commit, and what changed on the way is where the state lives.

* **The `local://` secrets are in the store** (`StoreDocument.secrets`),
  where ttrun kept an AES file under a key from the login keychain. A
  sealed instance therefore resolves nothing, which is what sealed has to
  mean on a machine that holds credentials, and is stricter than ttrun,
  whose key was open whenever the login session was.
* **`ResolveEnv` on the control socket** takes the env file's bytes, the
  profile, the command it is for and the caller's `VAULT_ADDR` and
  `TTRUN_PROFILE` — the only two variables of the caller's it reads,
  since the daemon's own environment is not the asking program's. The
  engine decides a `REQUEST_KIND_SECRET_RESOLUTION` request built from
  the file (decision BC's rules, away mode included), and **nothing is
  read until it has approved**: no secret, no Vault path. docat resolved
  first so that its card could list what it had read; the reference set
  is known from the file without reading anything, and a refused
  resolution that had already fetched every Vault path would have done
  the one thing the refusal was for.
* **A local resolution is decided like a remote one.** `ladulas run` and
  `ttrun -- …` on the holder itself ask the engine, so the first run of a
  project's command waits for a person and a rule saved from that card
  answers the next. ttrun asked nobody once the keychain was open; a
  process of the user's reaching the control socket is not proof that the
  user is the one asking, which is the same reason a local signature is
  decided (§9).
* **`ladulas secrets get` is a resolution of one reference** and is
  decided the same way, as a *reveal* (decision CB, 2026-12-14): the
  value is printed for a person rather than handed to a command, so it
  names no env file, and the hard rule that a resolution say what it is
  for accepts an env file or a reveal. Requiring the file alone refused
  every `secrets get` from 2026-12-09 until 2026-12-14 with "the request
  does not say what it would run". **A reveal is an operator's, and a
  trusted machine's only.** An agent machine has secrets resolved for a
  command it runs (`ttrun`, `ladulas run`); it refuses a reveal itself,
  and a holder refuses one from a peer that is not trusted before
  anybody is asked. Trusted is the holder's own pairing record for the
  fingerprint the handshake proved, never anything the request says. That
  is a line about intent, not a wall: the values
  of a resolution reach the asking process either way, and an agent
  machine that claims to run something gets them. What it does not get
  is a way to ask for a secret *as such*. A secrets card lists only the
  variables that reference a secret; a literal written out in the env
  file is the asker's already. Storing, listing and removing a secret hand
  nothing over and are not decisions.
* **The Vault cache is the core's, in memory**, dropped by the seal and by
  a restart; ttrun's `cache` setting keeps its meaning for a running
  daemon. **Vault is read over its HTTP API**, with the caller's
  `VAULT_ADDR` and the token the `vault` command would use: `VAULT_TOKEN`,
  else the `token_helper` its configuration (`VAULT_CONFIG_PATH` or
  `~/.vault`) names, asked with `get`, else `~/.vault-token`;
  `VAULT_NAMESPACE` and `VAULT_CACERT` are honoured. *History:* reads
  used to shell out to `vault kv get`, which made the vault binary a
  dependency found on whatever `PATH` started the daemon; under docat on
  guppy (2026-12-14) a restart without the shell profile turned working
  resolutions into "executable file not found". Do not reintroduce the
  command for reads.
* **ttrun's `config.json` and `profiles.yaml`** are plain files under
  `<config-dir>/secrets/`, written by the CLI and read per resolution.

The values travel back over the uid-checked socket to the process that
asked, which execs its child with them and writes nothing derived from a
value to disk. `ttrun.env` keeps its name and syntax: colleagues'
repositories commit it, and it describes the project, not the tool.

**The old names still work.** `ttrun` and `docat` are links to
`ladulas`, which picks its command tree by the name it was run as, so
`ttrun -- go run ./cmd/…`, the `use_ttrun` direnv hook and the agent
rule that says `docat run` keep working unchanged. A verb whose job moved
— `ttrun serve`, `ttrun --remote`, `docat hpc`, `docat cpc` — says where
it went and exits 2, rather than being an unknown command: the person
typing it has a habit, not a typo. psync gets no alias.

**The first unlock imports.** ttrun's and docat's state is read in place
and brought in at an unlock — not a start, because the store it lands in
is sealed until then — by `internal/credimport`: ttrun's `secrets.yaml`
(decrypted with its key from the login keychain, `se.tt.ttrun`),
`config.json` and `profiles.yaml`; docat's `rules.json` into the tool
rules (`tools.json` then, `rules.db` since decision BP),
`commands.json` and `mcp.json` into `<config-dir>/broker/`, and the OAuth
tokens under `tokens/` into the store. Nothing is moved, changed or
deleted at the source, so the old tool can be put back. Nothing already
here is overwritten: a secret, a rule id, a file or a token that exists
is kept, and the record says so. Each source gets a record in the store
(`credential_imports`) naming what came, what was left and the old
tool's pairings, which do not carry over because none of them was a
Ladulås identity; a source with a record is skipped, which is what makes
the import run once. A source that is not there is not recorded, so a
tool installed later is still picked up, and one that fails part-way —
a keychain that will not give up ttrun's key — is not recorded either
and is tried at the next unlock. docat's chat rules do not come across,
since rooms do not exist here yet. `LADULAS_IMPORT=off` turns it off.
The importer does not disable `docat.service`: docat keeps working
beside Ladulås until the broker does what it does, and switching the
fleet is a step of its own.

**The broker runs what is asked of this machine.** The broker is a
process of its own, `ladulasd`'s child (`ladulasd child broker`, decision
BO; until then `ladulas-broker`, a user unit of its own), for decision Z's
reason one capability further: a published command — `gh`, `kubectl` — runs with
the operator's credentials on somebody else's say-so, and nothing about
that belongs in the address space that holds the store's key. It holds
no key and no secret, serves `BrokerService` on its own socket beside the
control socket for its clients and on its channel for `ladulasd`, and
asks `ladulasd` (`RequestDecision`, a tool-use request) over the channel
before every run, so a sealed `ladulasd` means nothing runs. **It runs on
every machine**, trusted and agent alike: on an agent machine it is where
`ladulas exec` and `ladulas mcp serve` arrive first, and it sends what it
does not publish on to a trusted machine through `ladulasd` (decision BE).
Until decision BO its unit's comment and the merge plan placed it on
holders only, and a machine upgraded on that reading had no broker and no
`ladulas exec`; a child of every `ladulasd` cannot be left out. The published commands are docat's `commands.json` in
`<config-dir>/broker/`, with docat's semantics: refused without asking
anybody when the command is not published, standard input is over 1 MiB
or a demanded directory is outside `cwd_allow`; an inherited directory
the command does not allow falls back to `cwd_default`; a command with
no directory to run in gets a scratch one; output is capped per stream
and cut with a flag; the exit status is the command's. `ladulas exec`
is its client and `ladulas commands` edits the file.

### Which trusted machine executes — **decision BE**

*Added 2026-12-09, step 3 of the merge.* An agent machine — no keys, no
credentials — asks a trusted machine to run a published command or
resolve an env file over the peer channel's `CredentialService`. The
trusted machine's `ladulasd` names the asking machine from what the
channel proved, never from the request, and hands an exec to its broker
and a resolution to its own `resolveEnv`. Both are then decided there as
a local request about that agent machine, so this machine's tool rules answer
them — which is what docat's HPC did, and is not decision BC's "a peer's
tool request goes to a person": that is about a request arriving at an
*approver* to be answered, and this is the machine that runs it deciding
what it runs.

On the agent machine, the broker sends a command it does not publish to
`ladulasd` (`RemoteExec`), and `ResolveEnv` goes to a trusted machine
when `--resolve-on` says so. `auto` resolves here on a machine with
secrets or env-file configuration of its own; on one with neither, it
asks a holder that is up, whatever else the machine is paired with; and
only with no holder up does decision BF's tier decide (the agent side of
a pairing and the trusted side of none). Until BF it was a guess from what
the instance held. *Amended 2026-12-14:* the middle clause used to be the
tier alone, so a machine without credentials that approved for an agent
machine, or was paired both ways with a phone, counted as trusted and
resolved itself. Horatio did, after a credential import on 2026-12-11
copied stale ttrun configuration into it, and every `vault://` reference
then failed against a Vault it has no route to — first as "executable file
not found", then as a timeout. A machine with nothing to resolve with
asks where the credentials are.

**docat's election is replaced, not ported.** docat elected one active
HPC among the attached ones and moved it with `T`, and the move never
took: a reconnecting HPC queued behind its own dead yamux session, and
pressing `T` with two attached left the leader where it was. Here a
trusted machine is its Ladulås identity, so a reconnect is the same
machine by construction, and there is no leader to elect. The order is
computed per request from what the links know: **the pinned machine,
then the ones somebody is at** (`can_prompt` on their last presence
beat — a front end attached, the desk not locked), **then the rest that
are up**. A machine that cannot be reached is skipped for the next.

**Pinning** is `ladulas holders pin` on the agent machine, or `ladulas
holders take` on a trusted machine, which tells every agent machine that
asks it (`ClaimExecution`, which only a machine that approves for the
agent may call) — docat's take-over, pressed where docat pressed it. The
pin is in the store. **A request that has not been decided when the pin
moves is withdrawn from the old machine** — cancelling the call takes
its card down everywhere — **and asked of the new one with what is left
of its original deadline**, as docat's README specified and its code
did not do. A request that has been decided stays where it was decided:
it may already be running. `TestExecutionMovesBetweenTwoTrustedMachines`
moves execution back and forth between two trusted machines for one
agent machine, by pin, by take-over and mid-request.

A phone pins too, since decision BF: it is not linked to the agent
machines, so it asks a trusted machine to take execution through remote
administration (`peer.Node.TakeExecutionAt`), which is the trusted
machine's `ladulas holders take` made from a pocket.

### Proxied MCP servers — **decision BG**

*Added 2026-12-09, step 3 of the merge.* docat's other half: an agent
runs an MCP server that needs the operator's credentials — `mcp-grafana`,
`kubernetes-mcp-server` — as a stdio server it starts itself, and the
server runs on the machine that has the credentials, with every call
decided there first. The shim, the inspection, the handshake cache and the
re-homing are docat's (`internal/mcpproxy`, from docat's package of the
same name); the executor is docat's HPC side, moved into the broker.

**The path.** `ladulas mcp serve <server>` (and `docat mcpserver`) is the
stdio server the agent's MCP configuration starts. It opens a
`BrokerService.MCPSession` on the local broker, a bidirectional stream
whose first message names the server and, on a re-homing, carries the
agent's recorded `initialize`. A broker that publishes the server in its
`mcp.json` starts it for this session — one server per session, because
stdio MCP is a per-client protocol — and answers `opened`. A broker that
does not, on a session nobody relayed, hands it to `ladulasd`'s
`RemoteMCPSession`, which carries it over the peer channel's
`CredentialService.MCPSession` to the executing trusted machine (decision
BE's order), whose `ladulasd` names the agent machine from the channel's
proof and hands the session to its own broker. `ladulasd` carries frames
and reads none of them, and holds no server; the broker that runs the
server is the one that inspects.

**Every call that acts is decided by the engine before the server sees
it.** So is opening a session of a server whose entry references secrets,
since decision BQ; until 2026-12-11 an opening was never decided, and
nothing in an entry was a secret of the store's. The broker parses each client message: `initialize`, `ping`, the
`*/list` methods, `completion/complete` and notifications pass; anything
else is a tool-use request (`server`, `method`, `tool`, the arguments
capped at 16 KiB) through `RequestDecision`, decided off the read loop so
a call waiting for a person does not hold up a ping. A refusal is answered
by the broker as a JSON-RPC error whose `data.source` uses docat's words
(`human`, `rule`, `refused`, `timeout`, `cancelled`, `no_approver`), so an
agent that learned to read docat's errors reads these. A message that
cannot be parsed, or an action method sent without an id, is dropped: it
could be neither decided nor answered.

**Read-only.** `resources/read` and `prompts/get`, and every call to a
server whose `mcp.json` entry says `"docat": {"readOnly": true}`, are sent
with `read_only` set, and the engine counts that as a class when no tool
rule gave one — so read-only auto-approval answers them, as docat's
pipeline did. Only a broker sets it: the engine asks a person about every
request from a peer, and an agent machine's call reaches the engine
through the trusted machine's broker, which reads its own `mcp.json`.

**Re-homing.** A session is decided once the far side answers its
opening; from then on a move of the pin ends it rather than moving it, and
the shim opens it again on the new machine with the recorded handshake,
which that broker replays to the fresh server before anything else. A call
that was in flight on the old server fails with an error and the agent
asks again — docat's behaviour, and the only honest one, since the call
may have acted. Ending is said by closing the request side end to end,
because a cancelled context did not wake a `Receive` waiting on the peer
channel. `TestAnMCPSessionMovesBetweenTwoTrustedMachines` moves a session
back and forth between two trusted machines for one agent machine.

**A sealed machine says so at once.** While no executing machine is
attached the shim holds an action call for its request timeout, ten
minutes, because the next machine to attach may well take it. A sealed
store is not that: nothing changes until somebody unlocks it, and an agent
held for ten minutes reads it as a hung server. So a session refused
because the deciding instance is sealed — the daemon forwarding it, or the
broker whose opening needs secrets — carries `sealed` on its refusal, and
the shim answers every waiting and new action call at once with "the store
is sealed; run `ladulas unlock`", asks again every second rather than
backing off, and opens the session as soon as the store does.
*History:* found on 2026-12-14, when a restart to install a build left
Horatio sealed for four minutes and an agent's kubernetes calls sat
silently until somebody interrupted them.

**An agent machine lists the trusted machine's servers.** `ladulas mcp
list`, `mcp install` without names and `commands list` read the local
broker, and an agent machine's publishes nothing, so on Horatio they said
"no MCP server is published here" and `install` refused — the agent
machine could use guppy's servers and could not find out what they were
called. Now, when the local broker publishes nothing of the kind asked
about, they ask the executing trusted machine through
`RemotePublishedCommands` on the control socket, which `ladulasd` carries
as `CredentialService.PublishedCommands` over the peer channel: names, a
type and read-only, never a command line, URL or environment, as the
broker's own list. `--on <machine>` asks that trusted machine instead; it
used to be ignored here, printing the local broker's empty list under a
path that reads the same on both machines. It is not an administration
call (decision BF) — an agent machine administers nothing — but the same
question an exec already asks implicitly, answered by any machine that
would run one for it.
*History:* found on 2026-12-15, installing grafana-ops on Horatio.

**The sockets speak HTTP/2 too.** Everything on the unix sockets was
unary or server-streaming Connect, which HTTP/1.1 carries; a session is a
bidirectional stream, which it cannot. The control and broker sockets now
accept HTTP/2 with prior knowledge beside HTTP/1.1, and only the clients
that open a session use it; between `ladulasd` and the broker the session
rides the broker's channel, which is HTTP/2 throughout (decision BO). The uid check is per connection either way.
docat's alternative — the socket handed over as a raw pipe after a
handshake — was rejected because it would have been a second protocol on
the socket, and an upgrade hijack is not something Connect's handlers
compose with.

**Remote servers.** A `"type": "http"` entry is a Streamable HTTP
endpoint the broker is the client of, piping raw JSON-RPC through the
SDK's transport (docat's HTTP executor). Its OAuth token is in the store
— decision BD's import brought docat's `tokens/<server>.json` in as they
were — and the broker reads it with the control service's `MCPToken` and
writes a refreshed one back with `SaveMCPToken`, holding it in memory
only while a session uses it. ladulasd hands a token out only for a
server its own broker's `mcp.json` publishes as remote HTTP, and neither
call is on remote administration's list, so no other machine can ask for
one. A token that a server rejects or that cannot be refreshed makes the
session fail with "needs `ladulas mcp login`"; `ladulas mcp login
<server>` runs docat's `hpc login` flow (dynamic client registration, an
authorization code with PKCE, a loopback redirect) on the machine that
publishes the server and keeps the token in the store. The broker never
starts that flow itself: a call arriving from an agent is not the moment
to open a browser.

**Not carried:** docat's built-in `tools` server, a `run` tool over the
published commands; `ladulas exec` is their route.

### Secrets in what a machine publishes — **decision BQ** (2026-12-11)

*Added 2026-12-11.* An `mcp.json` entry's `env` value or HTTP header, and
a `commands.json` entry's new `env`, may reference secrets in the env
file syntax: `{{local://grafana/token}}`, `{{vault://secret/x#token}}`,
`Bearer {{local://sentry/token}}`. Until then an entry's values were
plain text in a plain file, so a server's token sat in `mcp.json` beside
its URL, and a command took its credentials from the operator's own login
or not at all.

**Who resolves them.** Not the broker. The broker is the process that
runs what somebody else asked for (decision BO), and it holds no key and
no secret; a broker that could ask for a secret by name could ask for any
of them. So the broker asks for a *decision* about a run or a session, as
it always has, and `ladulasd` reads the entry that decision names from its
own copy of the broker's configuration (`<config-dir>/broker/`), puts the
entry's references on the card (`ToolUseRequest.secrets` and
`secret_headers`, names and references, never values), and — after an
approval, and only then — resolves those references and no others, with
decision BD's resolver and the store's secrets, and hands the values back
in the decision's response (`secret_env`, `secret_headers`). The broker
sets them in the command's or the server's environment, or sends the
headers, for that run or that session, and keeps them nowhere else. What
the asker put in the secrets fields is dropped first: the card says what
this machine's configuration hands over. The values go only over the
broker's channel: a program on the control socket that asks
`RequestDecision` about the same command gets a decision and no value,
and its card names no secrets, because none would be handed to it. A
sealed store resolves nothing. Nothing derived from a value is logged,
audited or written down; the card and the audit carry the references.

**A run's secrets are approved with the run.** Approving `gh pr view`
approves handing `gh` its configured `GH_TOKEN`, and a rule that allows
the run allows that too. This is not decision BC's line that a rule about
running a command cannot decide whether an env file's secrets are handed
over, and the difference is who gets the values and who chose them: an
env file is the agent's, and a resolution hands its values to the agent
machine; a published command's env is the operator's, written on this
machine, and its values go to the command that runs here, whose output is
what the agent sees — the same as the operator's own `gh` login, which a
run has always used.

**Opening a session is a decision when the entry references secrets.**
The broker asks about the opening before it starts the server, as a
tool-use request with `session_open` set, which `ladulasd` names with the
method `ladulas/open` so that a rule can be written about the opening
apart from the calls (`{"server": "grafana", "where": {"method":
["ladulas/open"]}}`); a rule naming only the server answers both, and one
naming a tool answers neither. A client that sends `ladulas/open` as a
call is refused without asking anybody. An opening is never read-only,
whatever a class rule or the server's `readOnly` says, for the reason a
secret resolution is not: what it hands over is the values. An entry
whose values reference nothing is opened as before, undecided. Rejected:
resolving at the broker's start, which would keep every server's secrets
in the broker's memory whether or not anybody used the server; and a
per-entry grant, which would be a standing permission a card cannot show.

**Plain values are not flagged, except one.** A value that references
nothing is the broker's to use and is not part of what an approval hands
over; a `GRAFANA_URL` is meant to be plain. The exception is a remote
server's `Authorization` header written as it is sent, which is a
credential in a plain file by construction.

**The files are written through `ladulasd`.** `ToolsConfig`,
`SaveMCPServer`, `DeleteMCPServer`, `SavePublishedCommand`,
`DeletePublishedCommand` and `MoveHeaderToSecret` on the control socket
read and write `mcp.json` and `commands.json`, and `SecretsConfig` and
`SetSecretsConfig` the resolver's `config.json`. `ladulasd` writes them
rather than the broker, although the broker reads them, for the reason
the broker does not resolve: the process that runs what somebody else
asked for has no business changing what it publishes. None of these is a
decision. Writing a reference hands nothing over — it is resolved only for
a run or a session that is itself decided — and they do what `ladulas
commands publish` and an editor already do to the same files. A write
starts from the file as it stands and changes one entry, and within it
only the fields this program knows, so a key written by hand is carried
through; it goes through a temporary file and a rename; and a file that
does not parse is refused rather than replaced, as `tools.json` is
(decision BC). `MoveHeaderToSecret` stores a plain header's value as a
`local://` secret and writes the reference in its place inside `ladulasd`,
so the value never crosses the socket. None of these is on the broker's
channel or on remote administration's list.
**The Tools pages.** The desktop's sidebar has a Tools group under Rules —
MCP servers, Commands and Secrets, each with how many there are — and
the pages draw these calls. A server's or a command's row opens its page,
which slides in as a Rules group does and edits the entry: how it runs,
its environment (or a remote server's headers), where a command may run,
its limits, and its rules, one link away. A variable whose value is one
`local://` reference is drawn as the secret; the lock beside it picks
one, starts a Vault reference, or writes a new secret, whose reference is
put in the row when it is saved. **These editors are pages, not sheets**,
which is a departure from decision AF's rule that every form is a sheet:
AF's reason is a repaint emptying a field — the poll's until decision CE,
an event's since — and neither ever rebuilt the Tools pages
(`desktop.Live`), as neither rebuilt a Rules group. A
secret's value is the exception, and is typed only in a sheet that hides
it. Secrets are browsed one folder at a time — a name is its path, so the
folders are the slashes in the names, at any depth — with a breadcrumb,
folders first, and a search over every level; each secret says which
published servers and commands reference it, computed from the two
files. A value is never drawn: a secret is added, replaced or deleted.
Beside them, the resolver's Vault address and cache, its api:// template
and its profiles.
The terminal draws the same pages from the same reading (§12, [the
terminal's Tools pages](#the-terminals-tools-pages)).

*Extended 2026-12-12.* **A profile is edited from the Secrets page**, on a
page of its own slid in over it (`desktop.RouteProfile`): its variables,
each with the lock a server's environment has, and its api:// endpoint
overrides. `SaveSecretsProfile` and `DeleteSecretsProfile` write
`profiles.yaml` the way the broker's files are written — from the file as
it stands, changing one profile and within it only its `variables` and
`config.api_endpoints`, carrying the rest through (other profiles, the
profile's own `vault_addr` and `cache`, keys a newer ttrun knows, and the
comments, since the file is YAML and edited by hand), through a temporary
file and a rename, and refusing a file that does not parse. A value is
written as it stands and nothing is resolved: a secret goes in as its
reference, and a profile is used only by a resolution that is itself
decided. It is a page rather than a sheet for the reason the server
editor is, and because the lock's picker is a sheet, and a sheet opened
over a sheet closes the first.

*Extended 2026-12-12.* **The Vault card says whether Vault answers**:
Reachable, Sealed, Unreachable or Not set, from `VaultHealth`, which asks
the configured address's `sys/health` with no token and a three-second
timeout, from `ladulasd`. It is an upstream call made while serving a
caller, which this design treats as a privilege question first, and it is
not one: it carries no credential of this machine's, `sys/health` is
unauthenticated on every Vault, and the address is `config.json`'s rather
than anything the caller sent, so it can reach nothing a caller chose.
It asks for every state to answer 200 and reads the body, so that a proxy's
503 is not taken for a sealed Vault. Whether the operator's token is still
good is not checked: that would be a credentialed call made for a screen.

*Extended 2026-12-12.* **What runs and what was handed out.** Each server
on the MCP list carries a status: *Action needed* for a plain
`Authorization` header, *Running for* the agent machine (or the client on
this machine, from its `initialize`'s `clientInfo`) while a session is
open, *Signed in* for a remote server with an OAuth token, and *Not
running* otherwise. Each secret's row says when it was last *Handed out*,
or *Never*. Both come from one control call, `ToolsStatus`, computed in
`ladulasd`: the sessions are the broker's to say, and it says them over
its channel (`BrokerService.MCPSessions`, which lists server, session id,
agent machine, client and start, and nothing a session carries); the
hand-outs are the newest approved `DECISION` entries of the audit log —
a secret resolution's references, and the configured secrets on an
approved run or opening — looked through to the 5000 newest such
approvals, so a reference handed out only before them reads as never.
The window could read the log itself, read-only, as the Activity page
does; it does not, so that a page drawing does not scan a database that
can run to hundreds of megabytes, and so that what counts as a hand-out is
decided in one place. An approval is what is counted: a resolution that
failed after it still reads as handed out. A broker that does not answer
within two seconds leaves the sessions unknown, and the list then calls
no server *Not running*. `MCPSessions` is served on the broker's socket as
well as its channel, like the rest of `BrokerService`: the names it gives
are no more than a process running as the operator could learn from
`ps`.

*Extended 2026-12-12.* **Where a command may run is picked as well as
typed.** *Add a project…* lists the projects this machine syncs, asked of
`ladulas-sync` as the Sync pages ask it, each as the `project:<name>`
entry the broker resolves to wherever this machine keeps the project
(decision BK), with a row for a project not synced here yet; *Choose a
directory…* is the file chooser, writing a path under home as `~/…`,
which the broker reads as the executing machine's home; and every entry
stays a text field. The window lists the projects itself rather than
through `ladulasd`, which does not know them: it already talks to the
sync process for the Sync pages, and a project name is not something a
control call should vouch for.

*Extended 2026-12-12.* **The Secrets page is a list with an aside.** A
row of the list, and of the Vault view, is drawn as the MCP list's is: its
name over a line of quiet notes (a folder's count, the servers and
commands that use a secret, when it was last handed out or read), then
three fixed columns — the Strict mark, the actions, the chevron of a row
that opens — so that the marks and the buttons line up from a folder row
to a secret row, and a row without an action leaves that column empty. A
row made strict by a folder above it has its mark shut and disabled, the
same width as any other, and the note under its name says *Strict
through* the folder.

*Changed 2026-12-12.* **The Strict mark is a lock, not a check**
(`kit.StrictLock`, from the touch and feedback kit). A tick reads as
something set, which marking is and lifting is not: lifting asks a person
(decision BP), and a box that stayed ticked after it was cleared, until an
answer came back, looked like a click that had not taken. The lock says
all three states in place — *Strict* with the shackle shut, *Not strict*
with it open, and *Waiting…* with it half lifted while a lift waits for a
person — and the toast still says the rest. The column is the lock's width
in its widest state, so that a lock lifting or closing does not move; that
is wider than the check was, and the names give up the room. The notes give way first when the row is short of
room: the strict note is cut short rather than dropped, then the other
words, then the pills. The configuration cards are an aside to the right
of the list (`kit.NewAside`), tops level, asking for 260 px, and go under
the list only when the list's narrowest rows and the aside do not fit
side by side — below a window of roughly 900 px with the sidebar shown.
Until 2026-12-12 a row put everything on one line — folder counts,
pills, *Handed out*, the check, Replace and Delete — so a folder row's
check sat further right than a secret row's, a strict-by-folder row
replaced its check with *Strict (folder/)* text of another width, and the
list's narrowest row was 515 px wide: at a 1120 px window the aside never
fitted and the cards were always stacked under the list. What must not
come back is a row whose columns' widths depend on what the row holds.

### Agent machines' git configuration waits for a person — **decision BJ** (2026-12-10)

An agent machine syncs projects with the trusted machines, and sync
carries a repository's `.git/hooks`, `.git/config` and `.git/info` as
files (git's objects and refs go by git sync). Unheld, an agent machine
could plant a hook that runs on the next `git commit` on a trusted
machine, with its credentials, or a `core.sshCommand` that runs on the
next fetch — the back door between the tiers that BF's tiers made
visible. So **an update from an agent machine to any of those is synced
and not applied on the machine that receives it** until somebody approves
that one update.

* **Where it is held.** File sync on the receiving machine fetches the
  content as usual and records it in `git_hold` instead of moving it into
  place (`filesync.Holdable`). `.git/hooks` and `.git/info` are held
  themselves as well as what is in them, since either can be replaced by
  a symlink, and a `.git/hooks` pointing at an ordinary directory of the
  project would make every file there a hook; only the plain creation of
  the directory passes. Until 2026-12-10 only what was below them was
  held, which let that symlink through unasked. The tree and the index keep the version
  this machine had, so an old hook keeps running, a new one does not
  exist and a deleted one stays. The received watermark moves on. A peer
  is held when this machine recorded it as an agent machine at pairing;
  updates from trusted machines are not held — they trust each other with
  a shell already — and a peer whose row cannot be read is held.
* **Who answers.** The sync process's hold manager asks `ladulasd` over the
  sync route on its channel (`DecideGitHold`), which raises a card of its own kind,
  `REQUEST_KIND_GIT_HOLD`, through the one engine, so it reaches every
  front end and the phone. The machine on the card is `ladulasd`'s pairing
  record, looked up by fingerprint, not the sync process's word. **No rule,
  grant, "always" or away mode answers it**: a large file is approved by
  pattern because its size is the risk, a hook one update at a time
  because its content is. The card shows the newest content against what
  this machine has as a diff, and for `.git/config` the keys that change,
  with `core.sshCommand`, `core.fsmonitor`, `core.hooksPath`, aliases,
  filters and the other keys that name something git runs called out.
* **What an answer does.** A yes writes the content into the tree, through
  a temporary file and a rename, and nothing more. It works relative to
  open directories and follows no symlink below the parent folder
  (`treefs`, as file sync does), because the same agent machine may have
  turned a directory of the project into a symlink by an update that was
  not held, and what a person approved for `sub/.git/config` must not land
  wherever `sub` points; the first version followed them. What is at the
  path and is not what the update is, such as the directory a symlinked
  `.git/hooks` replaces, is removed first. The scanner finds the result
  as a local change, whose version is concurrent with the agent's and has the
  same content, so the two merge without a conflict. It is not a grant;
  the next update to the file asks again. A no leaves the hold declined
  and this machine's version in place. Nobody answering (a timeout, no
  approver) is not a no: the hold is asked about again an hour later, and
  at the next start. A newer update supersedes one that is waiting, and an
  answer about the older one is dropped, so a card never queues
  intermediate versions. Another trusted machine's approval of the same
  update reaches this one as a trusted machine's change and settles its
  hold as already in place.

What this leaves, stated rather than hidden: Makefiles, `package.json`
scripts and the source itself still sync from an agent machine unheld and
run when you build — reading the agent's work before running it is the
same discipline as reviewing a pull request — and `.envrc` is gated by
direnv's own `direnv allow`.

**Hooks a repository keeps in its own tree are held too.** A repository
that points `core.hooksPath` at a directory of the project, as husky's
`.husky/` does, makes every file there a hook, though none is below
`.git`. So an agent machine's update to anything in the directory that
the *receiving* machine's own `.git/config` names — relative to the
working tree, or an absolute path inside the project — is held like one
in `.git/hooks` (`filesync.hooksDirs`, reading the config through
`treefs`); the agent machine's config has no say in what runs here. A
`core.hooksPath` outside the project is not sync's to carry, and one that
is the whole project is not taken as a reason to hold every file. Two
edges remain: a global or included `core.hooksPath` is not read, and when
one batch both sets `core.hooksPath` and adds the files, the files arrive
before the setting is approved, so the card for the setting is where they
are looked at. Until 2026-12-10, the day BJ landed, such a file was an
ordinary file of the project and fired on the next commit.

**The agent machine is told.** After an answer the trusted machine calls
the agent machine's `GitHoldService.Settled` (sync's peer service, through
both `ladulasd`s, best effort): a decline is recorded there in
`git_hold_declined` with the reason and the declining machine's name from
the agent machine's own pairing record, and listed by `ListGitHolds` and
on the Sync page's Conflicts, so its copy and the trusted one are visibly
different rather than silently so; an approval of a later update clears
it. The receiver refuses a report from a machine it did not record as
trusted, or that does not share the project. A machine that is away when
the answer comes hears nothing, and the trusted machine's hold row still
says why. Until 2026-12-10 nothing was sent, which BJ had decided
against.

### A person's ignore rules are not an agent's to overrule — **decision BM** (2026-12-10)

Sync's rules — ignore, demotion, large-file approvals — replicate between
every pair of machines, and psync always let an agent change them: its
MCP tools add, edit, promote and delete rules, and so does the CLI an
agent runs. That stays. Agents keep adjusting sync's rules for their own
convenience — demoting a build directory, approving a dataset, ignoring a
cache — and Hugo's call is that a certain level of trust is what keeps
that reasonably convenient. **The line is an ignore rule a person set.**
An ignore rule on a trusted machine is what keeps a file there and away
from every machine it syncs with, an agent machine included: remove it,
or out-rank it, and the trusted machine sends the agent machine what it
held back — `.env` files, keys, a `secrets/` directory, whatever someone
decided an agent should not have. An agent that wants those files only
has to ask sync nicely. So:

* **Every rule has an owner, a person or an agent**, recorded on the row
  as the owner of its current version (`rule.owner`), replicated with it
  (`RuleRow.owner`), and shown in `ladulas sync rules list`, MCP's
  `list_rules` and the Sync page's rules.
* **Who a local change belongs to** (`rules.OwnerOf`): the desktop
  application is a person; MCP is always the agent; the CLI is a person
  on a trusted machine and the agent on an agent machine. An actor the
  store does not know is the agent. An agent running the CLI on a trusted
  machine therefore counts as a person, which is accepted: trusted
  machines are where Hugo works, and a CLI that asked there would be
  asking him about his own typing. The local API takes the actor as the
  caller says it, as psync's always did; something running as the user on
  a machine can write that machine's database anyway, and what protects
  the trusted machines is the next point, not the actor string.
* **A machine knows its own tier from its own pairings**, which ladulasd
  reads and hands the sync process as the sync route's
  `WatchSyncPeersResponse.self.trusted`: trusted when it is the trusted
  side of a pairing made with a tier (both trusted, or the one that
  answers for an agent machine) and the agent side of none. A machine
  with no pairings, or with only pairings older than tiers, cannot tell,
  and **is not trusted** — the CLI there is the agent, and a person
  protects its rules from the app. That is the opposite default from
  `isAgentMachine`'s (BE, where resolving here is the safe guess); the
  safe guess here is that the CLI might be an agent.
* **A receiver believes "person" only from a trusted machine.** A row from
  a machine recorded as an agent machine at pairing is the agent's,
  whatever it says, and so is a trusted machine's row whose owner this
  binary does not know. The tier is the receiver's own record of the
  sender, never the sender's word.
* **An agent cannot edit, move or delete a person's ignore rule.** Locally
  the store refuses (`rules.ErrPersonsRule`, `PermissionDenied` on the
  local API), with a message saying it is a person's and that a person
  can change it in the Ladulås app; undoing a person's change by an agent
  is refused the same way. On the replica path, an agent's row that would
  change a person's ignore rule is refused and left out
  (`MergeResult.Refused`, logged): an edit, a delete, a move to another
  tier and a change of kind alike. Refusing rather than answering with a
  newer version of the person's rule keeps a trusted machine from fighting
  an agent machine version for version; the agent machine keeps its copy,
  which governs only what it indexes itself. An agent's row that says the
  same as the person's rule merges its version and leaves the rule the
  person's.
* **A rule an agent adds cannot undo one.** Later rules win, as in
  gitignore — except that a negation that is not a person's does not
  re-include a path the person's ignore rules exclude, read from the
  person's rules alone in the same order (`Matcher.Self`). So an agent's
  `!secrets/` in the project tier does not undo a person's global
  `secrets/`, and `!deploy/key.pem` does not undo their `*.pem`; a
  person's own `!keep.log` still re-includes what their `*.log` ignores.
  The ancestor rule applies as it always did, through the same check: a
  directory a person excluded stays excluded, so nothing inside it can
  be re-included by anybody's negation of a file in it. The agent may
  still add the negation (it is not refused: it may undo a default, or
  an agent's own ignore); a status explanation names the person's rule
  and the negation it set aside. The second pass runs only when the
  deciding rule is a negation that is not a person's, so ordinary paths
  are matched once.
* **What a machine ignores is never served**, whoever asks and however
  (`source.open` in `filesync`, checking the path and its ancestors
  against the serving machine's own rules). An ignored path is never
  announced, so a peer only asks for one when it went looking — and until
  the review of this decision it would have been answered: a range
  request names a path and offsets and nothing else, and was served
  whatever was on disk, and a whole-file request was served to anybody
  who knew the content hash, such as a machine that had the file before
  the rule. Every rule above governs what the trusted machine's index
  offers; this is what makes it govern what leaves the machine. An agent
  machine's own copy of the rules decides only what it takes, never what
  a trusted machine gives it.
* **A person's rule that reached a machine as an agent's first** — passed
  on by an agent machine before the trusted machine that made it was
  heard from — is corrected when the trusted machine's row arrives: a
  trusted machine's word that an ignore rule is a person's wins over a
  local copy that is an agent's, whatever the versions say. Nothing
  legitimate makes an agent's version of a person's ignore rule, so the
  only way the local copy is newer is that an agent changed the copy it
  was handed.
* **Protecting** (`ProtectRule`, `ladulas sync rules protect`, `rules add
  --protect`, "Protect from agents" on the Sync page) makes an agent's
  rule a person's. It is a person's act: MCP cannot, ever. On a trusted
  machine the app and the CLI do it at once. **On an agent machine it asks
  a trusted machine**, since nothing written there would be believed: the
  agent machine's sync calls a trusted peer's `RuleSyncService.Protect`
  with its row, the trusted machine merges that row as the agent
  machine's and asks its own ladulasd (`DecideRuleProtect` on the sync
  route, the path a git hold takes), which raises a card of its own kind,
  `REQUEST_KIND_RULE_PROTECT`, through the one engine — every front end
  and the phone, answered by a person only, never a rule, grant or away
  mode, as BJ's. The card shows the trusted machine's copy of the rule
  and the asking machine from ladulasd's pairing record. A yes writes the
  rule as a person's there (actor `approval`) **only if it still says what
  the card showed** (`Store.ProtectAsShown`, `rules.ErrProtectChanged`
  otherwise, answered to the agent machine as a decline). Until the
  review of this decision the yes protected whatever the row said by the
  time the answer came, and the agent machine's stream keeps arriving
  while a card waits: a card for `*.cache` could protect the agent's
  `!secrets/` it had been edited into, a person's negation that undoes
  the person's `secrets/`. The written rule replicates back; the
  agent machine merges the answer at once so the CLI can say so. The
  trusted machines are asked in turn until one answers; with none to ask,
  the CLI is told to protect it in the app on a trusted machine. A
  protection is recorded as an edit and is not undone — a person's rule
  handed back to the agents would be the change an agent may not make,
  done the long way round (`rules.ErrUnprotect`); a person who no longer
  wants it deletes it.
* **What existed before this is a person's.** The migration that adds
  `owner` defaults every row to `person`, and psync's rules, imported
  after it, take the default too: they were set before anything recorded
  who set them, and taking them for an agent's would have handed every
  existing ignore rule to the agents.
* **Demotion rules and large-file approvals stay open to agents.** Their
  owner is recorded, and becomes the agent's when an agent changes one,
  but nothing is refused and nothing is set aside: a demotion costs
  inotify budget, not secrecy, and an approval only lets through a file
  that is already not ignored.

What this leaves: a person's rule on an agent machine is only that
machine's — anything there can write its own database, and its rows reach
the trusted machines as the agent's — so the rules that hold are the ones
a person sets or protects from a trusted machine. A person's rule made on
a trusted machine reaches another trusted machine only from a trusted
machine; two trusted machines that are connected through nothing but an
agent machine hear each other's rules as an agent's.

**Git is not covered, on purpose.** Ignore rules govern what file sync
carries, not what gitsync does: a file committed to a repository reaches
an agent machine through git whatever the rules say about its path.
Committing is a deliberate act of a person's, so BM promises that a
person's ignore rule keeps a file off agent machines only as long as it
stays out of git. (BJ's hold is about what an agent machine's git
configuration may run, not about what content travels.) Stretching the rules over git would mean refusing commits, or
rewriting history in transit, for a promise nobody asked of them
(decided 2026-12-10).

A trusted machine still on a binary from before BM sends rows with no
owner, which count as an agent's, so a person's change made there is
refused by upgraded machines until it is upgraded. That is the safe
direction, and the fleet is migrated all at once anyway.

### A request reaches the person wherever they are — **Decision BY** (2026-12-14)

**Every approver is the same person.** Ladulås is one person's machines
and devices — the laptop, the headless box, the phone — and pairing one as
an approver of another says that the person may answer there for the other
machine. Nothing in this section arbitrates between people. A request that
reaches three devices is one question put to one person in three places,
so that they can answer it wherever they happen to be. What differs
between the places is what each machine may decide about — whose key it
is, what its trust records say — and that is what the rules below are
about.

**What was wrong.** A request from another machine stopped at the first
machine it reached. Horatio holds no keys and borrows `work` from guppy
(decision T); guppy decided each signature and asked only its own screen,
because the engine passed no request from a peer to another machine
(`RemoteHandler`). So the iPhone that approves for guppy was never asked,
even with the app open, and a commit on the headless box could be approved
only by walking to guppy or ssh-ing into it. The same held for an agent
machine holding its own key and asking guppy for a decision: phones pair
with trusted machines, not with agent machines, so the phone never saw it.
Tool uses, secret resolutions, git holds, rule protection and strict lifts
were never affected — an agent machine has its trusted machine raise those
as its own requests (decision BE), and its own requests go to all of its
approvers.

The rule had two reasons. A pair of instances naming each other as
approvers would bounce a request between them; and an approver was taken
to be "a human who agreed to answer for a requester, not a router". The
second was the wrong picture — it is the same person — and the first
needed a bound, not a ban.

**A request from a peer goes one hop further, to every device that draws
where it started.** A machine passes it on to its own approvers, dialled
and collecting, marked as passed on (`ApprovalRequest.relay`): where it
started, as the passing machine's channel proved it, and whether the
passing machine signs (a borrowed key) or the machine it started on does.
The receiver takes it as a request from a peer and passes nothing marked so
on, so the bound is enforced by the receiver whatever it is. Never back to
the machine that sent it, and never a pairing, which is settled between two
machines at their two screens. A relay on any request that did not come
from a peer is dropped before anything is drawn from it. The rule is
`mayRelay`, and the approvers it admits are `RelayApprover`s.

**The card names where the request started.** The receiving side names
the requester from its own channel, so a phone asked by guppy would draw
"Git signature for guppy" over Horatio's commit — the one fact the
approval is about, hidden. The card is titled for the machine it started
on, says "Horatio, borrowing guppy's key" or "Horatio, through guppy", and
says that this is the passing machine's word. **Only a device that draws
it is handed one**: a collector says so on its fetch
(`FetchPendingRequest.shows_relay`) and a dialled approver on its presence
heartbeat (`PresenceEvent.shows_relay`); a device on an older build is
passed nothing, and would otherwise show the passing machine as the one
asking.

**A borrower asks every holder of the key at once** (§10, superseding the
order decision AT kept). The first decision settles it; a denial is never
taken to another holder.

**One request is one card on a device, however many roads it comes by.**
With every holder asked, and each passing the request on, one request can
reach a device several times: from each holder, and as a holder itself.
Each road stays a request of its own, owed an answer signed over its own
bytes by the machine that sent it. What is shared is the card: roads with
the same origin, request id, kind, key and payload digest board one card,
the first to arrive shows it on this device's screen, and the others ride
along — still passing themselves on to the devices they reach. The answer
goes to one road, and the others are told it was answered elsewhere, which
is a `NO_APPROVER` report and not a decision (decision AC), so the machine
waiting on that road goes on waiting for the one that has the answer. A
road arriving after the card was answered is told the same at once. A road
that was showing the card and goes away undecided hands it to the next
after a two-second grace, because a road usually goes because the request
was decided elsewhere and its siblings follow a moment later. The phone's
record of what it has handled is keyed by the machine and the request id
for the same reason; keyed by id alone, the second road was taken for the
first and handed its answer, which the second machine refused.

**A push names the request, so the phone alerts once.** Every machine
parking a request for a phone sends the same opaque thread with its
wake-up — a hash of where it started and its id — and the relay sends it
as the push's `apns-collapse-id`. A shared collapse id was taken out
because it made every later request's push silently replace the first
banner (`pkg/apns`); one per request replaces only a push about the same
request, and two requests still alert twice. The relay learns that two
pushes are about one request, and nothing else about it.

**A promise is placed where the person picks.** "For an hour" on a card
that came by several roads offers each machine it could live on: this one
when it holds the key, which keeps a grant as before; each machine that
passed it on, which is handed a delegation (decision P) addressed to it
and scoped to the machine the request started on; and the machine it
started on, when it holds the key and asked directly. One place is not
offered as a choice. The default is this machine, then a road straight
from the machine it started on, then the first. A delegation placed on a
machine that passed a request on answers that machine's requests from
then on, because a delegation answers whatever its scope covers and the
scope names the asking machine — one made about the machine itself never
matches another's request, since `covers()` compares the requester like
every other field. It is the same bookkeeping a delegation has always had:
the device that made the promise lists it, revokes it, and is told what it
covered. Security, decision AG's sentence: a promise placed by a device the
machine would take a live answer from can produce nothing a live answer
could not; it removes the round trip, not the decision.

*History.* The first cut of BY, two days earlier, passed only a borrowed
signature, only to collecting phones, and took "approve for a while" off a
borrowed card, because a promise made there would have been delegated to
the holder and covered the holder's own signing. It was the bookkeeping
that was missing, not the button, and the narrower rule left a laptop with
the key unasked. Do not narrow the hop back to phones, and do not take the
promise off a passed-on card: the person is the same wherever they answer.

### Asking less loudly — **Decision CA** (2026-12-14)

**One person, many devices, and most answers need nobody.** Decision BY
put every request in front of the person wherever they are. What it made
plain is how much of that was noise: a grant, a key parked by its own
session, an allow rule or a promise on another device answers most
requests within a second, and each of those raised a desktop notification
here and, for a request parked for a phone, a push that arrived after the
answer. The person was also usually sitting at a card on a desk or a
laptop already when the phone buzzed for it. Three changes.

**A request decided without asking is recorded, not announced, by
default.** `policy.json` has `defaults.announceAutoApprovals`, off unless
set; `ladulas policy announce on|off` and the desktop's Settings screen
write it through the daemon. The engine marks such a decision `quiet`,
the front end puts it in the activity list and raises nothing. A policy
rule that sets `notify` itself is announced regardless, because somebody
asked about that rule in particular; `notify` defaulting to true for an
approving rule is why the rule's own word has to be told apart from the
default (`Evaluation.NotifyAsked`). *History:* §9's vocabulary said an
auto-approval still shows a passive notification, Secretive's pattern,
on the argument that silent auto-approval is how fatigue turns into an
unnoticed compromise. In use it was the fatigue: dunst carried a
notification for nearly every ssh login, and a stream nobody reads hides
the one that matters as well as silence does. The activity list is where
the record lives; do not make announcing the default again without a
way to announce only what is unusual.

**A push waits.** A parked request's push goes out after a second
(`wakeDelay`), and only if the request is still parked then — so an
answer that needed nobody makes it unnecessary. While somebody is
present it waits twenty seconds instead (`presentWakeDelay`): long
enough to read the card in front of them, short enough that a person who
walked away from an unlocked screen is still reached well inside SSH's
ninety. Presence holds a push back; it never cancels one, because the
person who walked away is exactly the case presence cannot see.

**Somebody is present** at a machine when a front end that prompts is
attached, local approval is not suspended, logind does not say the
session is locked or idle, and at least one attached front end has not
said its person is idle. A front end says so from Wayland's
`ext-idle-notify-v1` (`internal/waylandidle`, two minutes without input),
which is what hypridle itself uses and the one signal every current
compositor offers. Where the compositor offers version 2 it is the
*input* idle notification, which goes by input alone (2026-12-16). The
version 1 notification is a screen locker's: it honours idle inhibitors,
and on Hyprland a window taking focus counts as activity, so the approval
prompt — mapped and focused on a locked desk — reported its person back
within milliseconds of every request, and every phone push was held for
twenty seconds while nobody was there. Do not go back to version 1 where
version 2 exists. logind's `LockedHint` and `IdleHint` are the fallback
that GNOME and KDE set and Hyprland's tools do not. A front end that says
nothing — a terminal, a desktop without the protocol — counts as
somebody, which is safe because presence only delays. An approver puts
`person_present` on its heartbeat and sends a fresh one the moment it
changes, so a laptop where the person is sitting holds back the phone's
push for a request from the headless box too. macOS front ends say
nothing yet.

**Do not disturb counts as idle** (decision CG). A desktop with it on
reports its person as idle whatever the compositor says, so a phone is woken
after a second rather than twenty: a person who has asked not to be
interrupted at the desk is not going to answer there, and the phone in their
pocket is the approver that can.

**And a screen lock no longer suspends approval.** `--on-session-lock`
is `off` by default, reversing decision J's default for it: on a desk
that locks itself after ten idle minutes every return meant turning
approval back on. The session is watched with every trigger off, because
locked or idle still says nobody is at it. Watching it found two reasons
the trigger had never fired on a Hyprland desk: hyprlock never sets
`LockedHint`, and a daemon under the user's service manager asked logind
for its session by pid and was given the manager's, whose hints never
change. It now watches the user's graphical session (logind's
`User.Display`).

## 10. Keys and key storage

### Where keys live

Keys do not move by themselves. Enrollment of a new device means
generating a new key there and adding its public half wherever it needs to
go (GitHub, `authorized_keys`, allowed-signers) — Secretive's stance, and
the only one compatible with hardware-resident keys. Different keys on
different instances is the normal state, not an edge case. Using a key
never moves it: that is what `RemoteSign` is for, and no amount of
convenience changes it.

The exception is deliberate and is named as such: a **portable** key is
one whose private half is bytes in a store rather than a handle into a
secure element, and bytes can be copied to another instance by somebody
who decides to (decision S, below).

* **Desktop SSH keys**: ed25519 (RSA supported for legacy). Stored
  encrypted at rest (below); usable locally with approval, or remotely by
  paired requesters via `RemoteSign`.
* **Mobile SSH keys**: `ecdsa-sha2-nistp256`, generated in the Secure
  Enclave (iOS) / Android Keystore with StrongBox where available, TEE
  fallback. **This is forced, not chosen**: Apple's Secure Enclave is
  P-256-only by documentation; StrongBox's KeyMint HAL explicitly excludes
  curve 25519; Android's TEE ed25519 (API 33+) is undocumented territory
  in combination with per-use biometric gating, while P-256 +
  `BiometricPrompt.CryptoObject` is the well-trodden path. P-256 is
  first-class everywhere it matters (OpenSSH since 5.7, GitHub auth and
  signing, `gpg.format=ssh`), and hardware-resident P-256 with the nonce
  handled inside the secure element beats software ed25519 for this threat
  model. Mobile signing keys are biometric-gated per use, which composes
  naturally with the approval prompt.
* **Portable keys**: ed25519 (RSA on import, for legacy), private half in
  the store, on every platform including the phone. They are the desktop
  key of the first bullet, and saying so is the whole of the design: a
  phone that holds one holds the same document a desktop does and signs
  the same way. What distinguishes them is what the word says — they can
  be handed to a paired peer (decision S).

### Every key says it is not quantum-safe (2026-12-16)

Every key list — `ladulas keys list`, the desktop's Keys page and both
phones' — puts a caution beside a key's algorithm, and the key's own sheet
says what it means. `keystore.AlgorithmCaution` decides it from the SSH
algorithm name alone, so every surface says the same thing:
**"Not quantum-safe"** for ed25519, ECDSA on any NIST curve and RSA,
including their certificate and security-key forms, and **"Weak"** for
DSA. An algorithm it does not know carries nothing, because the types it
would not know are the newer ones, which is where a quantum-safe type will
come from.

That is every key Ladulås generates or imports today, and the label is
deliberately on all of them. Elliptic curves and RSA rest on problems a
quantum computer solves, and mathematical advances short of one —
reported in late 2026 against P-256 in particular, with browsers said to
be deprecating it — wear the same problems down without waiting for the
hardware. No SSH key type that servers and git hosts verify is
quantum-safe yet, so there is nothing better to generate: the defaults
above stay as they are, and the label marks every key that will need
replacing the day such a type exists. A P-384 key is not the way out —
it is the same problem at a larger size, and the Secure Enclave does not
hold one.

Ladulås's own channels are another matter, because Ladulås is both ends
of them. The peer channel's key exchange is already the hybrid
X25519MLKEM768, held by a test (§8), so what crosses it is not recorded
for a later break; its authentication is still the instances' ed25519 and
P-256 identity keys, which are classical in the same way and are the
next thing to move.

### The keys somebody else holds — **decision N**

Keys never move, so an instance's useful key set is its own keys plus the
ones its paired holders lend it. **The public halves of the lent ones are
written down**, in the store, beside the trust records: label, algorithm,
fingerprint, comment, which peer holds it, and when that peer last
confirmed it. Public material only, and there is nothing else that could
go in — a key reference is a fingerprint, an algorithm, a public key blob,
a comment and a label. A cached entry can therefore never imply a
signature, and it changes nothing about §16's rule that the holder runs
the whole approval decision.

Why write anything down at all: M4 learned a holder's keys by asking, and
kept the answer only in the live link. That is exactly right for a desktop
pair, where "unreachable" is a fault, and wrong for a phone, where it is
the normal state — a phone advertises no address, dials only when its app
is in the foreground, and is therefore out of reach nearly always. The
result was that a paired phone's keys were absent from every listing
except during the seconds somebody had the app open, which reads as a key
that has been lost rather than a screen that is off.

The rules that make it a cache rather than a second source of truth:

* **A successful refresh is authoritative and replaces everything
  remembered about that peer**, so a key the holder has stopped lending
  disappears at the next refresh rather than lingering.
* **A holder that could not be asked has said nothing**, which is not the
  same answer as an empty list, and leaves what is remembered alone.
* **Revoking a peer drops its keys** (§7).
* **Availability is shown, never implied.** Every surface says which keys
  can be used right now and, for the rest, when the holder was last there
   — "held by iphone, last seen 4 hours ago". The one exception is the
  agent socket, which advertises only what can sign (§4).
* **A key this instance holds itself is not borrowed at all.** The same key
  in two stores is something decision S does on purpose — a portable key
  handed to a phone, or accepted from one — and from the moment the copy is
  here, the copy is what everything uses: it leaves the remote key set, so
  the agent lists one identity rather than two and both sign paths resolve
  it locally without anybody being asked. The reason is stronger than
  "local is faster". A signature made on the holder is the holder's
  decision every single time, per key and per use, whereas one made here
  can be covered by a standing delegation (decision P) — so reaching for
  the holder's copy would throw away the one mechanism that lets a phone
  stay in a pocket, and would wake it to do what this machine can already
  do. The row stays in every listing, saying the key is held in both
  places and counted apart from the ones that need a holder, because
  "which machines have this key" is the question a listing answers and the
  one somebody asks after losing a device. **A disabled local copy stops
  being the answer**, and the holder's is borrowed again: what "held here"
  means is a key this instance can sign with, `KeyRefs` is what says so,
  and a key switched off here is not one — the fall back to the machine
  that will still use it is the useful reading of a key that is off on one
  of the two machines that have it.

**Which holder is asked when several have the key, and what happens when
that one cannot answer** — decision AT. The order is dialled before
collecting, which is structural rather than a guess about the far end: a
live link is a holder that can be asked now, while a phone has to be woken
and may open the app in an hour. Two holders on the same road are taken in
a stable order, and it is deliberately not a clever one, because the
recovery below is what carries the weight.

A holder is asked, and **a holder that reports rather than decides sends
the request to the next one**. There are two such reports and they are the
ones that cost nothing: a holder that cannot be reached, and a holder
whose engine answers `NO_APPROVER` because nothing was asked of anybody —
decision AC's distinction, one layer up from the fan-out it was written
for. Before this, a holder that was connected but sealed, or whose window
had been closed, failed the signature *as though somebody had refused it*,
while another machine holding the same key sat awake and was never asked.

**A denial, a policy refusal, a hard rule and a timeout settle it.** The
first three because a requester that asks on until somebody says yes is
shopping for an answer, and that is the one thing this must never do. The
timeout because somebody was asked and did not answer, which is a fact
about a person rather than about a machine — and because the budget the
next holder would need is the budget that just went. The two cases that do
fall through are both instant, which is what makes the rule affordable at
all: neither spends any part of an ssh login's ninety seconds (decision
AJ).

**Since decision BY (2026-12-14) every holder is asked at once, and the
order above decides nothing.** What stays is the rule about what settles
it: the first *decision*, approve or deny, settles it and the other
holders are cancelled, which takes their cards down; a denial is never
taken to another holder; unreachable and nobody-to-ask settle nothing
while another holder is still out. Asking in turn was what AT kept, and it
cost the case it was meant to handle well. A holder with nobody looking at
its screen does not report, it prompts, and a timeout is a decision — so a
commit waited out its whole budget at the first holder's empty desk while
the person sat at the second holder with the key and was never asked, and
the way out was to ssh into the first and answer in its terminal. A
standing promise on the second holder was unreachable the same way.

AT rejected racing for three reasons, and none survives BY. *It wakes a
phone for every request a desktop could have answered*: the person's
devices are all asked anyway now (below), and a request is one card and one
banner on a device however many machines pass it on. *It splits standing
promises across holders, so a promise covers half the traffic*: the
opposite is true of asking at once — the holder with the promise answers
from it instantly and that is the first decision, where in turn it was
reached only if the holder before it reported. *It can leave two valid
signatures over one payload*: it can, when two holders are approved at
the same moment; the borrower uses the first, discards the other, and the
holder's log shows a signature made and not used. **Do not go back to
asking in turn**: it puts the person's answer behind whichever machine
sorts first.

Nothing here asks whether a holder is unlocked or has somebody at it.
Those are facts this side cannot see, and having holders advertise them is
the idea decision AC turned down for the fan-out: the claim goes stale
between the heartbeat and the request, so the fallback is needed for the
gap either way, and once it exists the advertisement buys only a slightly
better first guess.

**A signature with no holder left to ask fails immediately**, saying which
machine has the key and when it was last reachable. There is no new budget
and no retry against a holder that has already reported: the link's state
is already known, so the answer arrives before anything has been asked of
anybody, and the reconnection backoff (§8) is what brings the holder back.
It is not a denial and does not read like one — nobody was asked — and it
is not handed to `ssh-keygen` either, because the private half is in
another machine's store and falling back could only bury the sentence
worth reading (§5).

### Encryption at rest (desktop)

A random data-encryption key (DEK) encrypts the store (SSH private keys,
identity key, trust records) — age with scrypt passphrase recipients
(§19). The DEK is wrapped by, in order of preference:

1. **a passphrase** (scrypt-derived KEK) — the primary interactive unlock
   on desktops, established at `ladulas init`, and the recovery path
   everywhere;
2. **the platform keychain** — Secret Service/keyring on Linux, macOS
   login keychain, Windows DPAPI/Credential Manager — as an explicit
   per-instance opt-down ("unlock at login"), and the pragmatic choice
   for headless boxes that have a keyring daemon.

Passphrase-primary is a decision (2026-08-09), not an accident of
implementation order. The keychain is *enough* for at-rest protection: a
stolen powered-off disk needs the login password, and full-disk
encryption usually covers that case twice over. What it does not resist,
on Linux and Windows, is the running session: the Secret Service has no
per-app ACL, so any process under the same uid can read every keyring
secret with one D-Bus call — silent DEK theft, keys exfiltrated forever.
Ladulås's main gate is the approval engine — every key *use* is prompted
or policied regardless of how the store was unlocked — so what the
cold-start passphrase defends is specifically **silent key theft**: it
turns "dump the keyring, walk away with the keys" into "beat the approval
UI per signature, or persist and keylog." It also decouples the store
from the strength of the login password, and it is what makes
seal-on-sleep (below) meaningful. Cost accepted: one passphrase per boot,
and the agent is dead after a reboot until someone unlocks. Enrolling the
keychain removes both the cost and the protection; that trade is the
user's to make, per instance.

Both wrappings can coexist (keychain for daily unlock, passphrase as
recovery). A headless keyless instance stores only its identity key and
trust records — still encrypted, still sealed at boot (§14 covers how it
gets unlocked).

In the implementation the ordering above is not a preference but a rule
about who writes what. `ladulas init` refuses without a passphrase and
never touches the keychain; enrolling is `ladulas keyring enrol`, which
copies the DEK into the keychain and is the only thing that ever puts it
there. Opening prefers the keychain, because an entry only exists on an
instance that asked for one. What "wipes the input" can honestly mean is
worth stating too: the passphrase travels as bytes rather than as a
string so that the buffer can be cleared once the KEK is derived, which
clears this process's copy and not the ones scrypt and age make
internally, nor a page that has already been swapped.

### Lock states (desktop and headless)

The daemon is always running; what varies is how much of the store is
live. Four states:

* **Uninitialised** — there is no store. The daemon starts anyway and
  serves anyway: the control socket answers `Status` and `Initialize`,
  and nothing else, because there is nothing to read and no identity key
  to sign anything with. `ladulas init` is a client of that RPC (§14),
  which is what makes the daemon the only process that ever creates a
  store as well as the only one that ever writes to it. Initialising
  leaves the instance unlocked and serving in the same process, so
  nothing is restarted. A daemon that refused to start here would be one
  that could not be asked what was wrong with it — and, under a unit with
  `Restart=on-failure`, one that spins until somebody notices.
* **Sealed** — the DEK is dropped, and the private material the store held is
  zeroed on the way down as far as it can be reached (`Vault.Wipe`, M5): the
  PEM-armoured keys, the identity key, any portable keys queued or waiting
  to be accepted, and the tunnel's node and pre-shared keys (decision AX).
  The keys programs parked in the agent go with it
  (decision AU): seal means the machine holds nothing usable, and a
  parked key surviving it would make that false. What zeroing cannot reach is stated where it is done — age
  keeps the DEK's scalar in an unexported field, a parsed signer holds its
  own copy, and tailcat copies the tunnel's `key.NodePrivate` into magicsock
  and wireguard-go, out of `Vault.Wipe`'s reach (the server is closed before
  the wipe, and its copies go to the collector with it) — so "the DEK is not in memory" is true of the recognisable copies
  and left to the collector for the rest, rather than an absolute. The boot
  state, unless the keychain is enrolled. Almost nothing works: the control
  socket serves
  `Status` and `Unlock` — and `AwaitState`, and `Observe` with its
  store-backed topics saying sealed (decision CE) — the agent socket lists no keys and declines to
  sign, and the peer listener is down — the identity key lives in the
  store, so a sealed instance cannot even authenticate the channel.
  Unsealing: the GUI passphrase dialog, `ladulas unlock` over the control
  socket, `systemd-ask-password` at service start (§14), or the keychain
  where enrolled.
* **Unlocked** — normal operation.
* **Locked** (soft lock) — the DEK stays in memory; what is suspended is
  **local approval authority**. The local GUI/console prompt leaves the
  eligible-approver set (§9), so every request that needs a decision goes
  to remote approvers — the phone — or waits. Grants and auto-approve
  policies still fire (with their passive notifications): they are the
  approver's prior promise, made while unlocked, same reasoning as
  approver-side grants (§19). Keys remain usable *when a remote approval
  arrives*, which is the point: §1's "desktop reached over SSH while away
  from it" must keep working while the screen is locked. Sealing on lock
  instead would recreate exactly the 1Password failure this project
  exists to fix. A parked key stays parked and its one convenience — the
  session that parked it signs unasked — is suspended with the prompts
  (decision AU): nobody is here, so a session nobody is sitting in is not
  one that should be spending it.

The states are two halves of an instance rather than a flag on one. The
sockets, the audit log and the lock state exist from the moment the
daemon starts; everything that needs the DEK — the engine that signs
decisions with the identity key, the trust records, the peer node — is
built by unsealing and destroyed by sealing, so "the DEK is not in
memory" is a fact about the process. Approvers register with the
instance rather than with an engine, so a front end that attached to a
sealed store is an approver the moment there is one — which is the
ordinary desktop start, since the window that draws the passphrase dialog
is the one that just attached (decision Z). Uninitialised is the
same halving one step earlier: the outer half is all there is, and
`Initialize` builds the inner half the way unsealing does, from a store
it has just made rather than from one it has just opened.

What a soft lock removes is precisely the handlers that draw on a screen
here: the desktop window and the terminal prompt. The window being in
another process changes nothing — the distinction the engine draws is
"answered by somebody who is here", not "answered in this process", so an
attached front end is `LocalPrompt` exactly as the in-process tray was
(decision Z). Handlers that are neither
that nor a paired peer — the session `ladulas pair` registers while it
runs — keep answering, because what authorizes those is possession of the
unix account rather than the state of the store (§14).

Default triggers (each configurable to `lock`, `seal`, or `off`):
system suspend soft-locks the store (logind `PrepareForSleep` on Linux);
a session lock (the graphical session's `LockedHint`) does nothing by
default since decision CA, which found a screen that locks itself every
ten minutes made it a chore; an idle timeout is available but off by
default; `ladulas lock [--seal]` always
works. Choosing `seal` for suspend takes a logind inhibitor so the seal
runs *before* the machine sleeps — the hardening against cold-boot/DMA
attacks on a stolen suspended laptop, at the cost of a passphrase on
every wake and no remote signing while asleep-then-locked. What the
inhibitor buys is only as good as what the seal removes, which is why the
seal zeroes the recognisable key material rather than only dropping its
references (M5); the residue it cannot reach is age's own scalar, the
parsed signers and tailcat's copies of the tunnel node keys (decision AX),
left to the collector. Unlocking from
soft lock re-prompts for the passphrase (keychain-enrolled instances
re-unlock via the keychain — there the lock is a deliberateness gate, not
a cryptographic one). All transitions are audited, which is why the log
outlives the store rather than living inside it.

Unlocking the session does not unlock the store: the store passphrase is
a separate thing to know, and a screen that has been unlocked is not
evidence that it was.

### Mobile secure storage and unlock

The keys themselves live in Keystore/Secure Enclave (non-exportable), so
there is no DEK-wrapped key store to protect — remaining state (identity
key handle, trust records, audit log) is
encrypted with a Keystore-resident key (EncryptedSharedPreferences-
equivalent / iOS Keychain with `WhenUnlockedThisDeviceOnly`).

App unlock is the 1Password model: opening the app (and returning to it
after a background timeout) requires biometrics — the store key is
gated by user authentication (`BiometricPrompt.CryptoObject` /
`kSecAccessControlBiometryCurrentSet`) — with the store passphrase as the
fallback when biometrics fail or enrollment changes invalidate the
hardware key, and with that passphrase unlock re-enrolling the keychain so
biometrics come back (below). This is UI/state gating; the SSH keys are separately
biometric-gated **per use** (§10 above), and that per-signature prompt is
unaffected by app-unlock state.

What M6 found is that none of it needed a mechanism of its own. A phone's
store is the same age-encrypted document a desktop's is, wrapped the same
two ways: a scrypt passphrase, and the platform keychain. The difference
is entirely in the access control the keychain item carries —
`WhenUnlockedThisDeviceOnly` plus `.biometryCurrentSet` — which makes
*reading* it the Face ID prompt, makes a re-enrolled face invalidate it,
and makes a restored backup arrive without it. So "unlock with Face ID"
is an unlock with no passphrase, "unlock with the passphrase" is an
unlock with one, and the fallback §10 asks for is what happens when the
first fails. Note that this is the opposite trade from decision I on the
desktop: there the keychain is same-uid-readable by anything in the
session and enrolling gives protection up, here the item is bound to this
app, this device and the current biometric set, so enrolling is what
creates the gate.

**A passphrase unlock re-enrols the keychain**, and that is the half of
the fallback that was described above and not built. `.biometryCurrentSet`
invalidates the item on any change to the enrolled biometrics — an
alternate appearance added, a face re-enrolled, some restores — and that
invalidation is the property worth having and is kept. What was missing is
that nothing ever wrote a new item afterwards, so the first biometric
change turned Face ID off permanently and left the passphrase as the only
way in for the life of the install. Now every unlock that used the
passphrase writes the data encryption key back under a fresh access
control, on both the sealed path and the soft-lock one. The passphrase is
what authorizes it: it is the credential that proves the person unlocking
may hand the key back to the platform. A failure to write it — a device
with no biometrics enrolled at all cannot be given an item like this — is
logged and nothing else, because the store is open, which is what was
asked for.

This is deliberately the opposite of the desktop's rule again. There
enrolling is a deliberate act with a command of its own (decision I), and
nothing re-enrols by itself; here the enrolled state is the intended one,
and `Create` already writes the item without being asked.

**And the name the item is filed under is a constant, since 2026-08-14.**
It used to be derived from the store's directory, which is right on a
desktop — several stores on one machine are told apart by where they are,
and that is somewhere they stay — and wrong on a phone, where the store
lives inside the app's data container and that path carries a UUID Apple
declines to promise is stable across launches and updates. The name was
recomputed from it on every launch, so when the path moved the write and
the read stopped agreeing: the store files moved with the container and
were found, the keychain lookup missed, `errSecItemNotFound` was reported
as "there is no entry", and the gate fell through to the passphrase
**without so much as a Face ID prompt**. The passphrase unlock then
re-enrolled under the new path and biometrics worked again — until the
next move. What that looks like from the outside is an app that always
wants the passphrase after an update, and it hid behind the fact that
falling through quietly is the correct behaviour when there really is no
entry.

`keystore.Options.KeyringName` is the fix, and the mobile core passes a
fixed value for it. **Never derive this name from a path on a platform
that does not promise its paths.** Nothing needs to be in it to tell
stores apart: the shell's keychain item is already scoped to the app by
its service attribute, and a phone has one store. The desktop passes
nothing and keeps the path-derived name, which is the behaviour decision I
describes and is not a bug there.

Two consequences. An install from before the fix has its key under the old
path-derived name, so it wants the passphrase once and then re-enrols
under the constant and stays fixed — the one-time cost of the rename, paid
by the mechanism that was already there for a re-enrolled face. And
enrolling under an explicit name deletes any entry under the path-derived
one, because that is a copy of the store key nothing will ever read again;
best effort by nature, since an entry left under a path the store has
already moved away from cannot be named at all from where it now is.

**The lesson is the general one and worth keeping.** A credential and the
thing it opens have to agree on a name, and a name assembled from the
environment is a name that can be assembled differently next time. It is
also why this had no test for so long: behaviour cannot see it — sealing
and unlocking passes either way, because a directory does not move inside
one test run. The test asserts on the name.

**And the probe does not look at the protected item at all.** It reads a
second keychain item written beside the store key — a marker holding no
secret and carrying no access control — and that indirection is the whole
design: **this probe must be incapable of raising a prompt, not merely
unlikely to.** Two builds shipped getting that wrong in opposite
directions, both by asking the platform to look carefully at a protected
item:

* `kSecUseAuthenticationUISkip` does not mean "look without
  authenticating". It means *omit from the results any item that would
  require authentication*, which is this item and only this item — so the
  probe answered "there is nothing here" about a perfectly good entry, on
  every launch, and the gate went to the passphrase without ever trying a
  face.
* Asking for the item's attributes instead raised the sheet. Since the lock
  state is part of the instance view the app re-reads every few seconds,
  that was a biometric prompt twenty times a minute and a Dynamic Island
  that never stopped moving.

A marker has no such subtlety to get wrong: there is nothing protected to
authenticate against, so there is nothing to suppress. It carries exactly
the contract the probe always claimed — "there is something to try" and not
"it will work" — because an item invalidated by a re-enrolled face leaves
the marker behind and fails on the first read, which is what the passphrase
is for. The two are written and deleted together, and a marker that will
not write takes the store key back out with it: a key with no marker is a
biometric unlock nothing offers, and a marker with no key is a Face ID
button that cannot work. **An install from before the marker existed wants
its passphrase once more**, and the re-enrolment writes both.

**And the answer is only asked for when it can be used.** It is wanted so
that a *gate* can decide what to offer, and an unlocked store has no gate —
`LockView.KeyringEnrolled` is documented as meaningful only when the state
is not "unlocked", and the phone leaves it alone otherwise. That is the
other half of what made the prompt-per-poll so visible: the question was
being asked continuously in the one state where nothing reads the answer.
**A cheap probe is not a reason to ask a question whose answer cannot be
used** — and this one was on a timer, which is where "cheap" stopped being
true the moment the implementation changed underneath it.

**A typed passphrase is checked, and is not something the keychain gets to
answer instead of.**
Unwrapping tried the keychain first whatever the caller was holding, and
returned as soon as it answered. On an instance whose entry works — which
after one passphrase unlock is every phone — that meant the store was
already open before anything looked at what had been typed, so **the gate
accepted any passphrase at all.** Hugo found it by entering nonsense.

What was and was not at stake, stated precisely, because the difference
matters for how alarmed to be. Nothing opened that should not have: the
credential that actually did the unwrapping was the keychain entry, whose
read is the Face ID prompt, so getting in still took a face or the right
passphrase and never neither. There was no path from "no credential" to
"open". What was broken is a different thing and not a smaller one — **a
gate that asks a question and ignores the answer is lying about what is
guarding the store**, and on the surface whose entire job is to be
trustworthy about that. A person who mistypes their passphrase and is let
in learns that the passphrase does not matter, and they are right to
conclude it, and they are wrong about the store.

The cause was a lost distinction. "Here is a passphrase, check it" and
"here is permission to ask for one if you need it" both arrived as a
`PassphraseFunc`, so by the time the store had them they were the same
thing, and the keychain-first order — correct for the second — was applied
to the first. `Options.GivenPassphrase` carries the credential and
`Options.Passphrase` stays the prompt: given one, the keychain is not
consulted at all and a wrong passphrase is `ErrWrongPassphrase` even when a
face would have opened it a moment earlier. The daemon's startup keeps
reaching for the keychain first, which is decision I and is what enrolling
bought; a test asserts it never prompts on an enrolled machine, because
"fix" the ordering there and unlock-at-login is gone.

**The two never collapse back into one type.** A credential and permission
to ask for one are not the same value, and any future field that means "the
user supplied this" must be visibly not the field that means "you may
prompt".

**And the gate asks rather than asserting.** Whether there is a
biometric unlock to offer is a question for the keychain, answered with a
probe that skips authentication rather than a read — a read is the Face ID
sheet, and the gate asks every time it draws. What a probe can honestly
say is that there is an item to try, not that the item still works; an
invalidated one may well still be sitting there and fail on the first
read, which is what the passphrase and the re-enrolment behind it are for.
A gate that claimed Face ID was available when the item had gone is how
somebody concludes that Face ID is broken rather than that it needs
setting up again.

**Both gates obey that, since 2026-08-14.** It was written here as a rule
and only the webview panel followed it; the native screen the phone
actually unlocks on (§12, decision R) asserted instead. It opened with a
prominent "Unlock with Face ID" while `onAppear` fired the same unlock the
button did, so the daily way in was a sheet that came up on its own and
the button under it was a control that had already been pressed — and on
an install with nothing enrolled it was a button that could only ever
fail. **A standing biometric button does not come back.** What the screen
needs is not a way to start Face ID, which arriving already does, but a
way *back* after a sheet is dismissed, since without one the only retry
is killing the app. That is a different control with a different label,
and it appears only once an attempt has been answered.
`Core.BiometricsEnrolled` is the probe, exported for this and reaching the
same `keystore.Enrolled` the panel's `keyringEnrolled` does.

**What a gate says when it does not open, and where the chain went.**
Every failure on the unlock path is logged whole and answered with one
sentence, which the surface shows verbatim rather than prefixing. What
this replaced is worth keeping written down, because each of these was on
a lock screen: a mistyped passphrase said "could not unlock: decrypt
wrapped key: no identity matched any of the recipients", and a dismissed
Face ID sheet said "could not unlock: keychain unavailable: read the
keychain: read the keychain: read the store key: OSStatus -128" — four
layers of internals, one of them printed twice, to report that somebody
had tapped Cancel. `keystore.ErrWrongPassphrase` is the sentinel that was
missing under the first, and the mobile core's unlock error is where the
translation happens. **A gate does not concatenate.** The person reading
it is trying to get in, not debugging the store, and the layers belong in
the log where the two readers are not the same person.

The split with the shell is the interesting half. Two states Go cannot
tell apart need different words and different buttons — a Face ID sheet
somebody dismissed and a face the platform refused — because the
difference is not in the error, it is in the `OSStatus` the shell is
holding and an error crosses the gomobile boundary as a string. So the
keychain implementation classifies its own reads and the gate reads the
classification, rather than either side parsing sentences back out of the
other. A dismissed sheet is then not worded as a failure at all, and does
not turn the screen red: it is a person deciding not to just now.

The private halves are the part that is genuinely different. A phone's
store document holds no key material at all: the identity key and every
SSH key are handles the Secure Enclave knows them by, and the public
halves. A signature is a call into the platform, which is where the
per-use prompt happens, and Go finds out only whether one came back — a
dismissed prompt is an ordinary refusal.

The one piece of "remaining state" that is not sealed with the data
encryption key is the audit log, on both platforms and for the same
reason: locking is a transition worth recording, and a log that went away
with the key could not record it. On iOS what protects it is the app
container — a file no other app can read, encrypted at rest by Data
Protection — rather than the store's own key.

### Portable keys — **decision S**

The paragraph above says a phone's store holds no key material, and that
stops being true here. **A portable key is a key whose private half is in
the store**: generated there, or imported from an OpenSSH private key
somebody pasted in, protected by the same age encryption as everything
else around it and by nothing else. Every instance can hold them; on a
desktop it is the only kind there is, and on a phone it sits beside the
enclave keys rather than replacing them.

Why a phone should have them at all, given that the enclave is right
there. Three keys cannot be enclave keys, and they are ordinary: one that
already exists — a 1Password export, a key some far end has been told
about and will not be told about again (§15); one that has to outlive the
device, because a key only this phone can use dies with the phone and
`ecdsa-sha2-nistp256` in a broken screen is an afternoon of rotation; and
one somebody wants on both the laptop and the phone on purpose. The
enclave's promise is exactly that its keys cannot do any of that. So the
choice is not between a strong key and a weak one, it is between a
portable key held here and the same key held in a password manager, and
this is the project that exists because of where the second one leads.

Nothing in the store had to change to hold them. `Vault` already decides
per key rather than per instance: a key with a handle is a call into the
platform, and a key without one is bytes it parses, in the same function
(§18). A portable key on a phone is a key with no handle, so listing,
signing, removing, lending to a peer over `RemoteSign` and the agent's
view of it are all the code the desktop has been running since M1. The
mobile-only part is the two ends: a way to make one, and the gate below.

**The per-use gate is LocalAuthentication, and it is an app's promise
rather than the enclave's.** §10 says mobile signing keys prompt per use,
and that must not quietly stop being true for the keys that need it most.
An enclave key gets the prompt for free because the signature happens
behind it; a portable key's bytes are already in the process, so the
prompt is something Ladulås chooses to ask for and could choose not to.
It is asked anyway, before every portable-key signature, because the
alternative is a phone whose keys behave differently depending on a
property the person holding it cannot see. The honest statement of what
it buys: someone who has the unlocked phone in their hands cannot sign
with it without a face, and someone who has the app's memory has the key
and was never going to be stopped by a prompt. It goes through a seam of
its own — the core calls out to the shell the way it calls out to the
enclave — because the decision is the platform's to draw and the reason
string is worth choosing per signature.

**Handing one over is a transfer, and the design treats it as the most
dangerous thing in the system.** The private half travels inside the
existing pinned-TLS peer channel, which has both ends authenticated by
their identity keys and no store-and-forward hop in it — the same channel
that already carries a signature about to be made. Sealing it a second
time to the recipient's identity key was considered and rejected as
defence against nothing that exists in the topology; if store-and-forward
ever appears, that is when the envelope earns itself.

(The premise is restated, 2026-10-14. It said the channel "is direct, has
no relay in it", and with the tunnel upgrade (decision AX) an upgraded pair
may be carried by a DERP relay. The conclusion stands, because what DERP
relays is WireGuard packets carrying the pinned TLS: it sees ciphertext it
cannot open, holds nothing past delivery, and is a packet relay rather
than store-and-forward. A relay that kept messages for a recipient that is
not there — the thing the envelope would earn itself against — is still
nothing that exists. §16's "A portable key in transit" rests on the same
sentence.) Four rules around it, each answering a way this could go wrong
quietly:

* **The sender re-enters the store passphrase**, immediately before the
  send. The store is already open, so this unlocks nothing — it is a
  deliberateness gate and is meant to be, the same credential that
  authorizes handing the key back to the platform on a passphrase unlock
  (above). Face ID is not offered here; the point is the pause.
* **The recipient accepts explicitly.** An arriving key waits as a pending
  item and does not enter the store until somebody at that end says yes,
  because key material appearing unasked in a store is precisely the
  surprise the rest of this design refuses to allow, and because a paired
  peer may well be a machine nobody is sitting at. Saying yes is
  `ladulas keys accept`, and — since 2026-08-19 — the Keys screen of the
  desktop window, where the offer is a count on the sidebar, a row above
  the keys and a sheet with the fingerprint to compare in it (decision AF).
  It was the command line alone for a milestone, on the one surface whose
  premise is that somebody is sitting in front of it: the desktop could be
  *sent* a key and had nowhere to answer, which reads from the outside as a
  send that did nothing.
* **Both ends audit it**, with the peer, the label, the fingerprint and
  the time — the sender at the send and the recipient at the acceptance.
* **The sender keeps the key and writes down where it went.** A transfer
  is a copy: a move that half-failed would be the worst outcome on offer,
  and after this the key exists in two places whatever the sender thinks,
  so the store says so on the key.

What cannot be built is the undo. A sent key is sent; the only remedy is
rotation at the far ends, which is the same remedy as for a leaked key,
because that is what it now is. The UI says this in as many words at the
moment of sending rather than in a document nobody has open.

### Parked keys — **decision AU**

A third class of key beside portable and hardware, added 2026-09-29: a
**parked** key is one a program put in the agent through the protocol's
own `Add` — `ssh-add`, or Teleport's `tsh` pushing the certificate it
just minted — and it is a credential Ladulås is *holding*, not a key it
*manages*. Everything below follows from taking that distinction
seriously rather than blurring it.

**The problem, as it arrives.** `tsh kube login prod` fails with `failed
to add one or more keys to the agent`, and so does `tsh version`, because
the login path runs first. `tsh` defaults to `--add-keys-to-agent=auto`:
when `SSH_AUTH_SOCK` names an agent it parks its short-lived user
certificate there on every login, and an agent that refuses `Add` is
fatal for the whole command. The refusal was right about managed keys
and wrong about the box — a policy about key management applied to
something that is not key management. Three things made it worse than
one broken tool. The wire cannot explain itself: `SSH_AGENT_FAILURE` is
a bare byte, so the reason reached the journal and nobody. The
workaround was per-tool and unbounded: `TELEPORT_ADD_KEYS_TO_AGENT=no`
fixes `tsh`, does nothing for the next tool, which is found the same
way, and costs the tool a capability — that certificate can no longer be
agent-forwarded. And it was the one thing that stopped Ladulås being the
only agent on a box.

**They live in memory, not in the store.** A parked key is in the
daemon's heap and written nowhere, and is gone on a daemon restart
exactly as an `ssh-agent`'s keys are — which is the semantics every tool
that calls `Add` was written against, so honouring it surprises nobody.
The store is the wrong home for three reasons: it is the thing that is
encrypted, unlocked and backed up, and none of those promises make sense
for material with a twelve-hour life a far end will reissue on demand;
writing it there would make Ladulås responsible for key material it
never saw created and cannot vouch for; and the store is where
`handed_to` lives, the record that exists because a transfer cannot be
undone, which is not a record any of this should be able to write.
Sealing wipes them, because seal means the machine holds nothing usable.
A soft lock keeps them and suspends the one convenience below, the way
it suspends local approval authority. The consequence, plainly: after a
`ladulasd` restart `tsh` logs in again, which is what happens with
`ssh-agent` today and is better than Ladulås quietly accumulating expired
certificates across reboots.

**Constraints are honoured, including the one that is a gift.**
`SSH_AGENT_CONSTRAIN_LIFETIME` sets an expiry and the key is dropped when
it passes; so does the certificate a key was parked with, since a
certificate past its `ValidBefore` signs nothing anybody will accept, and
the earlier of the two wins. A key parked with neither lives until
restart or seal. `SSH_AGENT_CONSTRAIN_CONFIRM` — `ssh-add -c` — asks the
agent to confirm each use, and Ladulås is a machine for confirming each
use: such a key gets the full approval prompt for every session, the
parking one included. It is the one case in the design where a
third-party tool asks for exactly what this project does and used to be
told no.

**Signing with a parked key does not prompt the session that parked it,
and this is the honest part.** The default is auto-approve for the
session that added the key (decision U's session, named the way every
prompt names it) and a prompt for any other. Asking the adding session
for permission to use a key it handed over ten seconds ago is theatre:
it has the private bytes and can sign without touching the agent, so a
prompt there defends against nothing and trains the operator to approve
reflexively, which is a real cost to every prompt that matters. What the
rule buys, stated as narrowly as it deserves: the agent socket is
reachable by everything running as this uid, so a *different* session
asking to sign with a key `tsh` parked is exactly the case the agent
exists for, and that one prompts. It defends against other processes on
the box, not against the process that added the key. It is a policy
decision in the engine rather than a hard rule, so that a deny rule
still wins and the hard rule about forwarded agents still applies; two
processes with no session — a platform that reports none — are never the
same session, because unknown matching unknown would fire for
everything. `ssh-add -c` tightens it from the other side. The prompt a
parked key raises says who parked it and warns that a program put the
key there, because a parked key is not as trustworthy as a managed one
and the surfaces must never suggest it is: Ladulås did not watch the
bytes being made, has no idea whether they exist elsewhere, and cannot
stop the adding session re-adding them a second after they are
forgotten.

**They are never shareable, and that is not a setting.** A parked key is
not in the store, so it is not among the keys a peer is offered, not
something `RemoteSign` resolves and not something `SendKey` finds — by
construction rather than by a check, and `SendKey` says so by class when
asked, pointing at promotion. `handed_to` stays empty forever, for the
reason it does on a hardware key. Decision S calls a transfer the most
dangerous thing in the system and spends four rules on making it
deliberate; doing that with material a program put into the daemon
without the operator ever seeing it is indefensible, and no confirmation
dialog fixes it. This is also what bounds the blast radius of accepting
`Add` at all: a hostile local process can put a key in front of the
operator, and cannot get it any further than this machine. The set is
capped, at sixty-four, because a hostile process can call `Add` in a
loop and the session column makes a flood legible without making it
bounded; the sixty-fifth is refused and logged.

**`Remove` and `RemoveAll` work, with one wart.** `ssh-add -d` drops a
parked key by blob and refuses a managed one; `ssh-add -D` drops every
parked key and leaves the managed ones standing. `RemoveAll` returning
success while managed keys remain is a lie the wire forces: there is no
partial-success byte, refusing would break the cleanup path that made
accepting `Add` worth it, and actually dropping managed keys would make
`ssh-add -D` a way to wipe a store. So it succeeds, the log records what
was left alone, and this paragraph is where that is written down. A key
the store already holds, added again, is a success that parks nothing:
the agent has it, and a second copy would list it twice.

**The operator's side.** `ladulas keys list` grows a second section
rather than a column, "keys added through the agent", because mixing
parked keys into the managed list would make the list lie about what
Ladulås holds, which is the one question listing exists to answer. Its
"added by" column is the session walk decision U computes for a prompt,
`tsh ← zsh ← kitty`, and it is what makes the section worth building on
its own: `ssh-add -l` says a key is in the agent and nothing about how it
got there, on any agent that has ever existed. Two verbs: `keys forget`
drops one, a separate word from `keys remove` on purpose since `remove`
deletes an unrecoverable private key out of the store and `forget` drops
a cached credential a tool will re-add, and the same word for both would
put an irreversible action and a trivial one behind one muscle memory;
`keys promote` is below. `keys list --local` is the section alone, for
scripting the two. `status` and `doctor` each gain a line when parked
keys are present, which is the direct answer to what the agent's own
refusal comment used to complain of — that `doctor` could not see a
mutation was ever attempted. The desktop's Keys screen draws the same
section under the managed keys, titled the way the CLI titles it, each
row with the label, the adding session, the expiry and a one-press
*Forget*; the fingerprint and the constraints are behind the (i)
decision W established for exactly this. No sidebar count: the offers
count is there because an offer needs an answer (decision AF), and a
parked key needs nothing, so a badge would be a notification for a thing
that is working correctly. `ladulas tui` gets nothing; it is an approver
and a client (decision AK) and has never managed keys.

**Audit.** A new `AUDIT_EVENT_KEY_LOCAL` covers added, expired,
forgotten and promoted, with the process and its session, the
fingerprint and the constraints. `AUDIT_EVENT_KEY_TRANSFER` is not
reused: a transfer is a key moving between machines under decision S's
rules, and calling this the same event would put the one class of key
that never travels into the log line that means travel.

**Promotion.** `ladulas keys promote <key> --label <name>` takes a parked
key out of the volatile set and writes it into the store as a portable
key with a fourth origin, `KEY_ORIGIN_ADOPTED` — a fourth rather than
`IMPORTED`, on decision S's own reasoning that where a key came from is
the first thing anybody asks about a key they did not make, and this is
the only origin where the answer is "a program put it there and you
decided to keep it". Two constraints. Any certificate is dropped, and the
verb says so: `tsh` parks a key *with* an SSH certificate, the CA's
statement about it with its own expiry and its own renewal path, neither
of which the store can touch, so adopting the cert would produce a stored
key that stops working on a schedule nothing here controls; the private
half is what is adopted, and if the certificate was the point, promotion
was the wrong verb. And the store passphrase is re-entered, as it is
before a transfer, for the same reason: the store is open, so it unlocks
nothing and exists to make the operator stop. This one is arguable —
promotion is reversible in a way a transfer is not, `keys remove` undoes
it completely — and the gate stays anyway, because what it really
protects is the invariant that nothing enters the store without a
passphrase, and an exception to that is worth more than the friction it
saves. Promotion stays a CLI verb: it is rare and consequential, and the
window has nowhere honest to ask for a passphrase twice in one screen.

**Rejected.** *Proxying unknown keys to a second agent*, which §4 used
to float as ssh-tpm-agent's pattern for coexistence during migration. It
solves the error and nothing else: the keys become invisible to every
Ladulås surface, so the operator is back to `ssh-add -l` against an
agent they cannot see the shape of; there are two agents with two
lifetimes and two unlock states to reason about; and `Add` would have to
be forwarded blind, putting material somewhere Ladulås cannot describe,
audit or stop from being forwarded onward. A smaller change that gives
up the entire point of having one agent. *Keeping the refusal and
documenting the workarounds* — the status quo, with a real argument:
the refusal is a clean invariant, and every tool that trips it is doing
something the design disapproves of. It fails on cost. The list of
tools is unbounded, each is discovered by a failure that names nothing,
each fix removes a capability from the tool, and it concedes that
Ladulås cannot be the only agent on a working developer machine, which
is a large thing to concede to save this much work. *Accepting `Add`
and storing the keys normally* — rejected above: it makes Ladulås
responsible for material it never saw created and puts twelve-hour
credentials in a backed-up encrypted store.

**What this does not buy** is trust. Approval on a parked key is a
control over *other* processes on this box and nothing more. What it
does buy is worth having anyway: the box has one agent, the failure mode
stops being a cryptic hard error in the middle of unrelated work, and —
the part that is genuinely new rather than merely unbroken — the
operator can see what their tools have parked in their agent, who put it
there and when it goes away. No agent has ever shown them that.

Still open: whether a parked key should be offered in the identity list
by default, or only signed with when named. Decision T's per-key setting
exists and the default for this class is not obvious — `tsh` wants its
certificate offered, `ssh-add -c` suggests somebody wanting the opposite
— so for now every parked key is advertised. And whether `ladulas-sign`
should refuse a parked key outright: signing a git commit with a
Teleport certificate is not a thing anybody means to do, and today
nothing stops it beyond the prompt.

### The audit log and the tool rules in SQLite — **decision BP** (2026-12-11)

Two things the daemon kept as files beside the store moved into SQLite
databases, and the secrets did not. **They are two files, not one**,
because they are protected differently and a shared file would have to
take the weaker of the two protections: the audit log has to be readable
while the store is sealed, and the tool rules are not needed then.

**The audit log is `audit.db`**, in the data directory where
`audit.jsonl` was, written by `internal/auditdb` and nothing else. One row
per `AuditEntry`: the entry itself as a protobuf blob, and beside it the
columns the Activity page and the CLI look things up by — when, the event,
the request's kind, the request id, the requesting peer, the outcome. The
blob is the record; the columns are an index derived from it. It is not
encrypted, for the reason audit.jsonl was not (above): sealing is a
transition worth recording. WAL, one writer, `synchronous(FULL)` because
the JSONL file synced every line and an entry the engine has been told is
written must not be taken back by a power cut. The CLI (`ladulas
audit`) and the desktop application open it read-only, beside the daemon
writing it and without one; the window's poll asks for the newest
sequence number and rereads only when it moved.

**The rows are hash-chained.** Each carries the previous row's hash, and
its own is SHA-256 over a label, that hash and the entry's stored bytes.
§19 deferred this in 2026-08 as "an added field rather than a new format";
rewriting the format anyway made it free. What it proves is bounded and
said so: an entry changed or removed in the middle breaks the chain at
that row (`ladulas audit --verify` walks it, exit status 1 on a
break), but rows cut off the end, or a file rebuilt from scratch, verify.
The approver's signature over each decision remains the part that cannot
be forged without the identity key.

**`pkg/approval` writes through an interface** (`approval.AuditStore`),
and the SQLite store is `internal/auditdb`. SQLite does build for the
phones — `pkg/replica` uses `modernc.org/sqlite` — but a phone linking the
engine has no use for a database engine under a log it may keep some other
way, and `internal/phonebuild` checks that `pkg/approval` links none.
`approval.OpenAuditLog` still writes the JSONL file, for whatever wants a
log with no database under it.

**What was there, and how it moves.** Until this decision the log was
`audit.jsonl`: one protojson line per entry, appended and synced, read
backwards from the end by the window because a log that keeps commit diffs
reaches hundreds of megabytes. The daemon imports it at its next start,
oldest first and ahead of anything the database already holds, in one
transaction that also records the import inside the database, and then
renames it `audit.jsonl.imported`; a crash between the commit and the
rename finds the record and only renames. A line that does not parse
leaves the database as it was and the file where it is, logged, to be
tried again at the next start: the daemon does not refuse to come up over
its history, and the history does not get a hole in it. Retention is none,
as before; a setting can come when a file grows enough to need one.

**The tool rules are `rules.db`**, in the data directory beside the store,
written by `internal/toolrules` and nothing else. One row per rule — id,
position, the match as JSON, class or effect, reason, expiry — and the
read-only setting as a row of its own, **each carrying an HMAC** under a
key derived from the store's data key with HKDF-SHA256 and the label
`ladulas tool rules v1` (`Vault.DerivedKey`, which hands out a key for one
label and never the data key). The MAC is over the row's columns,
length-prefixed, so that `sqlite3` shows a person what is there and what is
signed is exactly what is shown. **A third signed row lists the rules in
force**, in order, with each one's MAC, and the setting's: a per-row MAC
says ladulasd wrote a row once, and only the list says it is still meant
to be there. Without it, deleting a deny row, or putting back an allow row
a person had deleted, would verify.

The key exists only while the store is unsealed, so **the rules are loaded
at the unlock and again after each write, and a sealed instance has none**
— nor an engine to ask them, so there is no path on which an unverified
rule is evaluated. The file itself outlives the seal, as `tools.json` did.
A row that does not verify is not a rule: it is reported (`ladulas
doctor`, `ladulas rules ls`, `problems` on `ToolRulesResponse`) and never
evaluated, and **an unverifiable row whose effect says deny makes every
evaluation deny**, as a glob that does not compile does — what it would
have refused cannot be told. A row that verifies but that the list does not
name (put back), and a rule the list names that is not there (removed),
are reported too. **While anything is reported, no rule allows anything**:
deny rules that verify still deny, and every request a rule or read-only
auto-approval would have answered yes goes to a person, with the card
saying why (`ToolVerdict.Withheld`). That is a stronger reading of "skipped
and reported" than a per-row check alone gives, and it is deliberate: a
person writing a rule can be given a request to answer, and cannot be
given back a deny rule nobody can see any more. A write starts from the
rules in force rather than from the rows, so it does not adopt a row the
load did not believe; `ladulas rules rm <id>` deletes one, and the next
write re-signs the list. A rule removed outside ladulasd stops being
reported at the next write, which is accepted: the report is there to be
read before then.

Each problem names the row that clears it (`ToolRulesResponse.problem_rows`)
or none, when no row stands for it — a rule removed, a list or a setting
that does not verify. The desktop's Rules page draws them in a banner over
the rules, with Remove on each row (`DeleteToolRule`, which deletes a row
whether or not it verifies) and, for the rest, **Sign the rules as they
stand** (`SignToolRules`), which is the "next write" made on purpose rather
than by toggling something unrelated; the sidebar marks Rules quietly while
any are reported. The terminal's rule editor lists them over the rules with
the `ladulas rules rm` that clears each. Signing is not a decision either,
for the reason below, and it adopts only the rules already in force: a row
the load did not believe stays reported until it is removed.

Rule writes are not decided requests — from a card, the TUI, `ladulas
rules set` or `ladulas rules import` alike. The MAC is about the file, not
the socket: a process that reaches the socket passes the uid check every
call there rests on (§14), and the rows protect the rules from what can
write the file and not the socket — a restored backup, a sync tool, an
editor, a script. **Hand editing went** with this (decision BC has the
history): `ladulas rules export` writes the rules as the JSON `tools.json`
was, and `ladulas rules import <file>` puts such a document in force, in
place of every rule or with `--merge` beside them, in one transaction. The
first unlock imports `tools.json`, believing it as the rules that were in
force, and renames it `tools.json.imported`; one that does not parse is
left where it is, logged, and tried again at the next unlock. The signing
policy, `policy.json`, is untouched by any of this.

**Strict secrets.** A `local://` secret can be marked strict, or a folder of
them (`prod/`, covering everything below it at any depth). A secret
resolution whose references include a strict one is never answered by an
allow rule or read-only auto-approval: a person decides it, every time, and
the card says "Strict: a rule cannot answer this" with the references.
Deny rules still answer, since refusing needs nobody. The marks are in the
store document beside the secrets (`strict_folders`, `strict_names`), sealed
with them, and a mark outlives the secret it names, so a secret deleted and
stored again is strict again. The engine learns of it through the tool
rules' verdict (`Withheld`, as for rules that are not intact); the card
learns of it from `SecretResolutionRequest.strict_refs`, which the daemon
fills from its own marks on the way in — overwriting whatever a caller of
`RequestDecision` sent — because every surface renders the card from the
request and an engine-side warning does not cross the socket.
`App.StrictReferences` is the one check, and it covers what else hands
configured secrets over (decision BQ): a command run or an MCP session
opening carries the references of its entry in `ToolUseRequest.secrets` and
`secret_headers`, which the daemon fills from its own configuration, and the
rules read them (`Request.Handed`, kept out of matching) so that a strict one
among them withholds the rule as it does for a resolution. Their cards mark
which are strict from `ToolUseRequest.strict_refs`, filled and overwritten
the same way; until step 5 of the work a `ToolUseRequest` had no
`strict_refs`, so a run's card listed a strict secret without saying so
while the rule was already being withheld.

**Tightening is immediate and loosening is decided.** `SetSecretStrict`
with `strict` marks at once; without it, it puts a
`REQUEST_KIND_STRICT_LIFT` request to a person and waits — no rule, grant
or away mode answers one, as with a git hold (decision BJ) or a rule
protection (decision BM) — and lifts the mark only on an approval. The card
names the mark, the secrets it covers today and any mark that will still
cover some of them. Without that asymmetry a mark would stop nothing that
can reach the control socket, which is every process running as the user,
the same ones that can write a rule. `ladulas secrets strict` is the CLI;
the calls are on the socket only.

**Strict Vault paths** (decision BP, step 5). A `vault://` path can be
strict too: a folder (`vault://secret/prod/`, everything below it) or a
whole path, **scoped to the Vault address** it was set for, since the same
path at two Vault servers is two secrets. A mark is spelled with its mount
and without a field; the reference it is matched against is normalised the
same way — braces, the scheme and the field (`#field`, or the resolver's
`.field`) gone, doubled slashes collapsed — and so is the address (scheme
and host lower case, no default port, no trailing slash). Ladulås cannot
list Vault — no token here may, by design — so what it can offer to mark
is **what it has seen**: every successful resolution of a `vault://`
reference by ladulasd, an env file's or a published tool's, and every path
an `Env.Pull` reads into the cache, records the
address and the path in the store document (`seen_vault_paths`, beside
`strict_vault_marks`), deduplicated, with a last-seen time moved on at most
hourly so that a busy resolver does not rewrite the store on every read,
and capped at 2000 with the longest unread going first. Both are sealed: a
list of paths says where the valuable secrets are. A mark does not need
the path to have been seen; it covers paths read for the first time
tomorrow.

**The address a reference is matched at is the one the resolution uses**:
the asking program's `VAULT_ADDR`, else the profile's, else the
configuration's default, which the daemon puts on the request as
`vault_addr` (`SecretResolutionRequest`, and `ToolUseRequest` for a
published tool, whose references resolve against the configuration's
default only). But it is taken at its word only when the configuration
names it — the default or a profile's. An address that only the caller's
`VAULT_ADDR` names, or none (a `RequestDecision` caller resolves the file
itself, so the daemon cannot know), is matched against the marks at
**every** address. Otherwise `VAULT_ADDR` pointed at an alias of a marked
server — an IP address, another DNS name — would step round its marks
while the resolution ran with the operator's own token, which is not per
address. Marking is `SetSecretStrict` with a `vault://` target and
`vault_addr` (empty is the configured default); lifting is the same
`STRICT_LIFT` request, with the address on it and the seen paths it covers
as `covered`. `SeenVaultPaths` lists what has been seen, and
`ladulas secrets strict vault://… [--vault-addr …]` and `--seen` are the
CLI. The Secrets page has a Vault view beside the local secrets: the
addresses, then each address's mounts and folders one at a time, with the
Strict mark on every row and the marks that name paths nobody has read
listed beside the seen ones, since a mark that cannot be found cannot be
lifted. And a desktop card for one of this instance's own resolutions,
runs or session openings has a *Make strict…* link beside its references
that offers each secret or Vault path it hands over that is not strict yet,
and the folder it is in; one tap marks, at the reference's address. It sits
apart from the decision buttons because it decides nothing: marking needs
nobody, and the request on the card goes on waiting, now for a person
whatever a rule says. A desktop card for a peer's request offers nothing
yet, since its references are resolved, and so marked, on the peer; a
phone's card asks the peer to mark (decision BS, below). The bridge's
`AgentView` carries `refs`, `strictRefs` and `vaultAddr` for it, and the
offers themselves as `strictOffers`, worked out by `keystore.StrictOffers`
from what `approval.HandedRefs` reads off the request — one function, so
that any instance reading the same request offers the same marks.

### Strict marks from another machine's card — **decision BS** (2026-12-12)

A card offers to mark strict what its request hands over (decision BP,
step 5), and the marks are kept by the instance that resolves the
references — the requester. A desktop card for its own instance's request
marks there and then. **An approver on another machine asks the requester
to mark**, with `ApprovalService.MakeStrict` over the peer channel, and
the requester applies it to its own store; a phone is the case this exists
for, since a phone never holds a request of its own of these kinds.

**What travels is a request id and labels, and nothing else.** The labels
are the ones the card showed — `local://prod/db`, `local://prod/`,
`vault://secret/prod/db`, `vault://secret/prod/` — and the requester works
the offers out again from its own copy of the request: the one it sent,
kept beside the request for as long as it is out to that approver
(`peer.Node.track`, keyed on the approver and the request). Its references,
its strict ones and its Vault address all come from that copy, through
`approval.HandedRefs` and `keystore.StrictOffers`, the same two functions
that drew the card, so a label on the card is a label on offer. **The
address and the target are never the approver's word**: an approver that
could name them could mark a path the request never handed over, at an
address of its choosing.

**Who may ask** is `FetchDiff`'s rule: a paired peer that approves for
this instance (`approverFor`), about a request this instance has out to
that peer at that moment. Before this, tracking kept one entry per request
id and only for a request with a diff, so two approvers looking at the
same commit — which is what the fan-out is — shared one entry, and the
first to finish took it away from the other. It is keyed on the pair now,
and every request out to an approver is tracked.

**It can only tighten.** The message has no field that lifts, and the
requester hands an approved mark to the store's `MarkStrict` or
`MarkVaultStrict` and to nothing else (`peer.StrictMarker`, which
`internal/app` implements). Lifting stays a `STRICT_LIFT` request a person
decides on the requester. **A label that is not on offer refuses the whole
call, and nothing is marked**: a reference the request does not hand over,
a mark already in force (strict references are not offered), a Vault path
with no address on the request. A partly refused call is a card out of step
with the request, and half-doing it would leave a person guessing which
half.

**It answers nothing.** The request goes on waiting for an answer from the
approver that marked, or from any other, and is now a person's whatever a
rule says: the mark is in the store before the call returns, and the
requester reconsiders its waiting tool requests as it does after a local
mark. The requester logs a lifecycle entry naming the approver
("secrets marked strict from a card on phone: prod/").

**On the approver**, the bridge serves `POST /api/v1/requests/{id}/strict`
with `{"marks": [...]}` for a request on its screen, and the host's
`bridge.Options.MakeStrict` makes the call; `peer.Node.MakeRemoteStrict`
is the call. The phones set it. **The desktop does not, yet**: its card
marks its own instance's requests through the control socket and offers
nothing for a peer's, and reaching a peer from the window would need a
control call to carry it to the daemon, which holds the peer channel.
That is the one piece missing for a desktop approving for another machine.
There is no web approver: the viewer bundle is the phones' diff pane and
draws no cards (§12).

Rejected: **sending the mark with the answer.** Marking is not an answer,
and a mark that rode on one could only be set by the approver that
answered, at the moment it answered — never by the person who wants the
secret strict *and* wants to think about the request a moment longer. And
**the approver sending the target and address**, with the requester
checking only that the reference is one the request hands over: that is
the same check made in two places, with two spellings of a Vault path to
keep in agreement, and the requester already has everything it needs.

*Extended 2026-12-12.* **A seen path can be forgotten**:
`ForgetSeenVaultPaths` drops one path, every path below a folder, or
everything seen at an address (empty is the configured default, as for a
mark), and it comes back the next time a resolution reads it. The Vault
view has *Forget* on every address, folder and path with something seen
under it, behind a question that, when a mark covers what goes or sits
below it, says the marks are not touched; `ladulas secrets strict --forget
vault://…` is the CLI, `vault://` alone being everything at the address.
**Forgetting is not a decision and touches no mark**: a mark covers a path
whether or not it has been seen, so a forgotten path under one is exactly
as strict as before and is only no longer listed, and lifting stays a
`STRICT_LIFT` a person answers. What it can narrow is a later lift card's
`covered`, which lists seen paths only; the card still names the mark
being lifted, which is the thing decided, and `covered` was never a list
of everything the mark covers, since nothing here may list Vault. A path
only a mark names has no *Forget*: there is nothing seen to drop, and the
mark goes with its lock.

## 11. Wake-ups and push (all optional)

The baseline works with zero infrastructure: approvers with a live
connection get requests instantly; the mobile app polls on open (Duo's
fallback, always present); and Android can hold a persistent connection
from a foreground service, making the phone a real-time approver whenever
it can reach the requester. Push is an optimization layered on top, never
a dependency — losing every wake-up channel degrades to poll-on-open,
never breaks pairing (the Krypton lesson).

**A poll that is open announces what it finds.** The fast path below — a
requester with a poll already open sends the request down it and no
wake-up at all — leaves a request arriving with nobody told about it, so
the app raises a **local notification** for one its own poll brought in
while the app was in the background. It is better informed than a push
could be: the side raising it is holding the request, so it says which key
and what for, where a wake-up carries no payload and can only say "ask
your requesters". It is withdrawn when the request stops waiting, however
it stopped — a banner for something already decided invites somebody to
go and decide it twice.

**The window this covers is small, and saying so is the point.** iOS
suspends a backgrounded app within seconds and the long poll dies with it,
so "resident but backgrounded" is a brief state rather than the state a
phone spends its day in. What is left is the seconds before suspension,
and the app being woken by a silent push for a request that then turns out
to need a human after all — where the banner beats the alert push behind
it by the length of the grace window. It is emphatically **not** a
substitute for push: with wake-ups off and the app suspended, nothing
arrives to be announced, because nothing is polling.

The state test is `background`, not "not foreground". A launch passes
through an inactive state on its way to the front and the startup poll
collects everything that was waiting, so testing for "not active"
announces every pending request at the moment somebody opens the app to
look at it.

**Delivery is idempotent per request id**, on the collecting side. A poll
is answered out of what the requester has parked, and the approver's
answer travels back the other way; the two cross. A response computed
before the answer landed arrives after it, carrying a request that has
just been settled — a scheduling hiccup on a LAN, a whole round trip over
a relay, which is the phone-on-4G case this exists for. So the collecting
side remembers what it decided for as long as the requester said it would
wait, and a request id gets exactly one decision from it. A poll that
offers a request it has already answered is a delivery that did not
arrive, and is answered by sending the same signed decision again rather
than by asking anybody a second time. Without that rule the symptom is the
one that matters: being asked to approve the same commit twice.

The same asymmetry has a second consequence. A requester with something
parked answers a poll immediately, so while a card is on somebody's screen
the long poll is not long at all; the loop waits a beat before asking a
requester that has nothing for it but the request it is already dealing
with, which is the difference between one call a second and as many as the
link will carry.

**Each requester has a poll of its own** (2026-12-16). The foreground loop
holds one long poll open at every machine the phone approves for, each on
its own loop, and puts a poll back at a machine the moment that machine's
last one is answered. It used to run rounds: every requester polled at
once, and the next round when the slowest had come back. The machine that
had just handed over a request answers at once, so it then had no poll
open until every other machine's thirty seconds were up, and a second
request from it found nobody listening — it waited out the wake-up delay
and reached a phone that had been connected all along up to half a minute
late. `TestAPollingPhoneHearsTheNextRequestAtOnce` holds it. Do not put a
barrier between requesters back; one-shot `Collect`, which runs at launch
and on a wake-up, is the only place a round is right, because it returns
when everybody has been asked.

**A request that ends elsewhere comes off the phone** (2026-12-16). A
poll is answered with everything the requester has waiting for the phone,
so a request missing from a later answer has ended there: answered at
another approver, given up on, or timed out. The phone cancels the prompt
of every request it is still showing from that requester that the answer
no longer has, which takes the card and the notification down through the
bridge's ordinary dismissal. While such a card is up the phone does not
hold its poll at that requester, and polls it each second as it does when
a request is withheld; and the requester wakes an open poll when it
unparks a request. Until then neither happened: nothing woke the poll,
nothing on the phone looked for requests that had gone, and a request
answered at the desk stayed on the phone until its own deadline, up to an
hour. `TestASettledRequestComesOffThePhone` holds it.

**Resolved (Decision G): two opt-in modes get built** on top of the
always-present poll-on-open baseline — the publisher-hosted relay, and the
Android foreground-service live connection (a user-toggleable "stay
connected" mode: real-time approvals with zero infrastructure, at the cost
of a persistent notification and some battery; arrives with the Android
milestone). UnifiedPush stays documented as a deferred option.

Wake-up options, all opt-in:

* **Publisher-hosted relay** (FCM/APNs). A tiny Go service holding
  platform push credentials and device tokens keyed by opaque instance
  IDs; requesters authenticate with identity-key-signed requests and say
  "wake instance X". **Payloads are empty** — no request data, not even
  encrypted, leaves the peer connection. Honest constraint: FCM/APNs
  tokens are bound to the app's Firebase/Apple project, so any relay that
  serves the store-distributed app must hold the publisher's platform
  credentials — the same reason Bitwarden's self-hosted servers proxy
  through push.bitwarden.com. Self-hosting this relay therefore means
  building the app yourself with your own Firebase project/Apple keys;
  supported — relay URL and credentials are configuration, nothing is
  hardcoded — but not the mainstream path.

  A requester dials the relay over **https, or in cleartext over a
  tailnet** — the two shapes where the wake-up is confidential and the far
  end is authenticated before a packet arrives. The second is not a
  weakening of the first: a private relay on a tailnet is already inside
  WireGuard, and putting TLS in front of it would buy a certificate to
  renew rather than a secret kept better. It matters because the URL is
  chosen by a paired approver and dialled by the requester, so what is
  refused here is what keeps an announcement from turning a headless box
  into a way to reach its network. The test is a suffix or an address
  range and never a name that has to be resolved, so there is no window
  between deciding and dialling.

  **The same hazard arrives with the tunnel (decision AX), and the same
  rule answers it** (`checkRelayRegion`, beside `checkRelayURL` in
  `pkg/peer/wakeup.go`). A tailcat address embeds the whole DERP region
  its server uses — relay host names and addresses — and a client raised
  against it opens DERP (HTTPS or WebSocket) and STUN connections to
  whatever is embedded. Decision AQ's reassurance that the worst an
  advertised address can do is draw "connection attempts somewhere that
  will not authenticate as it" does not cover that, because a DERP
  connection is not a pinned-TLS dial. An address carries a list of
  regions and a client connects to every one, so **every embedded region
  is held to the rule**, not the first. A region is accepted only if every
  relay it names is a relay of one region in this instance's own DERP
  map — the same host name, DERP port, STUN port and certificate name,
  agreeing on any address it gives — which is how a private `derper` on a
  LAN that this instance's own map names stays usable; or if it passes the
  relay URL's https terms made strict enough that nothing is left to a
  lookup: DERP over TLS on the default port, never the plain-HTTP test
  mode, no certificate name other than the host's, STUN on the default
  port or off, every address given as a literal (or `none` for a family,
  with at least one literal), because an empty address field is a DNS
  lookup at connect time and a name that resolves inside this network
  tomorrow passes any check on the name today; and no relay at a private,
  loopback, link-local, tailnet or unspecified address, no host name that
  is not fully qualified, and no `localhost` in any spelling. The first
  version read the host and the two addresses only, matched our own
  regions on the host alone, and looked at the first embedded region: a
  host name resolving inside the network, any port on a public address,
  and a second region pointing anywhere all passed, which is the hazard
  this rule is for. An offer whose region fails is kept without its
  server address, so the client key still reaches the allowlist and
  nothing here ever connects to the region. §8 first said the match was
  "by id and hostnames"; the id is not in the address — tailcat zeroes the
  region id, code and name to keep addresses short, and the parser makes
  an id up from the region's position — so the match is on the host
  names, which are what a client connects to.
* **UnifiedPush / ntfy** (Android): fully self-hostable wake-ups with no
  Google dependency and no publisher infrastructure — the app registers
  with any UnifiedPush distributor and hands the requester an endpoint URL
  to POST to. The natural choice for the self-hosting audience.
* **None**: poll-on-open, plus the Android foreground service. iOS without
  APNs is open-app-to-approve (iOS forbids persistent background sockets;
  this is an OS constraint, not a design choice).

Platform notes: Android pushes are high-priority data-only FCM messages →
notification with **Approve/Deny action buttons** where the context fits,
full UI on tap (deep-Doze delivery is historically flaky; poll-on-open
covers it). iOS uses visible alert pushes ("A request is awaiting your
approval" — until 2026-12 it said "Signing request pending — tap to
review", which stopped being true once a wake-up could be for a login, a
secret, a command or a held git change, and named the kind of request on
a lock screen besides); `content-available` background pushes are explicitly
throttled and wrong for this. APNs requires the Apple Developer Program
($99/yr) — needed for the iOS app anyway.

**No `apns-collapse-id`**, and the reason is a trap worth leaving a sign
on. Collapsing looks obviously right here: several requests parked in a
minute are one event to the person holding the phone, and one banner
carrying the same fixed sentence seems strictly kinder than three. But a
collapse id does not merge notifications, it makes each push **replace**
the previous one, and iOS updates a notification still sitting unread
without alerting again — no banner, no sound. The result is that the
first wake-up gets through and every one after it is swallowed for as
long as the first goes untouched, which presents as "push worked once and
then never again" while every log on the sending side correctly reports
success. It cost most of a day; it was settled in a minute by sending
three pushes six seconds apart and counting banners, which is the way to
settle anything about somebody else's notification system.

The collapse would only be worth its cost if the replacement said
something the original did not, and it cannot: the payload is a constant,
because nothing about the request may leave the peer connection. What is
left is one alert per request, which is what was wanted in the first
place.

**A collapse id per request is the exception, since decision BY.** One
request passed on by several machines is knocked for by each of them, and
those pushes are one question. Each carries an opaque thread naming the
request — a hash of where it started and its id — which the relay sends as
`apns-collapse-id`, so the second replaces the first without alerting
again, which is what is wanted there. Two requests carry two ids and each
alerts, so the trap above does not reopen. What the relay learns is that
two pushes are about one request; nothing about the request leaves the
peer connection.

Desktop approvers need no wake-ups: they listen.

**What M9 built.** The relay is `cmd/ladulas-relay`: APNs token
authentication with a `.p8`, an ES256 JWT per connection, the host and
every credential configuration. It knows three things about a device — an
opaque identifier the device minted, a platform token, and the public
half of the identity key that first claimed the identifier — and is never
told a request, a fingerprint or a peer.

**One bit was added to that, deliberately, by decision S.** A wake-up now
carries a *subject*, and it decides which of two fixed sentences the relay
sends: somebody is waiting for a signature, or somebody is handing over a
key (§10). It is an enumeration written in this repository rather than
anything a caller composes, so what the relay can say is still a list and
never a message. What it costs is exactly one bit about the event — the
relay knew when, and now knows which of two kinds — and what it buys is a
phone that is not lied to. The alternative was a notification saying
a request awaiting approval when a key was waiting, which is the kind of
small dishonesty that teaches somebody to stop reading notifications. A
relay that predates the subject sends the sentence it always sent.

Registration binds the
identifier to that key, so nobody can point somebody else's identifier at
their own device. **Waking binds nothing**: the relay has no directory to
check a caller against and deliberately never acquires one, so the
identifier is the whole of the authorization and the signature is what
makes an abusive caller countable rather than anonymous. Stated plainly,
because it is the one place this design trades a property away: somebody
who learns an identifier can make a phone show "A request is awaiting your approval"
as often as the relay's throttle allows, and the phone opens, polls,
finds nothing, and closes.

**The knock is decided where the inbox already knew.** Parking a request
releases whatever long poll is waiting for that peer; if there was one,
the request travels down a line that is already open and nothing is spent
on a wake-up — the fast path this section already described, which turned
out to be a return value rather than a presence check. Only when nobody
was polling is the relay called.

**The relay also runs as a Cloudflare Worker — decision BU**
(2026-12-13). `contrib/cloudflare-push` serves the same `RelayService` in
TypeScript. It keeps its state in D1: the registrations, the throttle and the
APNs provider token. The throttle and the token move out of memory because a
Worker runs in many isolates that share none. Each check that `pkg/relay`
makes under its mutex becomes a single SQL statement:

* the first-use claim is an upsert whose update only happens when the key
  matches;
* the throttle is an upsert whose update only happens once the gap has
  passed.

Two isolates therefore can't both let through what one process would have
let through once. It verifies only the two key types an identity can be,
ed25519 and P-256, and has no Prometheus. The Go relay stays the reference,
and the Worker is checked against it in two ways. Its tests verify calls
signed by `pkg/identity` (`testdata/vectors`), and it was run under
`wrangler dev` against the Go `relay.Client`.

*Rejected: compiling `pkg/relay` to WebAssembly.* Standard Go produced
18.7 MB, 4.2 MB gzipped, which needs a paid Workers plan and starts slowly.
TinyGo produced 1.1 MB gzipped, but at the time of the decision it had not
been shown to run protobuf reflection at all. Either way, the store, the
throttle and the push would have been rewritten against JavaScript bindings.
What would have stayed shared is the signature check and the Connect
plumbing, and those are the parts the test vectors pin down.

APNs from a Worker depends on one thing the documentation doesn't promise.
APNs speaks only HTTP/2. A deployed Worker's fetch reaches Apple over HTTP/2
through Cloudflare's network, but local `workerd` has no HTTP/2 client, so
nothing short of a deployed Worker shows a push working.

**A requester will only dial an `https` relay, or a loopback one.** A
paired approver announcing a URL is a paired approver choosing an address
the daemon will make requests to, and a headless box on a network with
interesting things on it should not become a way to reach them. The
refusal is an answer rather than a dropped message, so the phone can say
"that machine will not wake me" instead of waiting to notice that nothing
ever arrives.

**On iOS the notification has no Approve and Deny.** The context does not
fit, in the specific sense this section means: the payload does not say
which request it is about, and answering needs the store, which needs its
data encryption key, which is behind Face ID — and a notification action
cannot raise a biometric prompt. Two buttons that both end at the same
sheet are one button with extra steps, and one of them would be a Deny
people learn to tap without reading. The actions are **Review**, which
opens the app, and **Not now**, which clears the banner and decides
nothing.

**Where opening the app lands is decided by how much is waiting.** One
request waiting and the app opens on that request: whatever the
notification said, that is what it was about, and leaving somebody to find
it on the home screen is answering a question they have already asked. Two
or more and it opens on the home screen, because guessing between them
means picking the screen somebody is about to approve on; none, and the
home screen is where the answer to "what happened to it" is. This is the
one thing in the app that navigates without being a tap on what it
navigates to, and it is not an exception to M6's rule that a request does
not open itself — that rule is about the phone taking over the screen
because a machine wanted something, and this is a person saying take me to
it. The tap waits for the first poll of an unlocked store before it
decides, and gives up on waiting after a few seconds: a wake-up that turns
out to be about nothing must not leave a phone that opens an unrelated
request an hour later.

## 12. GUI stacks — **Decisions B and C**

Research verdict up front: the original hope of one GUI stack across
desktop and mobile does not survive contact with push notifications and
hardware key storage. Pure-Go mobile toolkits either cannot do FCM at all
(Fyne — no mechanism to bundle the Firebase SDK, no path to a
`FirebaseMessagingService`) or hang the security-critical path on a
single-maintainer fork ecosystem (Gio + gio-plugins, pinned to old Gio
versions, needing a forked build tool). What *is* shared everywhere is one
level down (the core library) and, until decision BB, one level up: the
viewer, which is now only the phones' diff pane.

### The desktop application is a client — **decision Z**

The window and the instance are two processes. `ladulas gui` holds a
`bridge.Session`, a tray icon and whatever windows are open; `ladulasd`
holds the store, the agent socket, the approval engine and the peer
channel. Prompts reach the screen over `ControlService.WatchApprovals` and
answers go back through `AnswerApproval` (§14). `internal/frontend` is the
half that is not a window — it builds the session's options out of control
socket calls and runs the stream — and `internal/desktopui` is Fyne and
nothing else (decision BB), which is what lets the seam be tested on a
machine with no display. Between them sits `internal/desktop`: every
decision the window makes — the popup queue, the card and the grant picker
composed from the bridge's views, the redraw stamps, the gate's words, the
tray's state and the single-instance socket — with no toolkit in it,
reaching the window through a `Screen` interface and the bridge through
`frontend.API`. `deps_test.go` there keeps Fyne and GL out of `ladulasd`,
`ladulas-sign`, the untagged `ladulas`, `internal/desktop`,
`internal/frontend` and `pkg/`. Until 2026-12-08 the toolkit half was
`internal/gui`, a Wails shell hosting the shared viewer (below), and the
two halves were the same seam drawn in HTML.

It used to be one process. The desktop application opened `store.age`,
served the agent socket and ran the engine, which cost three things:

* **The two fought over the agent socket.** `ladulas.service` and
  `ladulas-tray.service` were alternatives declaring `Conflicts=` on each
  other, so a desktop chose between a tray and a daemon, and the second
  one started lost the socket and exited complaining about it.
* **A renderer bug was a key-theft bug.** The data encryption key and every
  portable private key sat in the same address space as webkit, rendering
  commit messages, filenames and diffs written by whoever asked for the
  signature. `PR_SET_DUMPABLE` and `LimitCORE=0` (§10) close the core dump
  and the ptrace, not a bug in the thing doing the parsing. A compromised
  front end can still *approve* — it is the approver, and §16 is honest
  about that — but it can no longer walk off with the keys.
* **Everything shared one lifetime.** A webkit crash took the SSH agent,
  the peer links and the unlocked store with it, and restarting the daemon
  meant restarting the window.

What it costs is stated where it is felt: a request in flight when the
front end dies loses that approver rather than surviving the restart —
whoever else could answer does, and the requester's own timeout applies;
**and a front end that dies must not be able to take the daemon with it**,
which for a while it could. The prompt goes out on the stream the
`WatchApprovals` handler holds, and that stream dies with the handler: sending
on it afterwards is not an error it reports but a write into an `http.response`
whose buffered writer has been recycled, which segfaults the process that owns
the agent socket and the store key. Unregistering the approver does not close
it, because the engine has already taken its list of approvers by the time it
prompts — so `socketApprover` refuses to send once the handler has stopped, and
the handler waits for a send already under way before it returns —
and the front end is one more thing to have running, which is why it
attaches on its own, retries forever, and says on the tray when it is not
attached. **It is started by a `.desktop` entry rather than by systemd**,
in `/usr/share/applications` and `/etc/xdg/autostart`: a GUI is an
application, and the unit it replaces was pulled in by
`graphical-session.target`, which most sessions never reach — so it sat
enabled and never started, reported as inactive with no error at all.

Rejected: serving the viewer's own JSON API over the control socket and
making the desktop a proxy in front of a webview. It is much the smaller
change — every option the session needs already exists in the daemon — and
it puts a second management surface on the socket, with its own way to
send a passphrase. That is what decision L exists to prevent, and §14's
claim that everything the GUI can do is a `ControlService` RPC is worth
more than the diff.

### The viewer bundle is the phones' diff pane

**What it is.** `viewer/` is one small HTML/JS bundle — `index.html`,
`app.css`, `app.js`, `diff.js`, `bridge.js` and `dom.js` — that a phone opens
in a webview at `/?diff=<id>` to show the change a request carries, with
everything around it drawn natively: iOS pushes it from `RequestCards.swift`,
Android from `ViewerWebView.kt`. `pkg/bridge` embeds it and serves it beside
the JSON API from one handler, which iOS reaches through a WKURLSchemeHandler
and Android through `shouldInterceptRequest`, both by way of `Call`. The pane
makes two calls: `GET /api/v1/requests/{id}` for the diff, and
`POST /api/v1/requests/{id}/diff` for the rest of one the caps cut short
(§5). Any other address gets a sentence saying there is nothing to show
there. The parsing has already happened in Go, so the pane only decides what
files, hunks and typed lines look like; a diff is a document, and rendering
documents is what a webview is for. The bundle is local content only —
strict CSP, no network access, no remote resources, no build step and no
dependency — and `make viewer` asserts that, along with the closed list of
files the bundle may hold.

**What it was: the shared approval viewer.** One renderer for a request
across every front end that had a webview. M2 put the request cards and the
commit/diff viewer in it for Wails (decision C); it held the project doc
browser and its markdown renderer until §6 went on 2026-12-07; and with
decision AA it became the whole desktop application — the sidebar shell and
every screen, pairing, the unlock panel at `/?unlock=1`, the approval popup
at `/?request=<id>` and the sheets. The phones hosted the same files, so a
request was drawn by the same `prompt.js` and `cards.js` wherever it was
drawn, and §5's "parsed once, drawn the same" held by construction.

**How it shrank.** iOS took the chrome and the approval card into SwiftUI
(decision O), keeping the diff and the published markdown in the bundle;
decision R took the doc browser's navigation into SwiftUI as well, and was
reversed when §6 removed the doc browser, which left the diff as the only
page a phone opens. Then decision BB (2026-12-08) moved the desktop to Fyne,
which draws its own card and diff, and nothing on the desktop loaded the
bundle at all. Nearly 4,900 lines of JavaScript that only the desktop ran
went after it — `shell.js`, `screens.js`, `pairing.js`, `lock.js`,
`prompt.js`, `cards.js`, `ui.js`, and the panes and helpers in the files that
stayed — with about a thousand lines of CSS, and the pairing QR's SVG route,
which only the desktop's pairing screen asked for (decision AE). The `url`
on `PendingView` and `PairingSummaryView` still reads `/?request=<id>`: it is
wire format, and iOS and the Fyne window read the request id back out of it,
but the address opens nothing any more.

With no renderer shared between them, the card now exists in Fyne
(`desktop.CardOf`), SwiftUI, Compose and the terminal, and what keeps them
saying the same thing is the JSON they all read and decision W, not code.

**What must not come back: desktop UI growing back into the bundle.** The
webview's case on the desktop was that it was shared, and that is gone; a
screen added to `viewer/` is code no desktop loads, shipped to every phone,
under a Content Security Policy that is the one thing between an
attacker-written diff and a script. A front end that needs a screen draws it
natively. `TestBundleIsTheDiffPane` in `viewer/` keeps the file list closed,
and widening it is a change to this section first.

**And the card itself learned what to lead with** (decision W, §19). Every
fact the core could render used to be on the approval card, in order, as
labelled rows: the destination and the user, then a SHA256 host key, then
the known-hosts verdict, then the binding, then the key, then its
fingerprint, then the program with its pid, then the session with its
number, then the walk up to it — and then the same list again underneath,
because the generic rendered details were drawn under every card as well
as inside it. On a phone that is two screens of text above the buttons,
most of it uncheckable: nobody compares forty-three base64 characters
against a memory, and a card that puts them in the way of the buttons
teaches the reader to skip the part above them too.

So the card leads with the four facts somebody holding a phone can
actually recognise as right or wrong — **what is being asked, on what, by
which program on which machine, and with which key** — and the
kind-specific card under it carries the verdicts rather than the material
they were reached from: "a host this machine has connected to before",
"not bound to this host", the provenance line on a commit. Everything else
is behind an (i) on the summary card, in the idiom decision R gave the doc
browser before it was removed: fingerprints, host keys, digests,
algorithms, pids, session numbers, the process chain, and a commit's tree,
parents, extra headers, committer and remote URL. **None of it is
dropped**, and reintroducing any of it to the card is not the fix for
wanting to read it — each is the answer to a question asked afterwards
("which key was that", "was that host in known_hosts", "what ran it"), and
a prompt that could not answer those would be asking for trust it had not
earned (§5). The rendered detail list is now drawn only for a kind with no
card of its own, which is what it always was for. Desktop was unchanged at
first — a window has the room, and the same JSON drew both — and that is
**superseded by decision BB** (2026-12-08): the Fyne window leads with the
same four facts and puts the rest behind the same (i), so W applies in full
on every card there is, the desktop's, the phones' and the terminal's. With
no shared renderer between them any more, W is the contract that keeps them
saying the same thing.

The commit card is the same treatment applied to the one screen that had
the most to say. Its subject was drawn three times — on the summary card,
again in semibold on the commit card, and again as the first line of the
message under that — so the card now carries the message *body*, split off
in Go and sent as its own field. Splitting it on the rendering side would
be a viewer deciding where a subject ends, and §5 is that what is shown
beside a signature is parsed once, here. A commit that is only a subject
therefore shows no message block at all, which is most of them. What
stayed is what a person signing checks: the provenance line, the body, the
author, the repository and branch under their "the machine that asked
says" heading, and the diffstat with the way into the change.

**And the host's type, and none of its zoom.** A document in a webview
that pinches away from the navigation bar above it reads as an embedded
website rather than a screen of the app, so the hosted pane does not
zoom — `user-scalable=no`, which WKWebView honours, and the pinch
recogniser disabled behind it. That is only defensible because what
pinching was for arrives another way: the pane takes its type from
`-apple-system-body`, the system font at the reader's own Dynamic Type
size, which WebKit resolves against the setting itself and re-resolves
when it changes. Nothing crosses the bridge for it and there is nothing to
keep in step — and the document's own sizes are relative to it, so a
heading in a page whose body text is 28 points is still a heading. A host
that does not know the value keeps the fixed 14px it always had.

**The bundle follows the host's appearance.** It was written dark-only,
which is invisible on a desktop that is dark and looks like a fault on a
phone that is not: a light navigation bar above a black page, in an app
whose every other screen had turned light. So the palette is one set of
tokens declared twice, switched on `prefers-color-scheme`, with no colour
left as a literal anywhere else in the stylesheet — a webview inherits the
appearance from the shell that hosts it, so the same file followed a Wails
window and follows a SwiftUI one without either being asked. The pane a
native shell pushes goes further and paints no background at all: the
surface under it belongs to the screen around it, and letting it show
through is how the two are the same colour rather than nearly.

**A tap is never allowed to look like nothing.** Three separate things on
the phone made one look that way, and all three are now closed.

The one that mattered most was interactive glass inside a button. Every
row that is tappable — a waiting request, a paired machine, a live grant —
is a `Button` or a `NavigationLink` whose label
carries a glass panel, and that panel was asking for `.interactive()`.
Interactive glass follows the finger itself, which is exactly what makes
a plain view feel like a control; a row is not a plain view, and the
button wrapped around it was already following the same finger. Two
things watching one touch is one too many, and the touch is what got
lost: tapping a request that was waiting for an answer sometimes did
nothing at all. The press feedback now comes from a `ButtonStyle`, where
the thing that renders the press is also the thing that acts on it.
**Interactive glass does not go inside a button label**, on this app or
any shell that copies it — the rendering is worth less than the tap.

The first was the shell rebuilding itself on a timer. Everything the home
screen draws is re-read from the core every three seconds, which is what
keeps a countdown honest and notices a peer going offline — but the answer
was assigned to the published properties whether or not it differed from
the last one, and an assignment to a published property invalidates every
view holding the model, which here is every screen there is. So the whole
hierarchy was rebuilt under the reader's finger several times a minute,
and a row rebuilt mid-tap sometimes loses the tap. It presented as
"sometimes tapping a request does nothing", intermittent because it
depended on where in the three seconds the finger landed. The fix is to
assign only what moved, which is why the instance view is `Equatable`:
nothing about the refresh interval changed, only whether a poll that found
nothing gets to redraw the app.

The second was a hosted pane with nothing in it: the doc browser's reader
(§6, since removed) waited on the machine that published the document, and
the bundle put nothing in the DOM until it arrived, so the screen the
shell pushed showed the bare `Loading…` that `index.html` ships, on the
bundle's own background, for seconds. **A hosted pane that can wait says
so before it starts waiting**, and drops its background at once rather
than when the content lands; the diff pane, the one that is left, does.

### The desktop is one window with a sidebar — **decision AA**

The window is the phone's app in a window. The phone has four tabs and
puts the paired machines on its home screen, because a tab bar holds four
things; a window has a side to put a list down, so the machines are *in*
the sidebar, one entry each with its own face and its own state dot, and
"This phone" becomes Settings at the bottom of it. Home, Keys and Activity
are the phone's tabs (Documents was a fourth until §6 was removed), over
the same `/api/v1/instance` JSON, and a peer's entry opens the screen
`PeerDetailView` draws. The sidebar is headed by the application's icon,
cut to the same disc as the machine's face beside it (2026-12-15), which is
where the window carries its brand on a tiling desktop that draws no title
bar. In Fyne (decision BB) the sidebar and the routing
are `internal/desktopui`'s `sidebar.go` over `desktop.Route`, each entry a
`page_*.go`, and the card is one `cardView` composed by `desktop.CardOf` —
the same in the popup and in the pane, because a request being answered
under a signature must not be rendered two ways (§5). Until then they were
the viewer's `shell.js`, `screens.js` and `prompt.js`, deleted from the
bundle once nothing loaded them (§12).

**Sync's parent folders are in the sidebar, below the machines, and sync
has no sidebar of its own** (2026-12-11, with decision BN). Step 4 had
mounted psync's whole window as the Sync page, sidebar and all, so the
pane held a second navigation column of Home, Conflicts, the folders with
their projects, Settings and a machine picker. Now **Sync** is psync's
Home and nothing else; each parent folder is a sidebar entry, after Add a
machine, with a word on what needs doing (conflicts, missing, first scan,
active), opening that folder's page, and Add a folder closes the section.
The rest is reached from the pages: a project from its folder's page,
which it links back to; Conflicts from Home's "needs your attention" and
from the tray; the parent folders, global rules, trash, rule history and
diagnostics as links on Home, each a tab of Sync settings, which leads
back to Home. **Sync's list of devices is gone**: the machines are
already in the sidebar, so a machine's page carries a Sync card — its
state, what that means, the fingerprint and addresses under Advanced —
and Home's devices open those pages. **Managing another machine's sync**
(remote administration, decision BF) is that card's "Manage its sync",
where the tier allows it; the Sync page then says whose sync it shows,
with a way back to this machine, and a folder in the sidebar, which is
always this machine's, comes back to this machine too. A route's ID is a
place on this machine, so while the pages manage another the route stays
plain Sync and the sidebar marks Sync, never a folder of this machine's
that happens to share an ID with the one on screen; and only a navigation
opens the pages at a route, while a repaint of it — the gate passing —
leaves them where they are. As first shipped, the pages' own links wrote
the other machine's place into the route, and the next forced repaint
reopened it as a place here, dropping the managed machine without a word
from anyone. Home's machine names and its Review and Show buttons open a
machine's page only on this machine's Home: another's peers are its
own. The sidebar learns
of the folders from the sync pages (`appui.UI.Folders`, `OnChange`),
read again when the window is shown, when sync's tray state changes and
whenever the pages load this machine.

**What it replaced, and why that had to go.** The desktop had three windows
and no application. `Status and recent activity…` opened one long scrolling
pane — identity, waiting requests, pairings, keys, borrowed keys, peers,
grants, delegations and recent activity, as tables, in that order, repainted
whole every five seconds. `Published documentation…` opened a second window
on the doc browser, `Unlock…` a third on the passphrase panel, and **every
click made a new one**: the menu item called `Window.NewWithOptions` each
time, so a few clicks left a pile of identical windows behind one tray icon,
each with a webview polling the daemon in it, and none of them was "the
Ladulås window". Nothing in the pane was wrong and none of it was findable:
the answer to "is that machine reachable" and the answer to "what did I
approve at lunchtime" were the same wall of `<table>`s, five sections apart.

**Requests are popups, and they queue.** A desktop asks the way 1Password
and OpenSnitch ask: a small window, centred, above the others, with one
request in it. Only one is on screen at a time — the rest wait, and the
closing of the one in front is what starts the next, so the answer to a
signature is never a stack of overlapping windows to be clicked through in
whatever order they happen to be layered. A queued request announces itself
on the tray and nowhere else — the label under Wails, the red dot on the icon
and the menu's first item under Fyne, which has no label; nothing navigates on its own, which is
M6's rule (§12) and applies to a window that steals focus at least as much
as to a phone screen that flashes past. The window is still what the request
is answered in and closing it is still a refusal — and what is waiting is
also listed on Home, which is where a popup that was closed by accident, or
never seen, is answered from.

The queue lived in `internal/gui` as the Wails shell's own state until
2026-12-08, and is now `desktop.Queue` in `internal/desktop`, moved there
while both shells existed — a queue is exactly the thing two shells would
come to disagree about — and the Fyne shell's alone since decision BB. Its rules are the ones above plus the
one shutdown taught: **nothing opens while the application is quitting**,
neither the next popup in line nor one that arrives, because asking Wails
for a window while it is closing its windows deadlocked the exit. Closing a
popup, however it closes, ends in one `Queue.Closed`, which denies with
"the prompt was closed without answering" and opens the next; a request
settled elsewhere is dismissed from the line or has its popup closed, and
leaves by the same door.

**Do not disturb holds the popups back** (decision CG, 2026-12-16). The
tray's menu turns it on for half an hour, an hour, two hours or until it is
turned off; while it is on, `Queue.Hold` keeps every request in the line
without a window, the tray and Home list them as usual, and no notification
is shown — an auto-approval's announcement included, which the Activity page
still has. Turning it off, or the span running out, opens the first request
that waited. A popup already up when it is turned on stays up: taking it down
is closing it, and closing refuses. It is the window's state, not a setting,
and goes with the window; the daemon hears of it only as presence (§9). It
came from a meeting: every request raised a popup above the shared screen,
and the only way to stop them was to lock approval, which also stops the
phone answering for this machine's own requests.

**The answer is pinned, and the change is folded.** Both halves of that are
the same complaint decision O made about the phone — a card whose buttons a
thumb reaches by scrolling — arriving on the desktop, where the card is
exactly as long as the commit it is showing. Deny and Approve sit in a
footer pinned below whatever is scrolling the card, each with the key that
presses it in a chip (Esc, ↵), so refusing never requires reading to the end
first; in Fyne that is the card's scroll in the centre of a border layout
with the footer at its foot, the same in the popup and the pane (in the
viewer it was sticky rather than fixed, because `prompt.js` was drawn in two
different scrolling things). "Approve for a while" is the last thing on the
card, not the footer, since 2026-12-12: a toggle of the suggested lengths
with "Other…" for decision V's clock, and one button per reach that answers
with the length chosen. It was in the footer, a reach opening the length
under it and a third button confirming, which made a promise three presses
and put it where only the refusal has to be — and a promise is the answer
that most wants the card read first. On a grant-only request (decision AO)
the reach buttons are drawn as the approval; Deny stays a refusal, outlined
in red, which it was not before: Fyne blends a focused button with the
theme's focus colour, the kit's focus colour was the opaque accent, and the
focused Deny of a grant-only request was drawn solid blue. Deny became a
kit button, and every other button followed it (§12, "Where a page keeps
its buttons"); the focus colour itself is now the accent as a wash
(`kit.ColorFocus`), since the stock widgets that remain — the hour and
minute selects, a radio's circle, a select's menu — fill with it too, and
a focused select was a slab of blue under a dark number. The kit's
controls ring their focus in the accent, and an entry's focused border is
the accent, so neither moved. And every file in a diff
is collapsed, without exception. A file under forty lines used to open
itself on the reasoning that folding a three-line change helps nobody, and
the cost of that was a card whose length depended on the shape of the
change: a commit touching a dozen small files unrolled into a page nobody
asked for, and the list of *what was touched* — which is what an approver
reads first — stopped fitting on a screen. **Neither is a statement about
what an approver may see.** The whole diff is one click per file away and
the fetch for a truncated one is unchanged (§5); what moved is only which
of the two a card shows before being asked.

The trust note a timed promise carries (decision X) is an amber triangle
beside "Or approve for a while", saying the note when the pointer is over
it. Until 2026-12-11 it was a section of the card body, "Approving for a
while": the asserted facts again, the note, and a fold with the fuller
account, last above the choices. That was three paragraphs between the
card and its answer on every commit from another machine, repeating what
the triangles beside each asserted value already say; the triangle keeps
the note where decision X wants it, at the offer, without them.

**One window means one of it, and one application.** Two things had to be
said for that to hold, and both were bugs first, under Wails. A window may
not be asked for before the toolkit has started: on GTK 4 the widget was
created when the application's `activate` signal fired, so a window created
earlier was a handle whose GTK window did not exist — every call on it a
`GTK-CRITICAL` on stderr and nothing on screen. That was the ordinary state
of a desktop, not a race: a sealed store asks for the window the moment the
front end attaches (decision I), which was usually before Wails was up. In
Fyne every widget change goes through `fyne.Do`, whose queue in the GL
driver is unbounded and is drained once the loop runs, so a window asked for
before `Run` is shown when the loop starts rather than lost; what must still
never happen is `fyne.DoAndWait` from the UI goroutine, or the UI goroutine
waiting on a lock held across a poll reading that hands itself back to it.

And the application is a single instance, because a second one is worse than
a duplicate: it registers a second approver on the control socket, so prompts
arrive twice. Under Wails it was worse still — two GApplications with the same
id made the second a *remote* instance whose `activate` never fired, a tray
icon whose menu did nothing. Since decision BB the claim is the desktop's own
(`desktop.Claim`), a unix socket in `$XDG_RUNTIME_DIR/ladulas/` taken before
the toolkit starts: a second launch finds it, asks the first to show Home, and
exits.

**Two things the window can start rather than only watch**, since
2026-08-19: adding a machine, and making a key. Both were command lines and
nothing else, on a surface whose whole premise is that somebody is sitting
in front of it, and both are one call the daemon already served (§14).

*Add a machine* is a screen in two states and never both. First the
question decision AD says belongs on this side — what the pairing is for,
as three rows worded as what each does rather than as which flag it sets.
Then the invitation: the six-digit PIN and the QR side by side, the full
code to copy beneath them, and the ways in each is for. Another desktop or
a headless box finds this one in its own list of machines showing a PIN on
the network and types the PIN (decision AW), or types it with the address
when the list does not have it, and the screen says in one sentence whether
the window is announced and why not when it is not; another window that cannot
reach this one by address pastes the full code, which carries the identity
key and so leaves that side nothing to compare by hand; a phone points a
camera at the QR (decision AE). For the overlap release an older version
types the ten-character code shown under the full code, labelled for what it
is (decision AV). This was "the code, and the three ways into it, which are
one secret seen by three kinds of machine" until 2026-10-14; there are two
secrets now, for two generations of joiner, and the PIN is the one a person
is shown first. While the code is up the screen lists each failed attempt
with where it came from, and when the attempts are spent it says something
on the network is guessing and offers a new PIN for the same intent, rather
than going back to the question as though nothing had happened. The screen
holds the pairing window open — the control
call that displays a code is a stream whose lifetime *is* the window's — so
leaving takes the code off both, and coming back shows the code already on
display rather than spending a second one. What arrives when the other
machine uses it is an ordinary approval card, drawn by the renderer that
draws every other one.

The screen has had the other end since 2026-09-04: under the question, a
box for a PIN another machine is showing. The full code carries the address
and the identity key and needs nothing beside it; a PIN takes the address in
the second field, as the ten-character code did before it (decision AV).
Above that box, since 2026-10-14, is the list of machines on this network
showing a PIN right now (decision AW): rows by instance name with the
address and interface under each, so that two can be told apart rather than
so that one can be typed. Picking a row opens a PIN box under the list.
Two rows claiming one name are both marked and a warning says to pick
neither and paste the full code when unsure; the list never chooses. It is
read every two seconds while it is on screen and only then — reading it is
what keeps the daemon browsing, the front end lets go a few seconds after
the reads stop, and leaving the screen tells it to stop at once. A host
that cannot browse, which every phone is, answers 501 and the card takes
itself away. One
press is one attempt, and a refusal is shown, never retried. The screen said "paste this into the other
machine's own Add a machine screen" for two weeks before that screen could
take a paste, which is the kind of promise a sweep finds. Joining asks
nothing about what the pairing is for, because the side showing the code
decided (decision AD), and the dial is a streamed control call whose
lifetime is *not* the pairing's — the daemon writes the pending pairing down
as soon as the handshake succeeds and reconciles it whether or not anybody
is listening (core §7) — so the window holds the stream only until the other
machine has answered the dial or refused it, tells the person to look for
the card, and follows the rest on its own. The card is the confirmation, on
the approval stream like every other request, and the join's answer carries
its request id and no fingerprint: the fingerprints are compared on the card
beside the other side's, which is the only place comparing them means
anything (§7).

*Make a key* is a name, a comment and a button behind the **+** in the Keys
screen's title bar (decision AF), and generation only: importing one is a
file to pick and a passphrase to type into a window, and `ladulas keys
import` is where both belong. It was a card on the screen, above the keys,
for one milestone, and that cost the Keys screen its place in the set the
poll may redraw — a name is typed a character at a time, any decision
anywhere changes the instance payload, and a repaint four seconds later
emptied the box. A sheet is outside the pane, so the screen is back in the
set and there is nothing under the poll to empty. **What must not come back
is a text field drawn into a screen the poll repaints**, whichever screen
grows one next. Since decision CE it is an event that rebuilds a screen
rather than the poll, and the rule is the same.

*Accept a key* is the third, and it is the receiving half of decision S. A
portable key handed over by a paired machine waits in the store and is not
a key here until somebody at this end says so — and until 2026-08-19 the
only thing anywhere that could say so was `ladulas keys accept`, on the one
surface whose whole premise is that somebody is sitting in front of it. It
is now a count on the Keys entry in the sidebar, a row at the top of the
Keys screen and a section on Home, and answering one is a sheet: the
fingerprint to compare, who sent it, a name to give it here — the store
refuses a label it already holds, and the sender chose theirs on a machine
that could not know what is here — and what each answer costs. Accepting is
final in the sense the transfer already was; refusing keeps nothing, and
the sender is not told and still holds the key.

**Ending one is on the peer screen**, behind the cog in its title bar, and
it asks twice. The screen used to say, in as many words, that revoking was
`ladulas peers revoke` and that a window able to do it is a window a stray
click can unpair a machine from.
The premise was right and the conclusion was not: a machine somebody wants
rid of — a lost phone, a rebuilt laptop — is exactly the case where the
person is looking at the window and the terminal is the thing they have to
go and find. What answers the stray click is the second press. The first
turns the button into the sentence it would carry out, naming the machine;
only the second calls anything. It is the one action on any of these
screens that cannot be undone by doing it again — it drops the direction,
the borrowed keys, the promises made under the pairing and the connection
it is holding — and it is the only one that asks twice, which is what keeps
the asking meaningful.

It shares the cog with the pairing's own facts — the fingerprint the two
machines compared, which keys the peer may use, the addresses, when it was
last connected. Both were rows down the screen, under everything a peer is
*for*: the keys it lends. They are read once each, when
two fingerprints are being compared or somebody is working out why a machine
cannot be reached, and once ever, when a phone is lost — which is the
definition of what belongs behind a cog rather than in front of one
(decision AF).

**Two things about a pairing can be changed there without ending it**, since
2026-09-04: what this side calls the machine, and which of this instance's
keys it may sign with. Both were `ladulas peers rename` and `peers allow
--key` only, and both are decisions about a pairing rather than things done
with it, which is what puts them on the sheet. The name is a field and not a
question because it is this side's own label and travels nowhere (§7). The
key access is a choice of three — none, every key including ones made later,
or a ticked list — and then the list, because "every key" is a decision
worth making in those words (decision T) and not one arrived at by ticking
everything that happens to exist today; it is applied whole, the way the
CLI's flags are, so a key unticked is withdrawn. The bridge carries it as
`SetPeerKeys` and the desktop's host answers it through the daemon's
`SetPeerDirections`, handing the directions back unchanged — the same shape
as the phone's key switch, which is the two-way version of the same choice.

**What the pairing is for is not on the sheet, and is not meant to be.** A
direction was decided once, by the side showing the code, for both sides,
and changing it means pairing again (decision AD); `peers allow --approve`
at a terminal is the escape hatch for somebody who knows exactly what they
are doing, and two checkboxes in a window would be exactly the
widening-later that decision exists to refuse. The parity sweep that added
the name and the keys listed the directions as a gap too, and the gap is the
design. Do not close it by putting the checkboxes back.

**A key has a cog too**, since 2026-09-04, and behind it is everything
`ladulas keys` does to a key the store holds that a webview can be trusted
with. The public key, as the authorized_keys line — the one thing people
came to the Keys screen for most often and could not get, and the reason
`ladulas keys public` was a command they had to remember. The bridge derives
the line from the key the store hands over rather than asking the host for
it, so the phones get it at their next bump without their bound methods
changing (decision T's `agent_use` travels the same way). Whether the agent
offers the key, a toggle that redraws from the daemon's answer. Handing the
key to a paired machine, which is decision S's sending half and asks for
the store passphrase in the sheet although the window already typed it to
unlock: unlocking says the store may be used from here, and sending is the
one thing done from here that cannot be taken back, so it is a question of
its own — and the daemon checks the passphrase, not the window, because a
client that decided for itself would be a client anybody could replace with
one that always said yes. The passphrase goes to the daemon as bytes and is
wiped on both sides once it has answered (§14). And removing the key, which
asks twice for the reason revoking a peer does. Importing a key is still
`ladulas keys import` and stays there (decision AF).

Since 2026-09-29 the screen also lists the keys programs have parked in
the agent (decision AU), under the managed keys and apart from them —
"added through the agent" — each with who parked it, when it goes and a
one-press *Forget*, and nothing else: no public line, no agent switch,
no *Hand to a paired machine*, because a parked key has none of those.
The (i) carries the fingerprints and the constraints. Promotion into the
store stays `ladulas keys promote`.

The same day the bridge's key type became `KeyInfo` rather than `KeyRef`,
and the sheet grew the two things that type carries and a `KeyRef` cannot:
the *off* switch (`SetKeyEnabled`), kept apart from the agent's toggle the
way `keys disable` is from `keys agent --off` because one stops ssh being
handed the key and the other stops every use of it, and where else the key
is — handed to, received from, when, and that a private half in a secure
element cannot be handed anywhere (decision S). A `KeyRef` is what a signer
needs to know; a screen where the store is managed needs the rest, and a
host lists its keys once, with the wider type, rather than through two
functions that disagree about what a key is. The phones' `mobilecore`
builds the same `KeyInfo` from the vault with `keystore.KeyInfo`, so what a
phone's webview says about a key is what the desktop says.

**The Settings screen changes what the daemon stores and nothing it was
started with** (decision AS). Beside the signing budget it has, since
2026-09-04, where the peer channel listens: the card draws what `ladulas
listen` prints — the setting and where it came from, what was bound, what
peers are told to dial, and every address the policy passed over with the
reason, because "why can't my other machine reach this one" is the question
that brings somebody here — and the sheet behind *Change* offers the
automatic policy, off, typed addresses with the public-address consent
beside them, and forgetting the stored setting, which is not the same as
asking for `auto` (§14). The daemon's own sentence about what happened stays
on the sheet, since a bind that failed and fell back *is* a success as far
as the state can tell. The peer channel's addresses left the "where things
are" list the same day: a list of paths is not the place to explain why an
address was chosen. Whether the store unlocks from the keychain at login
(decision I) is a card, and it says what enrolling gives up before the
button is pressed, since it is a screen anybody logged in as this user can
reach. The switch is a body the bridge refuses when it does not say
which way — a missing boolean reads as *off* in JSON, and here that is a
store that stops opening at login because a field was misspelled.

Until 2026-12-07 the same heading listed what this instance published to
its approvers, with a switch for publishing automatically and a sheet for
publishing a directory by hand. All of it went with §6.

**Settings is in tabs** (2026-12-15): General (who this is, the store, unlock
at login and the window's appearance), the peer channel, Approvals, and
System (the daemon's children, where things are, Reload). It had grown to a
dozen cards on one scroll three screens long, stacked 4 pixels apart so that
they read as the rows of one panel; the cards on each tab now have room
between them. An event builds the page again, so the tab on screen is kept
on the UI rather than on the page, or every seal and every stored setting
would put the reader back on General.

**The window's appearance** is a choice on General: automatic, light or
dark, kept in Fyne's preferences rather than the daemon's store, since it is
this window's and not the instance's (decision AS draws that line).
Automatic follows the shade the tray works out for the bar (README, "The
icon, and the menu entry") rather than Fyne's reading, which is the
portal's color-scheme alone and drew the window light on a desktop with a
dark GTK theme and no scheme set. The tray is not governed by the choice:
it sits on the desktop's bar, not in the window.

**Three rules the sidebar screens follow, all three learned on the phone.**
A poll that found nothing new redraws nothing: the instance is re-read every
few seconds to keep a countdown honest, and a pane rebuilt under somebody's
cursor loses the click that was landing on it. A screen that has to ask
another machine says so before it starts asking, because a sleeping build
box takes seconds to answer. And the screens that fetched something of their
own — a request card, one decision out of the log — are not repainted by the
poll at all, because throwing away what somebody is reading to show them the
same thing again is the same bug wearing a hat.

**The UI loop runs on the goroutine that started the process.** Fyne's GL
driver locks the goroutine that imports it to the main OS thread, and its
loop must run there; `desktopui.Run` is called from `runShell` on the
goroutine `main` handed to `runGUI`, and nothing between them may move it —
urfave/cli runs an action on the goroutine it was called from, which is why
this holds. Run it anywhere else and the first call that has to be made on
the main thread waits for a loop that is not running on it. Closing the
window hides it rather than quitting: the tray is the application, and
quitting is what the tray's Quit is for, which tells the queue first so
that nothing opens while the windows are closing.

The rule is older than Fyne, and was learned under Wails as two hangs.
Wails locked the goroutine that imported it to the main OS thread — package
`application`'s own `init` called `runtime.LockOSThread` — and remembered
that thread. Every main-thread dispatch checked against it, and `InvokeSync`
made *from* the main thread ran its function inline rather than queueing it.
With the loop on any other goroutine that check was false forever: a nested
dispatch queued a task and then waited for a loop that was already inside the
dispatch, and nothing ran again. **Closing the last window** reached it —
`unregisterWindow` → `linuxApp.destroy` → `App.cleanup`, which dispatched —
and so did **Quit**, since `App.Quit` *was* `InvokeSync(impl.destroy)`. What
either looked like was nothing: the process alive, the front end attached,
the tray icon on the bar, every item on its menu doing nothing, and **no
approval ever shown again** — every request waiting out its timeout, a
failure closed rather than open and silent either way. It was reported as
"it hangs if I close its window" and then as Quit freezing. **Do not move
the loop off main's goroutine**, whatever the toolkit; ops.md has the
failure mode with the way to recognise it.

### The desktop is drawn with Fyne — **decision BB**

*Added 2026-12-08. Reverses decision C.*

The desktop application is Fyne, in Go, with no webview and no JavaScript.
`-tags gui` builds it, and `cmd/ladulas/gui.go` is the only file behind
that tag and the only one that imports Fyne's GL driver;
`internal/desktop` (every decision, no toolkit) and `internal/desktopui`
(the drawing, no driver) carry no tag, so `go test ./...` and the linter
cover the whole UI on Fyne's test driver with no display and no cgo. The
`gtk3` tag, `internal/gui`, the Wails dependency and the `ladulas-gtk3`
package are gone. The application ID is `nu.wetterberg.ladulas`, matching
the Android package: the Wayland `app_id`, Fyne's preferences directory,
the desktop entry's file name and `StartupWMClass`.

**What C1 bought.** One renderer for the card and the diff across the
desktop and the phones' webviews, so a request was drawn by the same
`prompt.js` on every screen that had a webview. A tray with a label and a
left click. Always-on-top popups. CSS layout, and text selection and
AT-SPI for free.

**What it cost, in practice.** A beta pin (v3.0.0-beta.5) for the life of
the project. Two main-thread hangs, closing the last window and Quit, each a
live process with a tray icon whose menu did nothing and no approval ever
shown again (above). `GTK-CRITICAL` handles from a window asked for before
`activate`, which was the ordinary state on a sealed store. A second launch
that GApplication made a *remote* instance, with a tray and no windows. GTK
4 with no API that takes an icon as bytes and no window role, so the
window's icon was the desktop entry and a tiling rule had only the title.
Three conflicting Arch packages for two webkit generations, and no prebuilt
GUI package, since a cross-compiled webview links the runner's webkit
soname. `make install` installing nothing on a box missing the webkit,
because it built `ladulas` first. About 5,200 lines of JavaScript drawn
only on the desktop — the shell, the screens, pairing, the lock panel, the
prompt and the cards. And code behind the `gui` tag that `go test` and the
linter never compiled, which once let a missing import reach a release.

**Why it is reversed**, in Hugo's words about psync's Fyne app: "It's pure
Go, no JS toolchain, and it felt more like an application than a webpage."
The seam decision Z left made it cheap: the Fyne shell is a third Go shell
on `frontend.API`, the way the terminal is (decision AK), and every
decision it needs was moved into `internal/desktop` first.

**What is lost.**

* **The shared viewer on the desktop.** The card exists in Fyne, SwiftUI,
  Compose and the terminal, and decision W is now the only contract between
  them — which is why W applies in full on the desktop, superseding its
  "the desktop is unchanged". The bundle stays for the phones' diff, and
  shrank to it (§12).
* **The tray label.** Fyne's tray has none; the icon carries a dot coloured
  by `desktop.Rank` and the menu's first item says it in words. Since step
  4 of the merge the one tray carries sync too: `ladulas gui` watches
  `ladulas-sync`'s local API as psync's tray did and folds its state into
  `desktop.Combine` as `desktop.SyncTray`, by the decided precedence — an
  approval waiting, then a sealed or unattached store, then a sync
  conflict, then a peer behind, then a soft lock, then all well. A sync
  process that is not running adds nothing: a machine without sync is not
  a machine with a problem. The sync items open **Sync**, sync's pages
  mounted in this window (`desktop.RouteSync`, `appui` drawn into the
  pane, laid out as decision AA's section says): the conflicts line opens
  its conflicts page, which also lists
  the git holds waiting for approval (decision BJ). psync's window had its
  own theme, set on the whole app, and a tray of its own; mounted, it
  draws its colour names through `kit.Theme`, the same palette it was
  copied from, its appearance choice is Ladulås's, and psync's tray is
  gone. Its preferences (`se.wetterberg.psync`: the appearance, when
  Ladulås has none, and the activity panel's toggles, under `sync-` keys)
  are copied once into the app's at the first start; its sidebar width
  went with its sidebar.
* **Screen-reader access.** Fyne has no AT-SPI.
* **Text selection in the diff.** `widget.TextGrid` cannot select; each
  file has a Copy button that copies all its rows as a unified diff.
* **Always on top on Wayland.** A popup asks for it before it is shown,
  which is `_NET_WM_STATE_ABOVE` on X11. Wayland's xdg-shell has no such
  request, so there it is a compositor rule (README has Hyprland's), and
  focus and Home's waiting list carry the request instead. Not lost on
  X11. Until 2026-12-11 a system notification announced each popup too,
  whenever the application was not in front; with a popup up that is
  nearly always, so every request arrived twice. The popup is the notice
  now. Notifications stay for what has no window of its own: an
  auto-approval said aloud (§9), a request answered elsewhere while the
  main window is hidden, and a tray action's result.

**What must not come back.**

* A webview in the desktop, or the bridge opened in a browser.
* Desktop screens in `viewer/`. The bundle is the phones' diff pane (§12).
* Card composition or parsing in `internal/desktopui`. It lays out what
  `desktop.CardOf` gives it; what a commit says is decided once, in Go,
  below it (§5).
* Fyne or cgo in `ladulasd`, the untagged `ladulas`, `internal/desktop` or
  `pkg/`. `internal/desktop/deps_test.go` checks it.
* The Fyne loop run off main's goroutine (above).
* A second approver per launch: the single-instance claim comes before the
  toolkit starts.
* A text field in a page an event rebuilds (the poll did, until decision
  CE). Forms are sheets.
* A toolkit split as a package split, as `ladulas-gtk3` was.

### Where a page keeps its buttons: the footer

*Added 2026-12-12. Extends decisions AF and BB; reverses neither.*

Every button in the window belongs to one of four places, and which one is
decided by what the button acts on, not by where there happened to be room:

* **The footer** holds what a page, an editor or a sheet does *as a
  whole*: its commit (Save, Generate a key, Accept the key, Show a PIN,
  Listen on these addresses), its way out (Cancel, Close), and the one
  destructive act on its subject (Remove server, Remove this key, Revoke
  this pairing, Refuse and forget it). It is `kit.Footer`, pinned under the
  scroll behind a hairline and opaque, so Save is in the same place
  however long the form is and however far down somebody has read. The
  arrangement is the approval popups' (the design's Popup boards): the
  primary filled and rightmost, the secondary ones to its left, the
  destructive one outlined in the danger colour at the far left and apart
  from the rest, and between them the status line — a failed save, the
  first press of a press-twice — where it is in view whatever is scrolled.
  The padding above and below is `kit.FooterPadding` everywhere; the sides
  line the buttons up with what is above them (`kit.PageMargin` on a page,
  the sheet's own inset in a sheet). A key that also presses a button is
  shown on it as a chip, and only a key the window answers to: Escape
  closes a sheet, so a sheet's Cancel or Close carries **Esc**; nothing on
  an editor page answers a key, so nothing there shows one. A sheet always
  has a footer — Close when it has no primary, Cancel when it has one or
  when it is a picker answered by choosing a row — and Fyne's own dialog
  button row, which centres its buttons, is not used.
* **The title bar** of a list page holds its one header action, the way to
  make a new entry: `addButton`, filled, with a +, worded "Add …" — Add
  key, Add rule, Add server, Add command, Add secret. A list page keeps no
  footer, because nothing on it is pending: a footer there would be a bar
  of nothing most of the time and a second place to look for Add. The
  peer page's cog is the same place for its settings (decision AF).
* **A card's foot** holds a button that acts on that card's own fields or
  switch, among several independent ones on the same page or sheet: Rename
  and Apply on the pairing sheet, the toggles on the key sheet and the
  Settings page, Join beside the PIN it joins with, Lock and Seal. A footer
  holds one page's actions; these are several things on one page, each
  finished on its own.
* **A row** holds what acts on that row: Extend and Revoke on a grant,
  Replace and Delete on a secret, Edit and Delete on a rule, Forget on a
  Vault path, and `rowAddButton` (quiet, with a +) at the foot of a list
  inside a card that it grows — Add variable, Add endpoint, Add profile,
  Add a machine.

Destructive buttons are drawn one way wherever they are
(`kit.ButtonDanger`): the page's background, the label in the danger
colour, a border tinted with it. They were solid red, which made Revoke
beside Extend, or Seal beside Lock, the loudest thing on the page.

**Every button in the window is a `kit.Button`**, in whichever of the four
places it is, so that every press answers the same way: it sinks and
springs back (the touch and feedback kit, `kit/doc.go`). The style says
what the button is for — primary, secondary, danger, plain words such as a
way back or a fold's head, a quiet tool such as a row's cog, or one of a
row of choices — and a row's actions are `Small`, the size of the stock
button they replaced, so that a row's columns stay where they were. A
footer takes kit.Buttons and gives each the style and the key chip its
place calls for. There used to be a second destructive button and a
second key chip beside the kit's: `kit.Danger`, the stock Fyne button
under a theme override inside an outlined surface, and `kit.KeyChip`
stacked over a stock button by `kit.WithKey`. They drew the same thing as
`ButtonDanger` and `Button.Key` with a flash of colour instead of a press,
and the danger colours of the two had already drifted apart; they are
gone, and the popup's Deny is the one look. `kit.Secondary`, an outlined
stock button, went the same way: the secondary is the kit's grey fill.

The same goes for the two other things that are pressed. **A Copy says it
copied where it was clicked** (`kit.CopyButton`): its icon becomes a green
tick and its label *Copied* for a moment, then both come back. The full
pairing code's Copy said so in a toast instead, at the foot of the window
and away from the click, and the others changed their label to *Copied*
for good. **A row that goes somewhere** — a folder, a server, a command, a
rule group, a profile, a choice in a picker — is a `kit.NavRow`: it tints
under the pointer, darkens when pressed, and its chevron leans towards
where it goes. A list's row keeps its own columns and its chevron in its
own column (`kit.NewListNavRow` and `kit.NavChevron`), so that a folder
row still lines up with the secret rows beside it; the hand-built
`tapRow` it replaces only washed under the pointer.

**The Secrets page** is a list with an aside of settings, the Vault address
and cache and the api:// template. Its footer appears only while what is
typed there differs from what was read, saying so, with Revert and Save.

**Add a machine** has two independent ways to pair. The footer is this
machine's side of it — Show a PIN, then Stop showing this PIN, or Stop and
Show a new PIN once a PIN is spent — and joining another machine's PIN
stays in the card with the fields it needs.

What it replaced, so that it is not drifted back into: the editors had a
footer of their own (`editorFooter`) with the status line at the bottom of
the scroll, out of sight while somebody looked at Save; the rule and
new-secret sheets put Cancel and Save in the dialog's centred button row
and every other sheet had a centred Close there with its real action
somewhere in the body; the Secrets page's Save floated under the API
endpoints card, saving two cards at once; Rules put "New rule…" under its
list while every other list put Add in its title bar; and Keys had a bare
+ there. Rejected: autosaving the Secrets settings as the mockup implies,
since an address saved a keystroke at a time is a half-typed address the
resolver tries to use; and splitting Add a machine into tabs so that each
half could have a footer, which takes the two ways in off one screen to
serve a layout rule.

**A popup or a sheet is as tall as what it holds** (2026-12-12,
`internal/desktopui/fit.go`). The size each used to be put up at, 720×744
for a popup and 600×620 for a sheet, is now the most it takes: below that
the window or the dialog is the height of its body and footer, no less than
240 (popup) or 200 (sheet), and past it the body scrolls under the footer.
What a sheet's body holds is watched, so a fold opened or a diff fetched
grows the sheet again up to the same limit. A popup is sized once, before it
is shown, and centred at that size; what opens in it afterwards scrolls
under the footer, the rule writer in the card's place included. A picker
sheet keeps the whole height, since its list scrolls by itself and has no
height to fit. What it replaced: one size for everything, so an SSH login — a title,
two facts and a footer — sat in a window sized for a commit with a diff,
two thirds of it blank. Rejected: sizing once, when the card is drawn,
which leaves a fold that opens with nowhere to go but a scroll in a window
that has room to grow.

A popup is shown only once its card is drawn and the window fitted to it
(2026-12-12). It used to be shown at its least height while the request
was read and grown when the card arrived, and on a desktop the compositor
kept the height it had mapped the window at: one frame of the whole card
squashed into 240 pixels, then the card cut off at them, footer and all.
The first diagnosis was a scale change after mapping, and the popup was
made to ask for its height again whenever it was laid out shorter than it
had asked (65f7c65); the compositor refused the asking the same way, and a
recording showed the squashed frame, which no scale change draws, so that
was taken back out. A request the daemon is slow to read is shown anyway
after two seconds, at whatever height that leaves.

A popup used to grow when a fold opened or a diff arrived, up to the same
limit, and the rule writer took the whole height. On the same desktop that
was refused too (2026-12-12): Fyne laid the taller window out, the
compositor kept the window where it was, and the footer, drawn at the
bottom of a window that was not there, was gone until the window lost
focus and the compositor said its real size. So a popup no longer grows
once it is up, and what opens in it scrolls. Do not bring growth back for
popups: there is no way to ask a compositor that keeps a mapped window's
size, short of unmapping it, and the window flickers and loses its place
and focus every time. A fold that opens with nowhere to go but a scroll,
rejected above for a window with room to grow, is what a popup has.

### The terminal is a third shell — **decision AK**

`ladulas tui` is the desktop window's job done in a terminal: it attaches to
a running daemon as an approver, draws the card the window draws, and
answers over the same socket. It is a client and nothing more, exactly as
`ladulas gui` is (decision Z) — no store, no agent socket, no key.

**It is the seam decision Z left, used.** `internal/frontend` has said since
that decision that its host "supplies a `bridge.Presenter` and nothing else",
and that a different toolkit or a terminal could be written against it. The
terminal supplies one. Everything that decides anything is on the far side:
the watching and the answering are the front end's, the card is the
`RequestView` the bridge renders, the diff was parsed in Go, and the answer
goes through `POST /api/v1/requests/{id}/answer` like the webview's — which
is what keeps the bound on a promise, the audit entry naming what was on
screen, and the refusal of a request that has since been settled in one place
instead of two. Nothing in `internal/tui` parses a commit or knows what a
scope is. A second surface answering signing requests is a second chance to
disagree about what a commit says, and the only way not to take it is to
have nothing there that could disagree.

**A Go shell calls the bridge through `frontend.API`.** It is the one typed
client every Go shell uses: one method per route in `bridge.Routes`, each a
`bridge.Call` into the session's own handler — in-process, no socket, JSON
at the rate a person reads a screen — taking and returning the bridge's
exported body and view types. An answer to a request somebody else has
already settled comes back as an error matching `bridge.ErrNoSuchRequest`,
so a shell can tell a lost race from a failure without matching a sentence.
The terminal carried a private copy of this client until the second Go shell
was planned; one copy is what keeps the two from drifting apart in what
they send. `Handler()` registers from the same table `Routes()` reports, and
`internal/frontend`'s test holds the client to that list exactly, so a route
added to the bridge without a method fails the build's tests rather than
sending a shell back to a map.

**It is not the console approver, and the distinction is the one pkg/approval
already wrote down.** `ConsoleHandler` lives inside the daemon, prompts on the
daemon's own stdin, and is what `ladulasd run` gives a box started
interactively; it offers a yes, a no and the four fixed lengths, because "a
console that grew a syntax for both would be asking somebody to spell out, in
the dark, the thing the wording is there to make plain". That sentence is
about a line-oriented prompt, and it still stands. This is a screen with a
picker on it, so it offers what the window offers: the reach and the length
of decision V, the trust note of decision X, and the diff a file at a time.
Both can be attached at once; they are two approvers with two names in the
log, `console` and `terminal`.

**And it says when nothing can arrive.** "Nothing is waiting" is not the
whole truth on a sealed instance, where nothing *can* wait — the agent
offers no keys, so a signature fails before it is a request — so a screen
sitting empty and reassuring while every commit on the machine was refused
would be wrong twice over. The lock state is on the idle screen in the
words every other surface uses, with the way out of it, which is the same
thing the window does by drawing the passphrase panel in place of its
screens (§10). A soft lock says the keys are still here and paired
approvers still answer; a state this build has no branch for says so rather
than guessing. Since decision CE the state comes off the Observe stream,
so a seal in another window is on this screen as soon as it happens (§14,
"The terminal on the stream").

**What is in a terminal that is not in the window.** The answer keys are
drawn at the bottom whatever is scrolled where, which is the same rule the
window's pinned footer follows and for the same reason: on any commit worth
reading, an answer underneath the diff means scrolling past the whole change
before you can refuse it. The colours are the sixteen ANSI ones, so red and
green are whatever the terminal's owner has decided those are, and every
coloured line says in words what the colour says. And the log goes to stderr
only when stderr is not the screen: one INFO line about attaching is enough
to put a timestamp through the middle of a card.

**The change is three screens and not one** (decision AN). The card is the
facts and a list of the files; `f` opens that list, where typing narrows it;
and one file's hunks are a screen of their own. The window folds the hunks
into the card as disclosures and this does not, for two reasons that only
show up in a terminal. A card whose length depends on the shape of the change
pushes the four facts a decision rests on off the screen on any commit worth
reading — the very thing the pinned answer line exists to prevent. And a
screen somebody is *in* is what makes `enter` usable for the answer given
most often: on the card it approves, once the card has armed (decision BT),
and while somebody is reading a change it closes the change, because a
signature is not a thing to approve by reflex. The letters still answer from
inside a change, being deliberate.

It went the other way first, and briefly: the hunks were folded into the card
behind disclosures with a cursor beside the files, `enter` toggling the one
under it. Three things were wrong at once and each alone would have been
enough. The keys that moved the cursor were `n` and `p`, which appeared in
the help table and nowhere else, while the arrow keys scrolled and
`left`/`right` moved between *waiting requests* — so on the ordinary card,
with one request waiting, every arrow key looked broken and the second file
of a change could not be reached at all. The first `enter` was spent placing
the cursor rather than opening anything, so it produced a marker beside a
file that stayed shut. And one set of keys that sometimes scrolls and
sometimes walks a cursor is two programs sharing a keyboard, which is the
thing to avoid rather than the thing to tune. **Do not put the cursor back
into the card.**

**It picks up what is already waiting**, which it did not at first: the
engine settled the set of approvers when it fanned a request out, so a
terminal started while a signature was blocking somebody's shell showed an
empty screen. That was where the fan-out kept its count and not a rule about
who may answer, and it is decision AL. The card carries the request's own
timestamp rather than the moment this screen saw it, because "waiting 0s" on
something that has been on a desktop for forty minutes is wrong about the one
number somebody uses to decide whether to hurry.

**And it can open the store.** A terminal is often the only thing in front of
somebody — an `ssh` session on a box whose window they cannot see — so the
screen that says the store is sealed is the screen that unlocks it: `u`, a
field that draws dots, and the daemon's own sentence back when the passphrase
is wrong. What is typed is held as runes and zeroed when it is sent, the
encoded body is zeroed after the call, and neither goes near the log — this
program writes no log to the screen at all. An empty passphrase is not
refused, because on an instance that enrolled "unlock at login" it is the
whole of the answer and the daemon is the one that knows (decision I). `q`
does not quit while the field is up: a passphrase may contain a q.

### The terminal's credential screens — **decision BH**

*Added 2026-12-09, step 3 of the merge.* There were four terminal programs:
`ladulas tui` on Bubble Tea v1, docat's holder TUI on v2, and ttrun's server
and client TUIs on v1. **`ladulas tui` is the one that stays, and it is drawn
with Bubble Tea v2** (`charm.land/bubbletea/v2`, lipgloss v2, bubbles v2's
text input), so the code carried over from docat needed no second toolkit
beside it. What v2 changed here is small and worth knowing when reading the
keys: a key carries its text rather than a "runes" type, a paste arrives as a
message of its own and is routed only to the fields that type (the
passphrase, the file filter, a rule field) — never read as a run of
answering letters over a card — and the alternate screen is asked for by the
view rather than as a program option.

**The credential screens are docat's rule editor**, `e` from the card or the
empty screen: the tool rules in file order, then a form over one rule with a
row per field, list fields (argv, excludes, refs) edited an element at a
time, and `where` conditions as path and globs. It is carried rather than
rewritten because its usability is the thing docat had learned — the help
line for every field, `**` only last, an empty glob refused rather than
dropped, deny marked at a glance, a rename taking the old id with it. Two
things changed on the way. **The daemon owns the rules**: every list, save,
delete and the read-only toggle is a `ControlService` call (`ToolRules`,
`SaveToolRule`, `DeleteToolRule`, `SetReadOnlyAutoApprove`), which is the
same surface the desktop's Rules page uses. `--on` reaches only the list
on another trusted machine, not the writes (decision BC, and BF's
correction in §14). And **the live check is the
daemon's**: opened over a tool card, the list marks the rules that match
that request, a new rule starts from the one "always allow this" would
save, and every change to the form asks `ToolRules` again with the rule as
a candidate — the matcher that will decide the next request like this one,
not a copy of it in the terminal that could disagree. A request settled
while the editor is open takes the check away and leaves the editor.

docat's take-over key comes too: **`T` is `TakeExecution`** (decision BE),
the pin from this machine's side, saying which agent machines heard it.
It was the first front end with a button for it. The desktop's Rules
page has one since (*2026-12-10*): "Run them here" and "Let presence
decide", the same call both ways, with the daemon's answer under them.
The phones still reach it only through remote administration
(`mobile.Core.TakeExecution`), with no button in either shell yet.

docat's `session` expiry — a rule that lived as long as its TUI — is not
carried: rules belong to `ladulasd`, which outlives every terminal, and
away mode (decision BC) already stops allow rules when nobody is here.

### The terminal's Tools pages

*Added 2026-12-12.* `t` opens the window's Tools group in the terminal:
MCP servers, Commands and Secrets as three tabs, `tab` between them. **It
is the window's reading and the window's words**: `desktop.ReadTools` is
the one set of calls both shells make before drawing a Tools page, moved
out of the window for this, and every status, column and mark is the
`internal/desktop` function the window draws — `ServerStatus`,
`SecretsIn`, `SecretStrict`, `VaultIn`, `HandedOutLine`. The routes are
the window's too (`desktop.Route`), so a folder of secrets or of Vault
paths is a place with an address, entered with `enter` and left with
`esc`, the cursor put back on the folder that was opened. Nothing in
`internal/tui` knows how a mark covers a path.

A server's or a command's row carries what the window's row does — kind,
command line or URL, status, secrets and rules — and, under it, the
references it hands over by name with the strict ones said to be, at the
configuration's Vault address, which is the one a published tool's
references resolve against (decision BP, step 5). The window shows that on
the entry's page; a terminal row has the width to say it where the list is
read. The Secrets page is one folder at a time with its Strict column,
`/` finding a secret at any depth, the Vault paths a row at the foot of
it, and at the top the resolver's address, whether Vault answers, and the
profiles.

**`s` is the Strict check.** Marking is at once; clearing asks a person
through `SetSecretStrict`, and the call waits as the window's does, the row
saying *lift asked…* until the answer. The person is often the one at this
terminal, which is an approver, so the `STRICT_LIFT` card arrives here: a
card for a lift this terminal asked for takes the screen from the Tools
pages, because somebody who has asked for a decision expects to be asked
it — the window's popup does the same — and the answer gives the pages
back. Any other card waits behind them, and the key line says one is
waiting, with `t` to go to it: the rule that a new card does not take the
screen from somebody reading one holds for somebody reading these.

**The entries are edited as forms**, the rule editor's form carried over in
its keys — a row per field, `enter` to type into one or add to a list, `a`
and `x`, `ctrl+s` to save, a question before leaving with changes — over
the calls the window's pages make (`SaveMCPServer`, `SavePublishedCommand`,
`SaveSecretsProfile`, `SetSecretsConfig` and their deletes). A server's,
a command's and a profile's page is its form, as the window's is, with the
rules written for exactly it listed under the fields and `e` to the rule
editor; the resolver's address, cache and api:// template are a form of
their own, where the window has them as cards beside the secrets, because
a terminal shows one thing at a time. **A variable is one row typed as
`NAME=value`**, the way an environment is written at a terminal, rather
than the window's two fields; one with no `=` is refused rather than
guessed at. `s` on it is the window's lock: a picker narrowed by typing
over the store's secrets, with *Write a new secret…* and *Start a Vault
reference* above them. A secret's value — written from there, or with `n`
and `v` on the Secrets page — goes through a field that draws dots and holds
runes it zeroes when it sends them, as the passphrase field does; the call
takes a string, so one copy is the garbage collector's. `m` on a server
whose `Authorization` header is in the file is *Move to secrets*, and the
value stays in the daemon. `p` on where a command may run lists the
projects this machine syncs, asked of `ladulas-sync` as the window asks it.

What the window has and this does not: *Choose a directory…*, the file
chooser, since typing a path is how a terminal names a directory; and the
card's *Make strict…* link, which belongs to the card rather than to these
pages — from a terminal, `s` on the secret's row does it.

### An answer arms before Enter can give it — **decision BT** (2026-12-12)

**Enter answers a card only once its default button has visibly filled, and
only with a key that went down after that.** The default button — Approve
once, or the confirming button of "approve for a while" — starts pale and
fills from the left over `desktop.ArmTime` (900 ms), or
`desktop.ArmTimeWarned` (1600 ms) on a card the core put a warning or a
danger on. A key-down before then answers nothing: the button shakes a few
pixels and the footer says "Enter works once the button fills" ("With a
warning, Enter waits longer" on the slower card), and the fill carries on
rather than starting again. A click is held back for `desktop.ClickGuard`
(300 ms) after the card is drawn and is an answer after that, armed or not,
because a click has to be aimed. The desktop fills once per card and does
not arm again when its window gets the focus back; the terminal does, over
`desktop.RearmTime` (400 ms), on the focus event its terminal reports,
never sooner than the sweep in progress would have. Escape, Deny and
closing the window are never delayed. A pairing is never agreed to with a
key at all: Pair is off until "*‹peer›* shows the same two fingerprints" is
ticked, the tick has the focus, and Pair takes a click.

**Why.** Before this, Enter pressed the focused button at once, as a
browser's `<button>` does — the Wails popup's behaviour, kept by the Fyne
shell (decision AN's note in `answerButton`). The popup takes the focus the
moment it appears, and a desktop that asks is a desktop somebody is typing
into: an Enter meant for a shell landed on a card that had appeared a
moment before it, and requests were approved by accident that way, more
than once. Nothing about the card was wrong; there was no moment in which
it could have been read. The times are the trade between that and never
keeping a reader waiting: a keystroke already on its way when the card
appears is within a few hundred milliseconds, and reading the four facts a
card leads with (decision W) takes longer than 900. A warned card is the one
whose words must be read, and its slower fill is the one place that says so
without another sentence.

**The desktop no longer arms again on focus** (2026-12-13). It used to,
from Fyne's `Lifecycle().SetOnEnteredForeground`, but that hook fires on
every focus change within the application as well as on coming back from
another one, and the compositor sends those freely: the fill replayed each
time the window was clicked into or out of, so the button looked as though
it never finished arming. What re-arming guarded against is mostly covered
already. The first fill covers a card that takes the focus from a shell,
and getting the focus back means clicking into the window, which is aimed.
Do not bring it back from the lifecycle hook. A re-arm that fires only when
focus comes back from another application, and not on every focus change
inside this one, would be a different proposal. The terminal keeps its
re-arm, because its focus event means what it says.

**What counts as a press.** The key going down, through Fyne's
`desktop.Keyable.KeyDown`, never `TypedKey`. GLFW's driver sends an
auto-repeat to `TypedKey` alone, so an Enter held down from before the card
appeared arrives as a stream of typed keys with no key-down, and the first
one after arming would have answered. Space is the same: Fyne's button
presses on a typed Space, and a stray Space is as likely as a stray Enter.
Every approving button in the footer takes this rule; Deny takes key-downs
too and answers them at once.

**Reduced motion.** With Fyne's own setting (`FYNE_DISABLE_ANIMATIONS`, or
`disable_animations` in Fyne's settings), nothing sweeps, shakes or sinks:
the default changes colour once, when it arms, and the footer's line is what
says an Enter was early. The arming times are the same — they are a safety
rule, not motion. The desktop environment's own "reduce motion" key is not
read; Fyne does not expose it, and a second source beside Fyne's would let
the kit's widgets and Fyne's disagree.

**After the answer.** A popup says what was decided in its footer —
"Approved once", "Approved for 15 minutes", "Paired with builder", "Denied" —
for 900 ms before it goes, and the request leaving the queue meanwhile does
not cut that short. The words are `desktop.AnsweredLine`'s.

**In the terminal.** `ladulas tui` arms the card in front the same way and
for the same times: while it arms, the approval in the footer is a bar
filling in place of its key, `[▰▰▰▱▱ approve once]`, and `enter` and `a`
answer nothing — `a` too, since a stray letter typed into the wrong window
approves as surely as a stray `enter`. The card arms when it comes to the
front, and again when the terminal reports the focus coming back. What the
terminal cannot have is the key going down: Bubble Tea is told of presses,
and an auto-repeat looks like one unless the terminal speaks the kitty
keyboard protocol and flags it. So an approving key that arrives within
700 ms of one that was ignored is taken for the same key still held down and
is ignored too; a flagged repeat never counts. The cost is that a deliberate
second press within that time of an early one is ignored, and the status
line says why. `enter` never agrees to a pairing; `a` does, once armed.

**What must not come back:** Enter or Space answering on `TypedKey`; an
approving key with no arming in front of it; a pairing agreed to by a key in
the window, or by `enter` in the terminal. The phone has no keyboard and
keeps only a touch guard.

### Home is a dashboard — **decision CC** (2026-12-14)

**The window's Home answers four questions at a glance: who is in reach,
what has been promised and for how long, what was decided just now, and
whether sync is keeping up.** The paired machines are tiles of their faces
(§7's avatar, the rounded square the phones draw), each with a pill saying
whether it can be reached, greyed out when it cannot, opening the
machine's page — and in the sidebar, the same machines carry only a dot in
that pill's colour, since the words crowded their names; "Add a machine" is the last tile and "Introduce them to
each other" (decision BV) sits in the heading. The live grants are cards,
two to a row, each with the face of the machine the promise was made to,
how long it has left — "1h 5m remaining", ticking, on a bar of how much of
it is left, amber in the last ten minutes — how often it has been used,
and Extend and Revoke; the end to the minute, and what it has covered, are
behind its title, so the cards in a row keep one height. Beside them, the
last seven decisions, newest first, each with the asking machine's face,
opening the decision. Sync's time to reconcile is a badge by the heading,
linking to the Sync page, when the window watches ladulas-sync. "Waiting
for you" is drawn only while something waits, at the top.

**Why.** Home was a column of tables: a section that said "Nothing is
waiting" on every visit, machines as rows that repeated the sidebar's, and
grants whose expiry was an RFC 1123 timestamp the reader had to subtract
the time from. None of it said whether anything was happening. Decision
AA put the machines in the sidebar rather than on Home because a side had
room for them; they are on both now, because the sidebar is a way to a
machine and Home is a picture of the set.

**What it needed from the views.** `ActivityView` and `PendingView` carry
the requester's name and fingerprint, and `GrantSummaryView` the
fingerprint of the machine it was made to (`requesterFingerprint`: the
delegate for a promise handed over, the scope's instance for one kept here)
and `createdAt`, which with `expiresAt` makes the bar. The feed, the clocks,
the badge and each grant's use count move between readings without Home
being built again — what Home lays out of the grants and the activity
(`desktop.Shape`, the poll's stamp until decision CE) leaves the decisions
and the grants' uses out — so that a new decision, a grant being used or a second
passing does not throw away the scroll position.

The uses were in the stamp until 2026-12-15, and that cost more than the
scroll position. An agent working under a grant uses it on almost every
request, so Home was built again on every poll for as long as the agent
worked, and building it parses every face and icon on the page afresh. The
window was found at 2.6 GB of Go heap after a day of that. The grant's
sheet reads its uses from the latest reading rather than from the card, so
nothing goes stale for the card not being rebuilt. Anything Home draws that
changes with ordinary use belongs with the clocks, not in the stamp.

**A face or a line icon is a bitmap, drawn once** (2026-12-15). Both were
SVG resources, and Fyne's `canvas.Image` parses an SVG resource again on
every `Refresh` just to learn its aspect ratio, and draws it again on every
`Resize` — so every page build paid a parse per face and per icon, however
often the same machine had been drawn. `kit.Raster` now draws a document
once per name and pixel size (the side in points times the screen's
scale, `kit.PixelSide`), keeps the bitmap in a cache of 512, and the face
or the `IconView` is handed the `image.Image`, which Fyne measures from its
bounds and scales on the GPU. A face's flattening (`desktop.AvatarSVG`) is
skipped too when its bitmap is already kept. **Do not hand a page's
`canvas.Image` an SVG resource for a picture that is drawn on every
build**; the icons on buttons are still resources, and are the next place
to look if the heap grows again.

**What must not come back:** a section that exists to say it is empty;
an absolute timestamp where the question is how long is left.

Since decision CD, Home also draws the hairlines between the machines, the
grants and the feed — a line across under the tiles, and one down between
the grants and the feed while they sit side by side, across when they
stack — and the grants section is headed "Grants", since it holds ended
ones too.

### Ended grants are kept for a day — **decision CD** (2026-12-14)

**A grant that runs out or is taken back moves from the store's `grants`
to `ended_grants`, with its ledger, when and how it ended, and is kept
there for a day, twelve at most.** `ListGrants` returns them beside the
live ones as `ended`, newest first; the bridge carries them as
`InstanceView.endedGrants`, each a `GrantSummaryView` with `endedAt` and
`revoked`; Home draws them under the live cards, dimmed — the face veiled,
the words muted, an empty bar, "Expired 20 min ago" or "Revoked 3 h ago"
ticking, the use count, and no buttons. The title still opens what the
promise covered.

**Why.** Grants were pruned the moment they ran out (`Vault.Grants` sweeps
them), so the list went blank exactly when somebody looked to see what a
grant had been doing, and a Home with one hour-long grant on it emptied
itself an hour later. The audit log has every grant's creation and
extension, but not its revocation as a record — that is a lifecycle line —
and not the use count it ended with, so rebuilding history from the log
would have shown ended grants with nothing done under them.

**What it cannot do.** An ended grant answers nothing: matching reads
`grants` and only `grants`, and nothing moves an ended grant back. The
retention is for showing, not for evidence — the audit log (§18) is still
the record, and twelve in a day is a glance at what just happened, not a
history.

### Decision B — mobile (**resolved: B1**)

**B1 — gomobile bind + native shells (recommended).** Go core compiled to
an xcframework consumed by a small SwiftUI app (later: .aar +
Kotlin/Jetpack Compose), hosting the shared viewer in a webview for all
rich content.
Push, Keystore/StrongBox with biometric-gated keys, key attestation,
foreground services, and notification action buttons are all boring
first-party platform features. This is the Tailscale pattern — they
shipped Gio-for-Android for four years and then rewrote exactly this way,
keeping Go for the engine. Boundary kept tiny (JSON/protobuf in `[]byte`,
callback interfaces), so the gomobile type restrictions don't bite. Cost:
a thin UI written twice, and Xcode-in-CI (later Gradle) in the toolchain —
thinner now that the viewer is shared web content.

**B2 — Gio + gio-plugins.** The only all-Go option that functions
end-to-end (FCM token, system notification, Keystore-backed storage via
`safedata`). Rejected as primary for the reasons above; also `safedata`
stores secrets but does not give hardware-resident *signing keys* or
biometric-gated key use, which §10 requires — and it has no WebView story
for the shared viewer.

### Decision C — desktop (**resolved: C1; reversed by BB, 2026-12-08**)

C1 held from 2026-08 to 2026-12-08, when decision BB (above) moved the
desktop to C2. What follows is the comparison as it was made, kept because
it was right about what each option offered and wrong about what mattered:
the webview's advantage was the shared viewer, and the phones ended up
drawing their own cards anyway (decisions O and W), leaving the desktop as
the one screen that needed a webview for it.

**C1 — Wails v3 (recommended, matches your stated preference).** Beta as
of 2026-08 (beta.0 Aug 2, beta.5 Aug 7); desktop API declared stable.
Tray-first design — tray icon with rich menus and windows attached to the
tray — is exactly the shape of an approval agent. Frontend is HTML/JS in
the platform webview — which is now doubly motivated, since the shared
viewer bundle (§12) *is* web content and renders natively here. Risk: beta
software; mitigated by the GUI being a thin shell over the library.

**C2 — Fyne v2.8.** Pure Go, stable, no JS toolchain. Weaker tray story,
Material-look widgets — and the shared viewer would need an embedded
webview anyway (Fyne has none built in), eroding its "no web tech"
advantage. Fallback if Wails v3 beta misbehaves.

### iOS without a Mac

Every stack needs Apple hardware to build for iOS; the answer is a GitHub
Actions macOS runner + fastlane once the Apple developer account exists.
The gomobile-bind architecture extends most naturally (same Go core,
SwiftUI shell, WKWebView viewer, APNs, Secure Enclave). Nothing in the
design blocks on iOS.

M6 built it, and the shape decision B1 predicted held. The binding
surface is one `Core` object, three interfaces the shell implements —
the Secure Enclave, the Keychain, and the thing that puts a request on
screen — and JSON in `[]byte` for everything structured. The webview is
served by the same `http.Handler` the desktop handed Wails until decision BB: a
`WKURLSchemeHandler` takes the method, the path and the body off a load
and hands them to the Go bridge, which is the seam M2 built and the test
that asserts the two produce the same bytes is what keeps it one bundle.

The shell is thin in the way that matters — it decides nothing — but it
is not identical to the desktop's. M6 wrote down one place: the unlock
screen is native rather than the shared bundle's unlock panel, because
both of its inputs are — the biometric sheet is the platform's, and a
passphrase field wants iOS password autofill. It calls the same core
unlock the panel would have, so what is duplicated is pixels rather than
logic.

Decision O turned that exception into the rule. The shell draws the tabs,
the home screen, the peers, the banners and the approval card, all from
the same JSON the bundle would have read, and the bundle keeps the diff
(and kept the published markdown until §6 was removed). "Thin" still means
the same thing — the shell decides nothing, verifies nothing and words
nothing — but there is more of it, and one card's worth of drawing now
exists on both sides.

Running M6 on a real phone found the shell doing one thing it decides, and
therefore should not have been: deciding what was on screen. Presenting and
dismissing a request both ignored the identifier they were handed, so a
request settling anywhere took away whatever card was up; returning to the
app reset the webview to the status pane while the request behind the card
went on waiting; and `.inactive` was treated as the app leaving, which on iOS
a notification banner, Control Centre or the screen dimming is enough to
cause. The rule the shell follows now is the one that was meant all along:
what is drawn follows the set of requests the core is waiting on, that set is
read back from the core on every return to the foreground, and `.background`
is the only transition that means the app has gone. The status pane's list of
waiting requests opens the cards it names, which is what makes one that was
navigated away from reachable at all.

The gap M6 leaves is on the *requester's* side of pairing rather than the
phone's. The phone scans, and the string a QR carries is the full pairing
code that has existed since M3; what nothing yet does is draw one. A
headless box prints the code and the command to turn it into a QR
(`qrencode -t ansiutf8 …`); the tray could render one itself, but the
viewer bundle has no dependencies by policy and a QR encoder is either a
dependency or six hundred lines. That is a decision, not an oversight,
and it is open.

## 13. Platform notes

* **Linux desktop**: primary dev target, and the only one anything has been
  run on. Unix socket agent, Secret Service keyring, and a desktop
  application drawn with Fyne behind the `gui` build tag (decision BB;
  Wails until 2026-12-08) — a client of the daemon, started by a
  `.desktop` entry rather than a unit (decision Z).
* **Headless Linux**: `ladulasd`, under a systemd user unit
  (`contrib/ladulas.service`). Starts sealed — unlocked via
  `systemd-ask-password` at service start, `ladulas unlock` over the
  control socket (§14), or the keychain where a keyring daemon exists.
  Socket activation (the ssh-tpm-agent precedent) is **intent**: the unit
  starts the daemon directly today, which is why the agent socket exists
  from start-up rather than on first connection.
* **iOS**: built (M6, M11, M12) — SwiftUI shell over the gomobile core,
  Secure Enclave P-256 keys, portable keys beside them, APNs wake-ups.
* **macOS**: sync runs, as a headless `ladulasd` under launchd (decision
  BZ): `renameatx_np` for the swap, `F_FULLFSYNC` for durability, FSEvents
  for watching, and a peer's case variant kept as a conflict on a volume
  that folds names. The desktop application, the keychain wrapping and the
  unix socket agent should work as they do on Linux; nobody has run them.
* **Windows (intent)**: named pipe takeover per §4 and DPAPI for the DEK
  are designed and unbuilt. The agent listens on unix sockets only, and
  `go-winio` is not a dependency.
* **Android (intent)**: M10. The core is already bound for gomobile and the
  keystore's per-key handle model is what a StrongBox key would use, so
  what is missing is the shell rather than the design.

## 14. Management surface: the control socket and CLI

Every instance serves a local API on unix sockets under
`$XDG_RUNTIME_DIR/ladulas/`, peer-uid-checked so only the owning account
can talk to it: the `SigningService` that `ladulas-sign` uses (§5), and a
`ControlService` that is the instance's **complete management surface**.
Everything administrative the GUI can do maps to a `ControlService` RPC,
and the `ladulas` CLI is a thin client of the same service — the GUI and
the CLI are peers, not primary and afterthought. This is what makes
headless instances first-class: a box with no display is managed by
SSHing in and running the CLI, at feature parity — or, since decision BF,
from another trusted machine over the peer channel.

### Remote administration — **decision BF**, reversing K

**A trusted machine may call another's `ControlService` over the peer
channel.** `ladulas --on <machine> <command>` (or `LADULAS_ON`) sends the
command's control calls to the local daemon with a `Ladulas-Peer`
header naming the machine; the daemon forwards each one over the
channel (`peer.Node.Administer`), and the far side serves its own
control service behind two checks: the caller's record says it is a
trusted machine in a field written at pairing (`trust.Administers`), and
the procedure is on the list in `pkg/peer/admin.go`. An agent machine
administers nothing, itself through a peer included. A call that names a
peer is never answered locally if it cannot be forwarded: running on the
wrong machine is worse than not running.

**What stays on the socket** is what the uid check meant "the person at
this machine" for: `init`, `unlock`, the keychain, generating, importing,
removing and sending keys, pairing, deciding a request as a local one
(`RequestDecision`), watching and answering approvals as a front end,
resolving an env file into the caller's hands, writing and deleting
secrets, running a command, and writing tool rules. Status, lock and
seal, listening and the tunnel, enabling keys, grants and delegations,
renaming and revoking peers, settings, reading the tool rules, secret
names, the import record and the executing holder are administered
remotely. Every forwarded call is logged on the administered machine with
the caller's name.

**Tool rules are read remotely and written only at the machine**
(*2026-12-10*). The first cut of BF put `SaveToolRule`, `DeleteToolRule`
and `SetReadOnlyAutoApprove` on the list, which contradicted decision BC:
the phone is a trusted machine, a trust record carries nothing that tells
a phone from a laptop, and so any trusted peer — a phone in a pocket
included — could plant an allow rule that then answered for every agent
machine with nobody asked. A review caught it before it was pushed. **Not
to be reintroduced** without something written at pairing that keeps the
phone out; the cost is that a headless box's rules are written over SSH
with `ladulas tui` or by hand, as its signing policy always was.

**Decision K, and what it cost.** K (2026-08-09) made the control socket
the *complete* management surface and remote administration "SSH + CLI,
never the peer channel", keeping the protocol's `admin` type reserved and
undesigned. Its worry was real for the graph AD allowed: a peer that may
approve was not thereby somebody to hand configuration to, since a phone
paired to approve for a build box should not be able to reconfigure it.
What it cost was that every headless box needed an SSH path and a shell
session for every change, and that a phone could not pin which machine
executes (decision BE) at all, having no link to the agent machines.
The tiers remove the worry rather than overruling it: every peer that may
administer is one you would hand a shell to, by the definition of the
tier, and nothing paired before the tiers is admitted. **Not to be
reintroduced:** administration admitted on the approval flags, or on
anything but the tier written at pairing — that is exactly the
"may approve, so may configure" K refused.

The surface (existing pieces from M2/M3 plus planned):

* `init` — create the store and the identity key on an instance that has
  neither. The one call besides `status` that an uninitialised instance
  answers;
* `status` — instance identity, lock state, connected peers;
* `unlock` / `lock [--seal]` — the passphrase travels over the
  uid-checked socket; the daemon derives the KEK and wipes the input.
  `unlock --stdin` reads it from a pipe instead of the terminal, which is
  a flag rather than a fallback so that a command whose input was
  redirected by accident asks rather than unlocking with whatever was
  there. `keyring enrol|forget|status` is the "unlock at login" opt-down
  of decision I, and says what it gives up before it does it — enrolling
  copies the DEK into the keychain, so it is the daemon's to do;
* pairing — `ladulas pair --listen --tier <trusted|agent|this-agent>`
  starts one and says which tier it is, which settles both sides
  (decisions AD and BF; `--intent` and AD's words are still read), and prints the PIN, the full code and each failed attempt as it
  happens, and whether the window is announced on the local network;
  `ladulas pair --join` lists the machines showing a PIN on the network
  (the `BrowsePairings` stream, held for as long as the list is up), takes
  a pick by number and asks for the PIN, and joins the address the daemon
  checked for that entry, once (decision AW); `ladulas pair --address
  <host:port> --pin <PIN>` uses one for a machine the list does not have,
  as does `--code` with the full code and no address, and declares nothing
  (decision AV). `ladulas pair <host:port> --code <ten characters>` is an
  older instance's code, for the overlap release. Either gives the terminal back once this side's user has
  answered. `ladulas pairings
  list|approve|reject|withdraw` is everything after that: a pairing does
  not expire and the command that raised it is usually gone, so the list
  is where one is found and answered. `ladulas pairings approve
  <fingerprint>` is the headless equivalent of clicking Confirm in the
  tray, and `withdraw` is the only way a pairing leaves the list without
  being answered. While sealed the verbs refuse rather than answering
  emptily, because pending pairings live in the store (§7);
* wait — hold until the store reaches a state, and exit 0 when it does.
  `unsealed` is either unlocked or soft-locked, which is the difference
  between the key being in memory and approval being available here (§10).
  It is a long poll rather than a loop for the reason the inbox is one: the
  daemon knows the moment the state changes, and anything asking every few
  seconds is a machine finding out late and saying so in a log nobody
  reads. What it is for is watching a machine that is waiting for a person
   — a script, a deploy, or an agent that has to stop and let somebody type
  a passphrase;
* `ssh-grant <destination>` — ask for a standing permission to log in to a
  server, before there is a login waiting on it (decision AO). It works out
  what the login would look like by connecting and offering keys without
  signing, prints that, and then blocks until somebody answers, with the
  signing budget rather than authentication's. The exit status is the
  answer, as `wait`'s is: 0 granted or already covered, 1 refused. It must
  run in the shell the work will happen in, because the promise is scoped
  to the session it was asked from (decision U) — which is also why it
  blocks in the foreground rather than detaching;
* `doctor` — check that the machine around the daemon can reach it:
  `SSH_AUTH_SOCK` unset or pointing at another agent, the socket answering,
  `ladulas-sign` on the `PATH`, git's `gpg.format`, `gpg.ssh.program` and
  `user.signingkey`, and whether the signing key is one the agent actually
  offers. It is a separate verb from `status` because they answer different
  questions and only one of them is the daemon's: `status` is what this
  instance *is*, and none of it can see an environment variable in somebody
  else's shell. Every fault here surfaces somewhere else in words that name
  neither Ladulås nor the cause — `ssh-add` says "could not open a
  connection to your authentication agent", `ssh` says "agent refused
  operation", git signs with a poorer prompt and says nothing at all, and a
  second agent holding the variable answers cheerfully with the wrong keys.
  Exit 1 when something is wrong, so a script or an agent can ask;
* peers — list, rename, revoke, and set directions/roles (`allow`);
* listen — `ladulas listen` says what the peer channel is bound to, what
  peers are told to dial, and every address the automatic policy passed over
  with the reason it did; `ladulas listen set <address...|auto|off>` changes
  it and `ladulas listen clear` forgets the change (decision AH). The setting
  is in the store, which puts it on this surface rather than in a unit file,
  and the change rebinds the channel rather than waiting for a restart — a
  management surface that needs a `systemctl restart` to finish a change is
  one the person reaching a box over SSH cannot use. A bind that fails puts
  the previous addresses back and says so, because the address somebody typed
  wrongly is the one they are reaching the machine through. `--peer-listen`
  on the daemon still wins over the stored setting, and the answer says so
  when it does: a stored address on an interface that has been renamed is
  exactly what needs a way back in. Answerable while sealed, where it reports
  what the policy would choose and why nothing is bound;
* keys — list, generate, import, remove, enable/disable, and the
  public half in `authorized_keys` form. `keys list` shows the keys
  paired instances lend this one under the keys it holds itself, with the
  machine each lives on and whether it can be used right now (decision N);
  `status` counts them the same way, "3 borrowed, 1 usable now". A lent key
  this instance holds a copy of says "held here too, signs locally" and is
  counted apart from both, because it is not waiting on anybody (§10). Each of
  this instance's own keys says whether it is in the secure element or
  portable, and a portable one that has been given away says so — under
  the table, by name, because "which of these are on somebody else's disk"
  is the question somebody asks after losing a machine and a column could
  only have answered it with a number;
* keys forget, promote, and `keys list --local` — the keys programs have
  parked in the agent (decision AU). `keys list` shows them in a second
  section under everything else, with the session that parked each and
  when it goes; `forget` drops one, a different word from `remove` because
  it drops a cached credential a program will park again rather than a
  private key nothing can recover; `promote` takes one into the store as
  a portable key with the `adopted` origin, asking for the store
  passphrase the way `send` does and dropping any certificate it was
  parked with. `status` and `doctor` say when there are any;
* keys send, offers, accept, refuse — giving a portable key to a paired
  peer and answering one that has arrived (decision S). `send` prints what
  it is about to do, asks for the store passphrase, and says afterwards
  whether the key went out or is queued for a peer that was not there. The
  passphrase is typed at the terminal and checked in the daemon, which is
  the division every other passphrase already has: the terminal is what can
  ask a person, and the process holding the wrapping is the only thing that
  can say whether the answer was right. Refusing keeps nothing, so there is
  no list of keys this instance turned down;
* grants — list, extend, revoke; policy — show, path, and `sign-timeout
  [duration]`, which reads the budget in force from the daemon and, given a
  length, writes it through the daemon the way the window does (§9). It was
  the one setting a window could change and a terminal could not, on the
  surface a box reached over SSH has;
* tui — attach as an approver and answer requests in this terminal
  (decision AK, §12). It is a client of a running daemon rather than a
  command that does something and exits, and it is on this surface rather
  than in the desktop binary alone: a headless box reached over SSH is
  precisely where a terminal that can read a diff and make a promise is
  worth having, and it needs no GUI toolchain to build;
* audit — tail the decision log.

**And the half a front end needs, which a command line does not**
(decision Z). The desktop application answers prompts over this socket
rather than from inside the daemon, so four things joined the surface:

* `WatchApprovals` — a server stream that *is* the registration. While it
  is open the caller is a local approver in the engine's fan-out, marked
  `LocalPrompt` like the tray window it replaces, so a soft lock takes it
  away for the same reason (§10). It carries the request as bytes rather
  than as a message, and they are **the request as this instance decided
  it** — its own parse of the commit and its own verdict on it. For a
  local request those are the bytes the digest covers. For one from a peer
  they are not, and sending the digest's bytes is what put the requester's
  verdict on the card (§5). It also carries what may be promised, and it
  carries withdrawals and the announcements an auto-approved request still
  gets. Answers come back through `AnswerApproval`, a separate unary call
  rather than the other half of a bidirectional stream, so that an answer
  is an ordinary request with an ordinary error: "settled while you were
  reading it" is a code rather than a silence. The ceiling on a promise is
  checked again here — the front end draws the bound, it does not own it.
  **Opening the stream picks up whatever is still waiting** (decision AL), so
  restarting a front end, or starting one on a box where a signature is
  blocking somebody's shell, raises the cards that are still open. And an
  answer carries the prompt's token as well as the request id (decision AM):
  the prompt is the thing being answered, and the cards on the other screens
  are withdrawn rather than handed somebody else's answer;
* `FetchRequestDiff` — the deferred diff (§5) for a front end that has no
  connection to the requester. Only a request that is on a screen right
  now can be asked about, which is the peer channel's rule word for word;
* `Reload`, because a menu item may not depend on being able to signal a
  process, and `Status` grew the instance's file locations — a front end
  started from a menu was not started with the unit's environment, so
  where the store is is the daemon's answer to give rather than a path the
  window guesses;
* `Settings` and `SetSignTimeout` — how long a signing request waits, read
  and written (§9, decision AJ). They are two calls rather than one policy
  editor on purpose: the document decides what is approved without asking,
  and a screen that could write rules would be an auto-approve rule one
  mis-click from every process running as this user. The write is bounded
  by the instance and answers with what a read would now say, so a screen
  redraws from the reply rather than polling to find out whether its own
  write took. Both are answered while the store is sealed, because the
  policy is a config file rather than store contents — and somebody who
  cannot sign yet is exactly the person asking how long the next request
  will wait.
* `RequestDecision`, `ToolRules`, `SaveToolRule`, `DeleteToolRule` and
  `SetReadOnlyAutoApprove` (§9, decision BC): a local program asking about
  a tool or a secret resolution, and the rules that answer those — the
  only rules a screen writes, and only for those two kinds. `Status`
  grew `away`. `ImportToolRules` (decision BP) puts a rule document in
  force, and `ToolRulesResponse` grew `problems` and `loaded`, then
  `problem_rows`, which name the row each problem is cleared by;
  `SignToolRules` re-signs the rules in force for the problems no row
  stands for.
  `StrictSecrets` and `SetSecretStrict` (decision BP) list and set the
  strict marks on the secrets; lifting one waits for a person. Since step 5
  they carry marks on Vault paths too, and `SeenVaultPaths` lists the
  Vault paths resolutions have read.

The audit log stays a file read even from the front end — a database
opened read-only since decision BP, a JSONL file before it — which is the
same exception it has always been, made once for the same reason.

**Authority model: possession of the unix account is the authority.**
The uid check is the whole gate — no admin password, no second authz
layer. Anyone with a shell as the user can already replace binaries and
sockets; pretending the CLI needs more auth than the shell it runs in
would be theater. The store passphrase is not a management credential
either: it unlocks key material, not the right to run `status`. While
sealed, the surface shrinks to what needs no store — `Status`,
`Unlock`, `AwaitState` and `Observe`, whose topics that need the store
say so (decision CE) — because trust records live inside the encrypted store (§10)
and there is nothing to list or mutate until the DEK is back. Before
there is a store at all it is `Status` and `Initialize`, for the same
reason one step earlier.

**One owner: the socket is the only way in** (decision L). `ladulasd`
opens `store.age`, and nothing else ever does — not the CLI, not the
desktop application, not `ladulas init`. There are no exceptions and no
`--offline` flag. The desktop application was the one standing exception
until decision Z took it away: it opened the store in its own process,
which is why L had to name it.

Three reasons, in the order they matter:

* **Nothing guards the file against two writers.** The store document is
  held whole in memory and rewritten whole on every change, with no lock
  and no compare-and-swap. Any second process that opens it while the
  daemon has it can silently discard everything the daemon has learned
  since. One owner removes that class of bug outright, and removes the
  locking protocol that would otherwise have to be designed, implemented
  and got right.
* **A fallback normalises the dangerous path.** It is why the `keys`
  verbs were written with only a direct-store path and no socket path at
  all — a defect that dogfooding found, not review — and why `grants
  list` and `grants revoke` had the same one after it: against a running,
  unlocked daemon they answered "a passphrase is needed but there is no
  terminal to ask on", which is the one answer a management command must
  never give. A rule with an escape hatch is a rule people write code
  against the wrong side of.
* **It costs nothing in security terms.** The authority model above
  makes the uid check the whole gate, so the socket is not a weaker path
  than the file; it is the same authority, exercised by the process that
  already holds the key.

What that buys, beyond the absence of a race: a read needs no passphrase,
because the daemon has already been given one — which is what makes
`ladulas keys list` work on a headless box over SSH. A write lands in the
document the daemon is serving from, so a generated key is offered by the
agent the moment it exists rather than at the next SIGHUP. And a daemon
that answers with a refusal — a sealed store — is an answer, which the
CLI passes on rather than working around by asking a person for a
passphrase nobody has given the daemon.

The recovery path when the daemon will not start is to run `ladulasd run`
in the foreground and read what it says. Failing that, the store is a
plain age file and `age`/`rage` plus the passphrase will open it. A
silent fallback is the dangerous part; an explicit flag could be added if
a real need appears, and adding one later is much easier than taking one
away.

**Creating the store is the daemon's too.** `ladulasd` starts with or
without a store: with none it comes up **uninitialised** (§10), serving
`Status` and `Initialize` and nothing else, and `ladulas init` is a
client of that RPC like every other verb. The passphrase travels over the
uid-checked socket exactly as `unlock`'s does and is wiped the same way;
the CLI's part is asking for it twice, because the CLI is the side with a
person in front of it. Afterwards the instance is unlocked and fully
serving in the same process — no restart between creating a store and
using it. This also removes a trap the unit file used to set: a daemon
that exited with "no store yet" under `Restart=on-failure` is a restart
loop, so enabling the unit before initialising was an ordering somebody
had to know about. There is no ordering now.

**Unlocking a unit that has no terminal.** `ladulasd run` starts sealed
and unseals deliberately: the keychain where one is enrolled, otherwise
the terminal if there is one, otherwise `systemd-ask-password`
(`--unlock=auto|terminal|ask-password|none`). Unprivileged, that writes
its request into `$XDG_RUNTIME_DIR/systemd/ask-password`, where
`systemd-tty-ask-password-agent --query` in an SSH session — or the
desktop's own agent — answers it. None of it is privileged, and none of
it is load-bearing: the daemon comes up either way, because a sealed
instance still answers `Status` and `Unlock`, and a daemon that refused
to start until somebody typed something would be a daemon that could not
be asked what was wrong with it.

**The asking comes after the listening.** The order is part of the
promise rather than an implementation detail: the daemon reaches its
sealed-but-serving state — both sockets open, `Status` and `Unlock`
answerable — and only then asks, however `--unlock` said to ask. Asking
first would make the prompt the only way in, so a box nobody answered
within the timeout would sit sealed with no control socket at all, and
`ladulas unlock` would be advice that could not be taken. The two routes
race deliberately and either may win: an unlock over the socket kills
the `systemd-ask-password` child still holding a prompt up, and an
answered prompt unseals a store the socket has not been asked about.
`Status` reports which prompt is standing while one is, since "sealed
with a question waiting in somebody's session" and "sealed with nothing
happening" want different things done about them.

**A sealed instance still says which machine it is.** The name and the
identity fingerprint are inside the store, so until 2026-12-11 a sealed
`Status` had neither, and the unlock screen — the one place somebody is
asked for the passphrase — showed a grey disc and "Ladulås". Both are
public: they are what the machine shows every peer it pairs with. So the
open store writes them to `face.json` beside it, rewritten when they
change, and a sealed `Status` reports them from there. It is display and
nothing else; no decision reads it, and the sealed instance still has no
key, no listener and no identity to prove.

**A verb that does not exist starts nothing, and `ladulas` on its own
starts nothing either — decision Y.** `ladulasd` alone is still the
daemon, because a unit starts it and has nothing to pass. `ladulas` alone
used to be the desktop application, or the terminal agent in a build with
no GUI in it, on the same argument about launchers; that is withdrawn, and
what it does now is print the usage.

Two things were wrong with it, and the second is why the rule is gone
rather than patched. The command-line library reaches the default command
for anything it could not match, so `ladulas pairings list`, before that
verb existed, started the desktop application, which printed a webkit
banner and then died saying an agent was already listening: a typo that
starts a GUI on a machine that may have no display, reported as a problem
with something else. Refusing positional arguments takes that away, and
the desktop application, the agent and the daemon all do — none of them
takes any, so a verb nobody has heard of gets the usage and a non-zero
exit like any other command line, and that half stands.

What refusing arguments could not fix is that the default was chosen by a
build tag. The same command line was the window here and the agent on a
box built without a GUI, so what `ladulas` did was a property of how the
binary was compiled rather than of what was typed — and the three Arch
packages ship both builds under that one name, so it was not even a
property of the machine. The binary is also the management CLI as much as
it is the application, so typing its name to find out what it does — the
thing a person does with an unfamiliar command — took over the agent
socket. The desktop application is worth exactly one word to say so, and
that word is **`gui`**: it draws a tray icon, but it also draws the
prompt, the status pane and the menus, and a verb named after one widget
read as though `ladulas tray` put an icon somewhere while something else
did the work. `gui` is what the build tag, the package and the make
target have always called it. `ladulas gui` is what the desktop entry
runs, and no future default command is worth sparing a launcher an
argument.

**Metrics and pprof are a port of their own, and the daemon's is off
until it is asked for.** Prometheus metrics and `net/http/pprof` are
served on a separate HTTP listener — `--debug-listen`, or
`LADULAS_DEBUG_ADDR` — rather than on any socket that does work. They are
unauthenticated by nature: a scrape is a GET, a heap profile is a GET, and
a password on either would be a password in a scrape configuration. What
keeps them private is the address they are bound to, which is a thing an
operator can only choose if it is a separate address. The daemon opens
none unless one is named, for two reasons that are both about it being one
process per logged-in account: a port in the default would be a port two
people on the same box fight over, and while the store is unlocked the
heap holds the data encryption key — a heap profile is a copy of the heap.
The relay defaults to `127.0.0.1:8444` instead, because it is one process
on a host somebody operates, and it says the same thing about its own
heap: what is in it is a push key and a device list. Either way a
non-loopback bind is logged as the widening it is.

**The desktop application has a debug port of its own, off by default**
— `ladulas gui --debug-listen`, or `LADULAS_GUI_DEBUG_ADDR`. It lost the
one it had with decision Z, when the flag was the instance's and the
instance moved into the daemon, and for a while it had none, on the
argument that the daemon's heap is the one worth profiling. That held
until the window itself was found at 2.6 GB of Go heap after a day, with
no way to see what was in it: `ptrace_scope` keeps a core dump out of
reach, and the process cannot be asked. It carries the Go runtime and
process collectors and pprof, nothing of the instance's. The variable is
its own so that an environment naming the daemon's address never sends
the window to contend for the same port, and it is bound only by the
launch that wins the session claim, so a second `ladulas gui` that only
hands over does not fail on the first one's port. Its heap holds no key,
but it holds what the window has drawn — cards, activity, a revealed
secret — so it is off unless named, for the same reason as the daemon's.

What the ports carry is counts and states and nothing else. No
fingerprint, no request id, no instance id, no payload: the metrics
surface is the least protected one an instance has and the one whose
output is written down and kept, so the identifying detail stays in the
audit log, which is readable by the account that owns it and by nothing
else. The daemon's counts come from watching that log rather than from a
second seam in every subsystem — every request, decision, signature,
grant and key transfer already passes through it, so the instrumentation
is wherever the audit trail is by construction — and its gauges are read
off the instance at scrape time, so a sealed store reports no key count
rather than a key count of zero. Only `ladulasd`, the relay and
`ladulas` (for the window's runtime, above) link a metrics library at all; the packages that produce the numbers expose a
seam and nothing more, so the phone, which links several of them through
gomobile, does not carry a Prometheus client for a scraper that will never
call it.

Which numbers there are, and what a change in each of them means, is
[`docs/observability.md`](observability.md); what to do about one that has
moved is [`docs/ops.md`](ops.md).

**Remote management is deliberately absent from the peer protocol.**
Managing a headless box from elsewhere means SSHing in and running the
CLI. SSH is already the authenticated, audited admin channel for that
machine — a second remote-admin authz system riding the peer channel
would double the trust surface for zero reach, since any box worth
managing is reachable over SSH by construction (it is running an SSH
agent). The `admin` request type stays reserved in the protocol (§8) in
case a real need appears — phones administering desktops, say — but it
is not designed until then.

### Observe: the window is told, not asking — **decision CE** (2026-12-15)

A front end that draws an instance has been finding out what changed by
asking for all of it again. The window read the whole instance every 4 s
while it was shown — `GET /api/v1/instance` through the bridge, a dozen
control calls and an audit-log read, JSON-encoded and decoded — so a seal
reached the screen up to 4 s late, and a reading that differed in any byte
rebuilt the page. Shortening the interval halves the latency and doubles
the cost; 300 ms, the point at which a person notices, would be thirteen
readings a second.

`ControlService.Observe` is one bidirectional stream. The client sends the
**whole set of topics** it wants (`ObserveRequest.topics`), on opening and
again whenever the set changes, and the daemon sends each topic's **whole
state** when it joins the set and again whenever it changes
(`ObserveEvent`, with a per-stream `seq`). The set is declarative rather
than add/remove deltas, so sending it again sends nothing and a confused
client fixes itself by sending it again; whole states rather than
field-level diffs, because a topic is kilobytes and a client that missed a
delta would be wrong until it reconnected. Reconnecting is starting again:
a new stream, the set, the snapshots. There are no resume tokens.

The topics are cut by what changes together, not by page: `lock` (state,
since, reason, away, the standing unlock prompt), `children`, `pending`
(the requests waiting for a person, as a list needs them — the card is
still fetched by id), `peers`, `pairings`, `keys`, `grants`, `grant_uses`
(one grant's ledger, named by `ObserveRequest.grant_id`), `endorsements`,
`activity`, `settings` and `tools`. `activity` is the one append-only
topic: the latest fifty decisions on subscribing, then only the ones
written since, without the git diff, which opening the decision fetches.

**How the daemon knows.** `internal/app` keeps a change hub (`hub.go`): a
version per topic, raised by `Touch` after whatever changed the topic's
source, and a doorbell for every open stream. A stream that is woken
compares the versions of the topics it watches with the ones it last
worked out, works the moved ones out again **in process**, from the same
sources the unary calls read, and sends each only if it is not
`proto.Equal` to what that stream last sent. `lock`, `pending` and
`children` are sent the moment they change; `grants`, `grant_uses`,
`activity` and `peers` are coalesced to one event per topic per 100 ms per
stream, which caps an agent's burst at ten events a second and is still
well inside the 300 ms. A lock transition touches every topic, because
what a topic that needs the store says depends on whether it is open.

**There was a slow tick, and it is gone.** Until every producer touched,
a topic whose producers did not was worked out again every 2 s
(`Config.ObserveSlowTick`, `DefaultObserveSlowTick`) and sent if it had
changed, which let the stream ship with only `lock` hooked and every other
topic correct but up to 2 s late. It was a migration aid and went when the
last producer was hooked (below). Do not bring it back for a new topic:
hook the topic's producer. A tick makes the topic a tick late, which for
`pending` and `children` was outside the 300 ms, and makes every stream
work out topics that did not move.

**Working a topic out must not write anything** (2026-12-16). A write of
the store touches every store topic (`changes.StoreTopics`), so a topic
whose computation writes the store works itself out again, without end,
for as long as a stream watches it. `pairings` did, from the stream's
first day until 2026-12-16: it called `Mesh` to report a count of
introductions, and `Mesh` counts nothing. It introduces every pair of
peers (decision BV) and queues the notices in the store. With a window
open the daemon re-introduced every machine to every other with a fresh
session as fast as it could rewrite the store. A phone was shown the same
machine's card over and over, each one dropped when the other side said
it held a different session. The audit log took a lifecycle line per
round, 270,000 of them in a day. Nothing read the count, and the field is
reserved. `TestObservingPairingsIntroducesNobody` holds it.

**A sealed instance answers it.** `lock`, `children` and `activity` come
from outside the store (the audit log is decision BP's file, not store
contents). A topic that needs the store sends `sealed: true` and nothing
else rather than ending the stream, so unlocking puts the real state on
the same stream; `settings` is partly answered, without the tunnel's
keys and unlock at login. It is not on the peer channel's admin list:
watching another machine's instance from this window is a feature of its
own.

**Hanging up has to be done explicitly.** Cancelling the client's context
is not enough with the HTTP/2 transport on the socket: while the request
body is open, neither the daemon nor a blocked `Receive` hears of it until
the connection closes, and the daemon's stream would sit in the hub for as
long. `localapi.Observer` — the client a front end holds, which keeps the
stream open, reconnects with a backoff and sends the set again — closes
both directions when its context ends.

**The window holds one, from the moment it starts** (2026-12-15). The
desktop (`internal/desktop`, `observe.go`) keeps a `localapi.Observer` on
the streaming control client beside its approval stream, whether or not
the window is on screen, with the global topics: `lock` and `children`
(`desktop.GlobalTopics`). An event is taken on the stream's goroutine: the
tray is redrawn from it first, then the window is handed it
(`Screen.Observed`), which puts the gate up or takes it down and rewrites
the sidebar's state line in one pass on the UI goroutine. Nothing in that
path reads the instance or builds a page: a gate going up empties the pane
under it, and the page an unlock reveals is built on the next pass, under
the fade, so the gate never waits for it. The gate needs only the store's
state, so a sealed store is gated from the stream before anything else has
arrived.

For as long as the window still polled for its pages (until the next
section's change), it asked for a reading at once after a lock event, and
the stream's word on the store's state **won over a reading's**: a reading
was a dozen calls long and could have set out before the seal the stream
had already reported, and drawing it would have taken the gate down again,
so the window overlaid the stream's state on every reading (`UI.overlay`).
The poll stopped telling the tray anything then; before, the tray learnt
the state from the window's poll, which ran only while the window was
shown, so with the window closed a seal reached the tray only when the
approval stream happened to drop. When the stream breaks, the window is
told (`Observed.Lost`); the desktop reads the state with `Status` on
attaching only while there is no stream — counted from the stream's first
`lock` event, not from its connecting, since a stream that was up but had
said nothing yet left the attach with no state and sent an open store to
the gate. `ObservedLock` carries
`passphrase_wrapping` and `keyring_enrolled` for this, as `Status` says
them, since they are what the gate offers. At debug level the window logs
each event's arrival-to-painted time per topic (`observed event painted`,
`took`), which is where a broken 300 ms budget shows first.

**Every topic is pushed, and the window polls for nothing** (2026-12-15).
Every producer touches its topic, and the window's pages draw from the
stream:

* **The store says it was written.** `keystore.Vault.OnChange` is told
  after every write of the document, which `buildCore` points at the hub;
  a write touches every topic the store holds (`storeTopics`: keys,
  grants and their uses, peers' records, pairings, endorsements, secrets,
  stored settings, and `lock` for the instance's own name). The store does
  not say what it wrote, and sixty-odd mutators saying it each would be
  sixty places to forget; a stream works out only the touched topics it
  watches and sends only those that differ, so the cost of the coarse
  touch is a few in-process listings.
* **What lives outside the store says so itself.** The engine's pending
  set (`approval.Options.OnPending`, on a request starting and stopping to
  wait), the audit log (`AuditLog.Observe`, for `activity`), the parked
  keys (their `OnEvent`, expiry included), the tool rules
  (`toolrules.Store.OnChange`), the children (`child.Options.OnChange`,
  through `App.ChildrenChanged`), the peer node (`peer.Options.OnChange`:
  a link up, down or changing path, a peer's offered keys, a phone's held
  call starting or ending, a dial that went differently from the last, a
  tunnel event — touching `peers` and `keys`, since a borrowed key is
  available while its holder is), the policy (`SetSignTimeout`,
  `SetAnnounceAutoApprovals`), unlock at login, the tunnel's events, a
  rebind, and the broker's files (the tools-configuration writes). `Reload`
  touches everything.
* **What changes with time alone is not a producer.** A grant running out,
  an ended grant leaving the list after a day, a delegation or an
  endorsement expiring: the stream that worked the topic out knows when it
  next changes by itself (`dueOf`) and works it out again then.
* **Not hooked, deliberately:** a peer's last-seen moving while it is
  online (every call moves it, and an online peer's row does not draw it),
  and the broker's files edited by hand outside the daemon, which a reload
  picks up.

The window keeps a model, not a poller. The desktop applies each event to
an instance view (`frontend.ApplyObserved`: `GET /api/v1/instance`
assembled a topic at a time from the same conversions, so a page drawn from
it says what it said) and hands the window the event with the view
(`Observed.Instance`). It watches `desktop.TopicsFor(route, shown)`: the
global topics always, and while the window is shown the window's own
(`pending`, `peers`, `keys` for the sidebar's badge, `tools` for its
counts) and the page's (`desktop.PageTopics`), sent again on every
navigation. A page names what it lays out of each topic
(`desktop.Shape`), and an event builds the page again only when that
changed (`desktop.Repaint`); otherwise it moves values in place — Home's
feed, use counts and names, the sidebar's dots and badges, the tray. The
`Stamp` field lists became the shapes, a topic at a time. Pages that own
their data (`desktop.Live` false) are never built by an event; a request
page still learns from `pending` that its card was answered elsewhere.

**What the review of the change found** (2026-12-15):

* **Topics go out lock first.** A seal touches every topic, and the stream
  sent the dirty ones in Go's map order, so a window could hear the emptied
  key or pairing list before the lock, and rebuild Home under no gate
  before putting it up: the lock waiting behind a page build, which this
  decision exists to prevent. A stream now sends dirty topics in the enum's
  order, which puts `lock` first.
* **A topic that cannot be worked out is tried again** a second later
  (`observeRetry`). It was logged and left for the next change, which a
  quiet store may never make, so the client kept whatever it last had.
* **A machine's page follows its machine.** It asked for `peers` and never
  drew them, so a machine going offline with its page open still said
  online until somebody navigated. It is live now, built again when its own
  machine's row changes (`peerShape`) and not for any other; its sheets
  still name the redraw after a write (`UI.reread`).
* **Nothing from the store outlives a seal in the window.** A hidden window
  watches only `lock` and `children`, so the rest of its model would have
  kept the keys, grants and machines it last saw through the seal. A sealed
  `lock` event empties them (`frontend.ForgetStore`), a sealed `tools`
  event clears the sidebar's counts, and hiding the window forgets what the
  page topics said, so a window shown again waits for them rather than
  laying a page out from what it saw hours ago.

**What went, and why it must not come back.** `desktop.Poller`,
`Snapshot`, `Stamp` and `PollInterval`: the window read the whole instance
every 4 s while shown, and every write asked for a reading at once
(`pollNow`). It cost a seal up to 4 s on the gate; a reading delivered
every minute with nothing having happened, because a field ticked by
itself; and Home rebuilt on every poll while an agent used a grant, which
re-parsed every face and icon on the page and was the bulk of a window
found at 2.6 GB of Go heap. With nothing reading the instance, the line
over the pane that said a reading had failed went too. The bridge's
`GET /api/v1/instance` stays, for the phone, which reads it when it is
told something moved ("The phone's core is told too", below). A page
that wants something the stream does not carry gets a topic, or a field
on one — not a timer.

**Time is absolute, on the wire and in the model** (2026-12-15). No
relative time crosses the stream or sits in the views the window draws
from: the topics carry timestamps, and `frontend.ApplyObserved` reads no
clock. Two values in the views used to be worked out against `now`: a
parked key's `Expires` was "in 4h 31m" (`bridge.LocalKeyView`), and a peer
described by when it was last here had "last seen 4m ago" in its `State`.
Kept in a model, those are wrong a minute later; worked out again on every
event, they make the same topic differ with nothing having happened, and a
page whose shape held them was built again for it — the "reading every
minute" above. Now `Expires` is the time on the clock beside `ExpiresAt`;
a peer's `State` is `trust.DescribeStateWords` — `last seen` with no age,
`trust.LastSeenWords` — and `PeerView.LastSeenAt` carries the instant,
which `PeerView.StateAt(now)` turns into "last seen 4m ago" when it is
drawn. The window says how long ago or how long left with its own clocks:
Home's every second, as before (`homeView.tick`), and any other page
registers what it says against the clock while it is built (`UI.ticking`),
which the window moves every few seconds while the page is on screen
(`pageClocks`) — a machine's state pill on Home and on its page, a parked
key's "Goes in 2h 31m." on Keys. A page with no clock starts no ticker.
`TestObserveTimePassingSendsNothing` (`internal/app`) holds the daemon to
it: every topic worked out again a second later, with a key counting down,
a grant running and a peer, sends nothing. `ladulas peers list` and
anything else that prints once still uses `trust.DescribeState`, which
says the age.

**The terminal on the stream** (2026-12-15). `ladulas tui` never read the
whole instance: it read two things, the lock state and the settings (for
"a signing request waits up to …"), through the bridge every fourth tick
of its one-second clock (`statePoll`), and once more on attaching. So a
seal in the window reached the terminal up to 4 s late, and the two reads
ran for as long as a terminal stayed open. Now it holds a
`localapi.Observer` on `NewStreamingControlClient` beside the approval
stream, and its model says what the screen on view draws
(`model.topics`): `lock` and `settings` everywhere, and `tools` as well
while the Tools pages are open. A topic event is a Bubble Tea message like
any other; `frontend.ApplyObserved` folds it into an `InstanceView` the
model keeps, and the screen draws from that. A `tools` event while the
Tools pages are up reads the pages again, so an entry or a rule written in
the window or by the CLI appears without leaving them; the pages still read
their own data, as the window's do, since the topic carries counts and
rules rather than the configuration. From the first `lock` event the stream
is the only word on the store's state, as in the window: a read that set
out before a seal is dropped, and the unlock answer does not overwrite it.
When the stream breaks the state is read once (`stateCmd`) — on the
transition, not on every reconnection attempt — and once when the approval
stream attaches while the stream is down. The one-second tick stays: it
moves the waiting clock and the arming bar, and asks the daemon nothing.
Answers, unlocking and every other write still go through the bridge
(decision AK). `statePoll` must not come back: a timer that re-reads what a
topic already pushes is the poll this decision removed, at a smaller
scale.

**The phone's core is told too** (2026-12-15). A phone's core is its own
instance, assembled out of `pkg/` in the apps' repository, and it has no
control socket for an Observe stream to run on: its management surface is
its own screen (§12). So the hub moved out of `internal/app` into
`pkg/changes` — the versions, `Touch`, `TouchStore` (what
`changes.StoreTopics` a store write moves) and `TouchAll`, the doorbell
(`Subscribe`) — and gained what a phone wants instead of a stream:
`Hub.Watch(fn, spacing)`, which calls `fn` with the topics whose versions
moved since its last call, the first change after a quiet spell at once
and a burst gathered into one call per spacing. The daemon's Observe
stream holds the same hub and is unchanged. The phone's core touches it
from the producers it shares with the daemon — `Vault.OnChange`, the
engine's `OnPending`, `AuditLog.Observe`, `peer.Options.OnChange` — and
from its own lock transitions and settings writes, and its `mobile`
package hands `Watch`'s calls to the shell as topic names
(`changes.Name`: `lock`, `grant_uses`). What the phone does not have is
the stream's per-topic states: the shell is told *which* topics moved and
reads the instance view through the bridge, which on a phone is a function
call and a JSON encode, not a dozen control calls. The topic list and the
daemon's are one enum, so a topic added for the window is one the phone
can be told about. The apps' Swift and Kotlin shells still re-read on a
3 s timer until they are moved onto the callback; that is the apps'
repository's to record.

Rejected: shortening the poll (above); one stream of everything filtered
in the client, which works out and sends topics nobody draws when "tell
the service what it wants observed" is the requirement; a server stream
per subscription, reopened on every navigation, which either re-sends the
global topics or needs a second stream for them; and field-level deltas.

## 15. Migration from 1Password

Per machine: disable the 1Password SSH agent, point `SSH_AUTH_SOCK` /
`IdentityAgent` at Ladulås, set `gpg.ssh.program = ladulas-sign` and
`user.signingkey = key::ssh-…`. Since 1Password keys are exportable,
either import them (they become desktop-resident Ladulås keys) or — better,
matching §10's philosophy — generate fresh per-device keys and rotate
GitHub/servers. Both paths supported; import eases transition, rotation is
the recommended end state. There is no second agent to proxy to during the
transition: the agent takes what a tool parks in it (decision AU), and a
key that has to be in an agent for a while is `ssh-add`ed into this one.

## 16. Security considerations

Threat model sketch (to be expanded in its own document):

* **Compromised requester (the main threat)**: a hostile headless box can
  ask for signatures with false context. Mitigations: the approver
  independently parses the payload it signs (§5 — message/author are
  provable, repo/diff labelled as requester-asserted); per-key/per-peer
  policy limits blast radius;
  audit logs on both ends; unbound/forwarded requests always prompt. One
  seam is that a policy `approve` rule or a TTL grant scopes on
  requester-asserted fields (repository, destination label, executable) — so
  a scoped auto-approve trusts the borrowing peer to describe them honestly
  for as long as it runs, and against a compromised peer that narrowing bound
  only an honest one. It is a disclosed concession, not a defended boundary
  (decision X): the note on the grant offer says what the promise takes on the
  peer's word, and the standing defence is the same as for any asserted field
  — the approver reading it, once at approval or once when the promise is
  made.
* **Hostile networks**: assumed by default — the pinned-TLS channel is the
  only trust anchor, so running over the open internet is safe in the
  cryptographic sense. The listener's unauthenticated surface is the TLS
  handshake itself; unpaired identities get no protocol access beyond the
  pairing endpoint, and only while a code is displayed. That endpoint
  allows five attempts per displayed PIN, charged at the start of each and
  shared across both proofs, leaks nothing that can be searched offline
  (decision AV), and always prompts. Anybody who can reach the port while a
  PIN is up can spend those five, which denies the pairing and is shown on
  the displaying screen; it does not get them in. Public binds are
  explicit opt-in (§7) — supported, never accidental. Since decision AW
  the LAN is *told* when a PIN is up: the window is announced over DNS-SD
  for exactly as long, which hands anybody on the link the moment to
  start spending attempts, or to race the real joiner with a PIN read off
  the screen. The first is still only a denial; the second is what the
  fingerprints on both cards are for. A forged announcement can put a
  stranger in a joiner's list under the right name, but cannot point the
  joining daemon off the link: a discovered address is dialled only if it
  is link-local or private and on the interface it was heard on.

  **With the tunnel upgrade on (decision AX) the unauthenticated surface
  grows, and it is stated rather than defended.** The long-lived tailcat
  server is reachable through its DERP region by anybody holding its
  address, and what it exposes before the TLS handshake is tailcat's own
  surface — DERP, disco, the WireGuard handshake against the pre-shared
  key, the `MEOW` that asks to be admitted — and, for an admitted client
  key, gVisor's TCP stack. The allowlist and the pre-shared key are
  defence in depth on top of an experimental stack whose security policy
  says its threat model "hasn't historically included malicious
  adversaries", and whose hall of thanks includes a remotely triggerable
  panic — in the process that also signs. If they fail, what is exposed is
  the TLS listener and its gate, exactly as with a public bind, which is
  why turning the upgrade on is described as a public exposure. Behind
  the handshake the tunnel listener's gate is narrower than the bound
  listener's: a paired or pending identity with the client key it
  offered, never anybody because a PIN is up, no pairing RPCs at all, and
  `SettlePairing` only for a pending identity (§8). **A displayed code adds
  a pairing server for its window (decision AZ)**, whose address is in the
  full code: the same tailcat surface again, admitting *any* client key up
  to eight, and behind the handshake the PIN exchange and nothing else, to
  any identity, for five minutes at most. Anybody who holds the code can
  spend the window's five attempts through it — a denial, as on the LAN,
  shown on the displaying screen as *via pairing server* — and nothing
  else, since what the PIN exchange leaks is one online guess per attempt.
* **DERP operator** (when the tunnel upgrade is on): sees both node
  public keys in every `MEOW`, both sides' addresses, and the time of
  every tunnel set-up, which is the pairing graph of upgraded pairs and
  the timing of their approvals — including desktop-to-desktop pairs that
  without the upgrade touch nothing but each other. When hole-punching
  fails it carries the traffic too, as WireGuard ciphertext around pinned
  TLS it cannot open. It can deny (drop, throttle — the public fleet's
  terms reserve withdrawing it "at any time, for any reason"), which costs
  an upgraded pair its tunnel and leaves its direct path; a pair with no
  direct path loses contact until it shares a network or pairs again. It
  cannot forge, and a region it serves cannot make this instance connect
  anywhere the region rule refuses (§11). Opt-in per instance, and like
  push relay compromise below, priced in rather than defended; a
  self-hosted DERP map moves the operator to whoever runs it.
* **Compromised Tailscale control plane** (when Tailscale is used): outer
  layer only; app-level TOFU identities survive (§7). Tailnet Lock
  optional hardening.
* **Stolen phone**: enclave keys are hardware-resident and biometric-gated
  per use; revoke the pairing from any desktop and rotate the P-256 public
  keys out of GitHub/servers. A portable key on that phone (§10, decision
  S) is a different loss and a worse one: it is bytes under the store's
  data encryption key, so what stands between a thief and the key is the
  store passphrase or the keychain item's `WhenUnlockedThisDeviceOnly`
  plus current biometric set — device security, in other words, rather
  than a secure element. Its per-use prompt is the app's own and does not
  survive the app being taken apart. Treat a stolen phone that held a
  portable key as that key having leaked, and rotate it.
* **A portable key in transit**: the transfer is inside the pinned-TLS
  peer channel between two paired identities, so the wire is the same one
  the approval protocol already trusts — and that holds through the
  tunnel, where a DERP relay may carry the packets: it relays ciphertext
  and stores nothing (decision S's premise, restated 2026-10-14, §10). What the design defends beyond
  that is misdirection and inattention rather than interception — the
  passphrase on the sending side, the explicit acceptance on the receiving
  one, an audit entry at both ends. What it cannot defend is the decision
  itself: a key sent to the wrong peer is a key that must be rotated, and
  there is no revocation to reach for.
* **Stolen desktop / disk**: store encrypted; passphrase-wrapped DEK by
  default (keychain enrollment is an explicit opt-down, §10). The
  seal-on-sleep option wipes the DEK before suspend for the
  stolen-suspended-laptop / cold-boot case.
* **Session malware (same uid, the honest limit)**: with keychain
  auto-unlock it can read the DEK out of the Secret Service in one D-Bus
  call and exfiltrate keys silently; with the passphrase default it must
  instead go through the approval engine per signature — visible,
  audited — or persist long enough to keylog the passphrase. The
  cold-start passphrase buys detection opportunity, not immunity; full
  session compromise still loses eventually (§10).
* **Push relay compromise** (when used): learns device tokens, wake timing,
  which of two kinds of thing is waiting (§11, decision S), and — since every
  signed relay call carries the caller's identity public key on the wire, even
  though the honest relay discards it after checking the signature — which
  identity wakes which registered device, i.e. the pairing graph. It cannot
  forge (only miss) notifications, and no approval content or key material ever
  crosses it; poll-on-open bounds the missed-notification damage. The metadata
  leak is the reason the wake capability (the instance id) is deliberately not
  derived from the identity key, and it is priced in rather than defended.
* **Approval fatigue**: the real long-term risk. Rich context (§5),
  scoped TTL grants instead of blanket
  auto-approves, notify-on-auto-approve, and decision X's disclosure of what a
  grant trusts are the countermeasures. Underneath them is a blunt ceiling:
  one peer may hold only so many decisions in flight at once
  (`maxDecisionsPerPeer`, M3), so a compromised requester cannot bury a real
  prompt under a flood of decoys or pour requests in until somebody taps
  approve to make them stop — past the cap it is told to back off.

Explicitly *not* defended: a fully compromised approver device (it holds
keys and approval authority by definition), and malware on the requester
with access to the user's session *at approval time* (it can race the
legitimate request — mitigated only by the approver reading the prompt).

## 17. Prior art notes

* **Krypton/Kryptonite** — phone-held SSH keys with per-op approval; QR
  pairing where the QR carries a public key and the response is sealed to
  it; time-boxed per-host grants; died with its hosted relay. Ladulås is
  roughly "Krypton without the mandatory relay".
* **Secretive** — Secure-Enclave-resident keys, per-key policy, temporary
  unlock, notify-even-when-not-asking, keys-never-move.
* **ssh-tpm-agent** — the Go agent skeleton: `ExtendedAgent` +
  `ServeAgent`, socket activation, proxy-through to a fallback agent.
* **Bitwarden SSH agent** — forwarded-requests-always-prompt; user
  complaints about context-free prompts validate §5; its push relay is the
  honest precedent for why FCM/APNs can't be fully self-hosted (§11).
* **Syncthing** — the pinned-cert TOFU trust model between symmetric
  peers over arbitrary networks.
* **Tailscale SSH check mode / Taildrop** — TTL'd re-auth grants as policy
  vocabulary; same-user restriction as an optional outer-layer pattern.
* **`ssh-add -c`** — the cautionary tale: context-free confirmation that
  OpenSSH itself calls "somewhat easy to phish".

## 18. The library boundary

The annotated tree lives in the [README](../README.md#repository-layout),
which is where somebody who has just cloned the repository looks; what
belongs here is the seam it is arranged around.

The boundary to "custom applications participating in the approval flow":
embed `identity` + `trust` + `transport` + `protocol`, implement an
`approval.Handler` (receive requests, return decisions) or submit requests
to an `approval.Engine` — both small interfaces. The daemon, the tray, the
CLI and the phone are themselves consumers of this API, which is what
keeps it honest, and `internal/app` is the assembly they share rather than
a fifth arrangement of the same parts.

**The packages in `pkg/` are public and the promise has still not been
made.** The rule this violates is a good one: a package moves out of
`internal/` once something outside the module has embedded it *and* the
shape has stopped changing, because publishing an import path costs more
to take back than to delay. Only the first half of that condition is met
here. A `gomobile` bind surface reaches nearly every package in the tree
(decision AB, §21), so the choice was to publish them or to publish a
binary framework instead — and the packages were the cheaper of the two.

So the import paths are public and the API is not. **Nothing in `pkg/`
carries a compatibility promise**: it is renamed, narrowed and re-shaped
whenever a consumer is changed alongside it, which is most weeks. What
made the old rule right is unchanged — it is only that the cost is now
paid in one known place instead of avoided. A second, independent consumer
appearing is the event that should force this paragraph to be rewritten
into a real guarantee, and until then the seam described above —
`identity` + `trust` + `transport` + `protocol` plus an
`approval.Handler` — is the part worth depending on, being the part four
programs already do.

Two seams are worth knowing about because they are what keep a metrics
library, a GUI toolkit and a webview out of the phone's build: the bridge
(§12) is one `http.Handler` every host serves, and the counting seams
(§14) are function fields and small interfaces on the packages that
produce the numbers, implemented with Prometheus only in `internal/observe`
and only linked by the two server binaries.

## 19. Decisions (resolved 2026-08-08, extended 2026-08-09)

| # | Decision | Resolution |
|---|----------|------------|
| A | Peer channel | **TLS 1.3 pinned-SPKI TOFU** (over Noise_XX, SSH transport) |
| B | Mobile stack | **gomobile bind + Kotlin/Compose shell**, shared webview viewer (over Gio + gio-plugins) |
| C | Desktop stack | **Reversed by BB (2026-12-08).** Was: **Wails v3** — Fyne v2.8 remains the fallback if the beta misbehaves |
| D | RPC layer | **connect-go** (over hand-rolled framing) |
| E | 1Password key migration | **support import and fresh keys; recommend rotation** |
| F | Project publication model | **Reversed 2026-12-07 (§6)**, with publishing itself. Was: **snapshot + live refresh**, superseded in part by Q and AP |
| G | Wake-up modes | **publisher-hosted FCM/APNs relay + opt-in Android foreground-service live connection**, on the always-present poll-on-open baseline; UnifiedPush deferred |
| H | Listener bind default | **private/tailnet by default, public interfaces opt-in** — which of them, and what gets advertised, is decision AH, revised by AR |

Added 2026-08-09:

| # | Decision | Resolution |
|---|----------|------------|
| I | Desktop cold-start unlock | **passphrase-primary**; keychain enrollment ("unlock at login") is an explicit per-instance opt-down. Rationale in §10: the approval engine gates use, the passphrase gates silent key theft — Linux/Windows keyrings are same-uid-readable |
| J | Auto-lock default | **soft-lock on suspend and session lock** (DEK retained, local approval authority suspended, remote approval keeps working); seal-on-sleep and idle timeout are config options. Mobile: biometric app unlock with passphrase fallback (1Password model) |
| K | Headless management | **Reversed by BF (2026-12-09)**: trusted machines administer each other over the peer channel. Was: **the uid-checked control socket is the complete management surface**, the CLI a thin client of it; remote administration = SSH + CLI, never the peer channel (the protocol's `admin` type stays reserved, undesigned) |
| L | Who opens the store | **`ladulasd` and nothing else, with no exceptions** — the CLI and the GUI reach an instance only over the control socket, `ladulas init` included. Replaces the daemon-first/store-fallback rule; no `--offline` flag. Rationale in §14 |
| M | How long a pairing lasts | **the code expires and the pairing does not.** `trust.CodeValidity` keeps its five minutes, its single use and its five attempts (what the code is and how an attempt is counted are decision AV's, since 2026-10-14); everything after the code has been proved is a pending pairing in the encrypted store on both sides, answered locally and reconciled with the peer whenever either can reach the other. Withdrawal propagates by the side that still holds an entry asking, not by a tombstone. Rationale in §7 |
| N | The keys paired peers offer | **remembered, in the store, public halves only.** What a holder offers is written down as it is learned — label, algorithm, fingerprint, comment, which peer, when it was last confirmed — so an unreachable holder's keys stay listed and legible instead of vanishing. A successful refresh replaces what is remembered about that peer; a holder that could not be asked leaves it alone; revoking a peer drops it. The agent socket advertises only what can sign; every surface a person reads shows the rest with its availability and its last-seen. Qualified by decision T on both halves of "what can sign": which keys their holder offers to an agent at all, and what reachable means for a holder that collects. Rationale in §10 |
| O | Where the phone's UI is drawn | **the shell draws, the webview keeps the documents.** On iOS the chrome and the approval card are SwiftUI reading the same `/api/v1` JSON the bundle reads; the diff behind a commit and published markdown stay in the shared bundle, which is what a webview is for (the published markdown went with §6 on 2026-12-07; the diff is what is left). Accepted cost: the request card exists twice. Desktop and Android are unchanged. Deployment target rises to iOS 26 (Liquid Glass). **2026-12-08**: with the desktop in Fyne (decision BB) the bundle is only the diff pane. Rationale in §12 |
| P | Where a TTL grant lives | **follow the key.** A grant over a key the requester holds is **delegated**: a signed, scoped, expiring artifact the requester applies itself, so "approve for an hour" works with the phone asleep. A grant over a key held in an approver's Secure Enclave cannot be delegated and is unchanged — the private half never moves, so the holder is in the loop per signature whatever anyone decided. Delegated use is **reported back** and shown grouped under the grant. Supersedes the 2026-08-08 "TTL grants live approver-side" resolution for the first case only. Which case a request is, is the door it came through — a peer asking for a decision holds the key, a peer sending the bytes does not — and *not* whether the approver holds a copy, which was the implementation until 2026-08-13 and kept every promise about a portable key both machines hold. Rationale in §9 |
| Q | How published projects reach an approver | **Reversed 2026-12-07 (§6):** project publishing and the doc browser are removed, and a project's documentation will reach an approver through a sync replica instead. What follows is the decision as it stood. **published is a state, and an approver pulls what it looks at.** A project is marked published on the requester and nothing is sent; an approver lists projects, browses directories with pagination and a filter, searches by filename, and fetches files on demand — keeping what it has actually opened, content-addressed, so a page it has read stays readable offline. Replaces the push half of decision F. A project nobody has opened is not readable offline, which is the price of never shipping a tree. Rationale in §6 |

Added 2026-08-11:

| # | Decision | Resolution |
|---|----------|------------|
| R | How far into the doc browser the shell draws | **Reversed 2026-12-07 (§6)**: there is no doc browser for the shell to draw. The one idiom it introduced that outlives it is technical detail behind an (i), which decision W's card uses. What follows is the decision as it stood. **the webview keeps one document, and nothing around it.** On iOS the project list, the directories, the filename search and the provenance are SwiftUI reading the same `/api/v1/projects/*` JSON, and the bundle is opened one page at a time in a document-only mode; a link inside a page is handed back to the shell and becomes a screen rather than a navigation inside the webview. Two things follow, both stated in §6: a listing is asked for with `only=readable`, so a phone is shown what it can open and the core reads on when filtering empties a page; and the repository's path, remote, branch and commit move behind an (i) rather than sitting above every reader. Extends decision O; desktop is unchanged and still draws the greyed-out row with its reason |
| S | Portable keys, and whether key material may travel | **a key whose private half is in the store is a key that can be handed over, once, on purpose.** Every instance can generate or import one, the phone included, where it sits beside the enclave keys rather than replacing them — a key that already exists, or has to outlive the device, cannot be an enclave key, and the alternative to holding it here is holding it in a password manager. Transfer is inside the pinned-TLS peer channel, with the store passphrase re-entered on the sending side, an explicit acceptance on the receiving side, an audit entry at both, and a record on the sender of where the key went. Portable-key signatures on mobile prompt through LocalAuthentication, which is the app's promise rather than the enclave's, and is stated as such. Qualifies the "private keys never move" half of §2: using a key still never moves it. Rationale in §10 |

Added 2026-08-12:

| # | Decision | Resolution |
|---|----------|------------|
| T | Which keys an agent offers, and whether a phone's are among them | **the holder decides per key, and a holder that can be woken counts as reachable.** Every key carries one setting for whether it belongs in an agent's identity list; it is kept beside the key, travels with the public half to whoever borrows it, and is advertising rather than permission — a key with it off signs whenever something names it. A holder that cannot be dialled announces what it offers instead of waiting to be asked, and its keys are advertised while it is polling or has a wake-up route, because the sign request that follows is parked and pushed like an approval. For ssh authentication that push is load-bearing rather than an optimization: sshd's `LoginGraceTime` gives the whole login about two minutes, so a holder with no route is not advertised at all. Qualifies decision N; rationale in §4 |
| U | What a prompt calls the asker, and what a timed approval covers | **the session, named after what runs it.** The program at the socket is a helper — `ssh`, `ladulas-sign` — and is the same one whoever ran it, so a prompt that named it said nothing and a grant scoped to it would be no narrower than one scoped to the machine. The session is the discriminator: an editor that spawns its own subprocesses is one session, a terminal window is another. A prompt shows the session's name and the walk up to it (`git ← zsh ← kitty`), and a grant is scoped to the session, so "approve for an hour" means Emacs, or this window, and not the box. A request with no local process behind it is unscoped exactly as before. Rejected: the calling executable, which does not distinguish the cases anybody cares about, and walking the tree to its root, which on a real desktop names the window manager or whatever launched the terminal. Rationale in §9 |

Added 2026-08-13:

| # | Decision | Resolution |
|---|----------|------------|
| V | How far a timed approval reaches, and how long it runs | **two questions, and the approver answers both.** The prompt offers the two reaches, worded as the promise they would make — the session the request came from (decision U), or the machine it came from — and then a length on a clock, bounded by the longest length the policy offers. The four fixed lengths remain as suggestions worth one tap and are no longer the whole of what may be agreed to. An answer that says nothing about reach means the session, which is the narrower. The machine-wide promise is a scope with the session taken out of it, which is the shape a promise made where there was no session to name has always had — so nothing on the wire changed, a delegate running older code applies one correctly, and no stored grant changes meaning. A length past the bound is refused rather than approved without its promise, and the request stays waiting. Rejected: four more ready-made buttons for the wider promise, which on a phone is eight paragraphs of hyphenated text where the decision should be; and an unbounded picker, which would let anything that can reach the bridge mint a promise of its own length. The console approver keeps the four lengths and the session. Rationale in §9 |
| W | What an approval card leads with | **the four facts a person can check: what is being asked, on what, by which program on which machine, and with which key.** The kind-specific card under it carries verdicts rather than the material they were reached from — "a host this machine has connected to before", "not bound to this host" — and everything else moves behind an (i) on the summary card: fingerprints, host keys, digests, algorithms, pids, session numbers, the process chain, and a commit's tree, parents, extra headers, committer and remote URL. Nothing is dropped, because each of those is the answer to a question asked after the fact; putting them back on the card is not the fix for wanting to read them. The generic rendered detail list is drawn only for a kind with no card of its own, having been drawn under every card and repeating it fact for fact. On the commit card the same rule removes a subject drawn three times: the card carries the message body, split off in Go so that no renderer decides where a subject ends, and a commit that is only a subject shows no message block at all. Extends decisions O and R, and the (i) is the same idiom R gave the doc browser. Desktop is unchanged — **superseded by BB (2026-12-08)**: W applies in full on the desktop. Rationale in §12 |

Added 2026-08-14:

| # | Decision | Resolution |
|---|----------|------------|
| X | That a grant's scope can rest on requester-asserted context, and what to do about it | **disclose the trust, do not strike the field.** A grant or a policy `approve` rule matches on the repository a commit claims, the destination it names and the calling executable — none of them proven the way the signed bytes are (§5), and for a borrowed-key request all of them the requester's word. Striking them would take the scoped grant, an approval-fatigue countermeasure (§16), away with them; and the concession is real anyway, since a scoped auto-approve already trusts that peer with that key for that class, and the narrowing only ever bound an honest peer. `session_id` in a scope is the same shape already accepted (decision U). So the resolution is transparency at the point the promise is made: where "approve for a while" is offered for a request from another machine, the offer carries a note naming what the promise would take on the peer's word, with the fuller account behind a disclosure — a person weighs an asserted field once when approving, and a timed promise spends that judgement ahead of time, so the surface says so first. Disclosure, not proof: the honest limit is §16's, a compromised requester at approval time defended only by the reading, and a promise is that reading made early. Separately resolved and closed outright, having no fatigue trade-off: an SSH auth grant now pins the host key proven in the signed payload (`destination_fingerprint`), not the asserted destination label or the requester's `Bound` flag. Rationale in §9 |

Added 2026-08-15:

| # | Decision | Resolution |
|---|----------|------------|
| Y | What `ladulas` with no arguments does | **prints the usage, and starts nothing.** It used to run a default command chosen by a build tag — the desktop application where the GUI was compiled in, the terminal agent where it was not — so the same command line did different things on two machines, and the three Arch packages ship both builds under the one name. The binary is the management CLI as much as it is the desktop application, so the reflex of typing a command's name to see what it does took over the agent socket instead of answering. `ladulas gui` and `ladulas agent` each say which one is wanted, and the desktop entry runs the former, so nothing that starts a program by itself loses anything. The verb is `gui` and not `tray`, renamed with the decision: the tray icon is one of the things the desktop application draws, alongside the prompt window, the status pane and the menus, and `gui` is what the build tag, the package and the make target already call it. `ladulasd` keeps its `run` default, where a unit is the only caller and there is one thing to start. Does not replace the refusal of positional arguments introduced with it: `NoArguments` still stands, because a default command remains where the parser sends what it could not match, and the root action gives an unknown verb the usage and a non-zero exit rather than the library's "No help topic for". Rationale in §14 |

Added 2026-08-15:

| # | Decision | Resolution |
|---|----------|------------|
| Z | Whether the desktop application is an instance | **it is a client, and the daemon is the instance.** `ladulas gui` opened the store, served the agent socket, ran the approval engine and held the data encryption key, with a window on top; so it collided with `ladulasd` over the agent socket — the two units declared `Conflicts=` and a desktop had to pick one — and a webkit crash took the SSH agent, the peer links and the unlocked store down with it. It now holds a `bridge.Session` and nothing else: prompts arrive on `ControlService.WatchApprovals`, answers go back through `AnswerApproval`, and the keys, the engine and the sockets stay in the one process that owns them, which is what decision L has always said and what the tray was the standing exception to. Three things follow. The store key and the portable private keys no longer share an address space with a browser engine rendering commit messages and diffs written by whoever asked for the signature — a renderer bug is no longer a key-exfiltration bug, though a compromised front end can still approve, because it is the approver. `systemctl --user restart ladulas` no longer takes the window with it, and the window no longer takes the agent with it; the front end reattaches on its own, and says on the tray while it is not attached. And the doc browser, the diff fetch and the reload had to become RPCs, because the front end has no store to read and no peer channel to ask down. What it costs: a request in flight when the front end dies loses that approver rather than surviving a restart, and the desktop is one more process to have running. **`ladulas-tray.service` is deleted with it** — a GUI is an application rather than a service, and the unit was pulled in by `graphical-session.target`, which most sessions never reach, so it sat enabled and never started with no error anywhere. `contrib/ladulas.desktop` replaces it, installed both as a menu entry and into `/etc/xdg/autostart`. Rejected: serving the viewer's own JSON API over the control socket and making the desktop a webview proxy, which is a smaller diff and a second management surface on the socket — the exact thing decision L exists to prevent. Rationale in §12 and §14 |

Added 2026-08-18:

| # | Decision | Resolution |
|---|----------|------------|
| AA | What the desktop application looks like | **one window with a sidebar, and requests as queued popups.** The letters A–Z are spent; this is the next one and the sequence carries on with two. The window is the phone's app in a window: Home, Keys, Activity and Documents (until §6 was removed) are its tabs over the same `/api/v1/instance` JSON, the paired machines are entries in the sidebar rather than a list on the home screen — a side has room for them and a tab bar does not — and "This phone" becomes Settings at the bottom. It replaced three windows and no application: one long five-second-repainted pane of tables reached from a tray item, a second window for the doc browser, a third for the passphrase, and **a new window every time an item was clicked**, so a few clicks left a pile of identical windows each polling the daemon and none of them was "the Ladulås window". Requests stay windows and become popups that queue: one on screen at a time, centred, above the others, the next one starting when the one in front closes — because two overlapping always-on-top prompts is a decision made in whatever order the compositor happened to stack them. What is waiting is listed on Home too, which is where a popup closed by accident is answered from. Closing the window does not quit the application: the tray is the application, and `Quit` is on its menu. Both of those froze on GTK 4 until the loop was moved onto the goroutine that started the process — Wails compares every main-thread dispatch against the thread its own `init` locked, so a loop running anywhere else deadlocks the moment one main-thread call makes another, which is what both `App.cleanup` and `App.Quit` do. A live process with a tray icon whose every item does nothing, and no way for any approval to be shown again. Rationale in §12; the failure mode is in ops.md |

Added 2026-08-19:

| # | Decision | Resolution |
|---|----------|------------|
| AB | Whether the packages a mobile core binds are public | **they are, and nothing about them is promised.** A phone is a full Ladulås node — a keystore, an agent, an approval engine, a peer link and the viewer bundle — and not a client of one, so a `gomobile` bind surface reaches very nearly everything that is not the desktop. Seventeen packages are in `pkg/` rather than `internal/` for that reason alone, and not one of them carries a compatibility guarantee; the shell that binds them, and the version pin naming the commit it was built from, belong to the consumer, and this module depends on nothing of theirs. Rejected: building `Mobile.xcframework` here and publishing it as a versioned binary artifact, which would have kept every package `internal/`. It puts a macOS runner in the middle of this repository's release path, and it makes every change a consumer needs wait on a release of this module before anything can be built against it at all. Two things follow. Nothing here compiles the bind surface, so a change that breaks `gomobile`'s type rules is green here and fails where it is bound. And `pkg/` is a published import path, which §18 would rather it were not. **Corrected 2026-10-16:** the first of those was wrong — `gomobile` binds only the consumer's own bind surface, which reaches `pkg/` through ordinary Go, so `pkg/` has no type rules to break. What a phone does need from `pkg/` is that it compiles for the phone platforms and links nothing desktop-only unless asked, and `internal/phonebuild` checks both. Rationale in §21 |
| AC | What a peer's "nobody to ask" counts as | **a report, not a decision: first *decision* wins.** An answer of `NO_APPROVER` from a paired peer goes where an approver that could not be reached goes — the request is denied only once every eligible approver has gone that way, and the prompts that are up stay up. It qualifies §2's "first response wins", which was flat and wrong in one case that turned out to be ordinary: a peer runs this same engine, and one with no approver of its own answers instantly because nothing was asked of anybody, so it won every race against a desktop prompt waiting on a person. An instance paired to a box like that had every signature and every SSH login denied, deterministically, with the peer's name on the refusal — pairing had removed the only way to get an answer instead of adding a second one. Narrow deliberately: only `NO_APPROVER`, only from a peer, and never an approval. A peer's timeout means somebody was asked and did not answer; a policy denial, a hard rule and a human saying no are decisions and settle the request as they always did. Rejected: excluding a peer with no approver from the eligible set up front, which is cheaper but needs the peer to keep advertising a fact that changes when somebody closes a laptop lid, and would still need this rule for the moment in between. Rationale in §9; the report is in `bugs/` |
| AD | Who decides what a pairing is for | **Intents reversed by BF (2026-12-09)**: the same answer, on the same screen, now names a tier. Was: **the side displaying the code, once, for both sides.** `ladulas pair --listen --intent approver\|requester\|mutual` — an approver for this instance, an instance to approve for, or both — and the side that uses the code declares nothing: it is shown the sentence on its own confirmation and either agrees to that pairing or does not. Each record is that one answer and its mirror, because a peer that may ask us to approve is a peer we approve for. It replaces two independent declarations, one per side, each defaulting to "both", with nothing making them agree and neither side ever shown what the other had chosen — which is how an instance came to record "may approve for me" about a box with nobody at it and hand decision AC its veto. The intent is required rather than defaulted: guessing here is the thing being fixed. Changing what a pairing is for means removing the peer and pairing again, which is a limit and is meant to be one; `ladulas peers allow` still edits a record for somebody who knows exactly what they are doing. On the wire the joining side's direction fields are reserved rather than reused, and the answer it gets carries the intent it is agreeing to. Rationale in §7 |
| AE | Where the pairing QR comes from | **a Go dependency, drawn by the bridge.** `rsc.io/qr` encodes and this repository renders the matrix to SVG, served on `/api/v1/pairings/qr` the way `pkg/avatar` serves a face — so the viewer bundle keeps its no-dependencies rule, which its own tests assert, and the phone gets the picture for nothing by being the other host of the same handler. It settles open question 6, which had been "the viewer takes its first dependency, or somebody writes an encoder, or `qrencode` stays the documented step" since M3, with the phone able to read a QR nothing here could draw. `qrencode` stays the documented step for a headless box, where the terminal's pixels are not Ladulås's to choose. The one response the bridge serves `no-store`: the string behind the picture is a five-minute single-use secret. **2026-12-08**: the SVG route went with the viewer's pairing screen (§12); the Fyne window draws `bridge.QRImage`'s bitmap from the same encoder. Rejected: writing the encoder, which is Reed–Solomon over GF(256) plus four tables to be got exactly right, against a dependency that is 700 lines, unchanged since 2015 and read in an afternoon |
| AF | Where a screen puts what it can start, and what it can take apart | **an icon in the pane's title bar, and a modal sheet behind it.** A screen in this window lists what is true; a form is neither a fact nor a list, and a screen that leads with one is a screen whose first line is not what somebody opened it for — the Keys pane greeted a reader with an empty text box above the keys they had come to look at, and the peer screen kept the pairing's own facts and the button that ends it below everything the peer is *for*. So: a **+** on Keys opens "make a new key", a **cog** on a machine opens the pairing and the way to end it, and both are `dialog` elements shown with `showModal`. Three things come with that and none of them is decoration. Escape closes a sheet and the window behind it is inert while one is up, neither of which this bundle has to implement. A sheet lives outside the pane, so the four-second poll cannot repaint a box somebody is typing into — which is what took the Keys screen out of the redrawn set when the form was on it, and what puts it back now the form is not (decision AA). And a sheet is thrown away when it closes, so reopening one starts again, which is the right answer for a form and would be the wrong one for a screen. The rule it sets: what a screen can *do* goes in the title bar, what a screen *is* stays in the pane, and a text field is never drawn into a screen the poll repaints. Rejected: a disclosure inside the pane, which is the same box on the same screen one click further away; and a route of its own per form, which the shell can carry — a fingerprint is base64 and the router takes everything after the first slash as the identifier, so `peer/<fp>/settings` is a peer named `<fp>/settings`. Extends decision AA; the sheets were `ui.sheet` in the viewer bundle, and are `internal/desktopui`'s since decision BB. Since 2026-12-12 the + is a labelled Add key like every list page's, and a sheet's actions are in its footer (§12, "Where a page keeps its buttons"). Rationale in §12 |
| AG | Where a TTL grant lives when several machines hold the key | **it travels with the key, signed by it.** Decision P follows the key and has two branches; a portable key held by several instances (decision S) falls through both — the requester holds no copy so nothing is delegated, and the private half has very much moved so the hardware branch's reasoning does not apply. The promise stayed on the machine that made it and every borrowed signature woke it, which is the cost decision P exists to remove. An **endorsement** is a holder's signed statement that one named requester may borrow one named key within a scope until a time, and any other holder of that key honours it. Two signatures, each closing a hole the other does not: **the key's** (SSHSIG, namespace `endorsement@ladulas`) proves the issuer held the key, so the promise adds no authority — a holder promises only what it could do itself, and an approver holding no copy cannot write a cheque on somebody else's key; **the issuer's identity key's** says which holder, because the receiving side honours one only from a peer it would have taken a live approval from. Possession-only was rejected: a key sold with an old laptop, or shared with a colleague, would make every holder an approver for every other with nobody having decided it. The security argument is then one sentence — an endorsement can produce no outcome that a live conversation with the same approver could not have produced, and what it removes is the round trip rather than the trust decision. Three checks at the point of spending: the requester against the identity the channel authenticated and never against the message, the scope by the same `covers()` a grant uses, and the expiry against **this** instance's own `grant_ttl_options` maximum, which is a ceiling nobody else can raise. **The asymmetry is the design.** The promise travels with the requester, which is the only road that works when the issuer and the acting holder are never awake at once; the retraction never does — the requester is precisely the party with no reason to stop presenting one — so it is pushed and gossiped between holders, honoured from any holder of the key whatever the trust records say, and remembered until its target would have expired. Honouring a retraction nobody wanted costs a prompt; ignoring one that was meant costs a signature. And an endorsement is **published** to every holder this instance knows of as well as carried — not because publishing is what makes it work, but because a promise nobody was told about is one a holder will keep and cannot see, and a promise nobody can see is a promise nobody can retract; the holders that could not be told are named on the grant rather than smoothed over. Extends decision P and qualifies decision V's wording, which now has to say the promise reaches anywhere the key is held. Rationale in §9 |

Added 2026-08-21:

| # | Decision | Resolution |
|---|----------|------------|
| AH | Which addresses the peer channel binds, which it advertises, and who may change them | **one tier, chosen not swept; a name in front of a tailnet address; and a stored setting the control socket writes.** The automatic policy bound every private and tailnet address on the machine and loopback besides, and advertised the same list to every peer that paired. On a desktop with Docker and libvirt that is fourteen listeners, eleven of which nothing can reach, and fourteen addresses in every peer's trust record — of which the one that mattered was somewhere in the middle and the last one was the dialler's own loopback. It now takes the best tier present — tailnet, else other private, else loopback — after skipping interfaces that are up but not running (IFF_UP outlives a container runtime's bridge and IFF_RUNNING does not) and interfaces whose *name* belongs to a runtime or a hypervisor. The name test is a guess about a string and is admitted as one: `br-` with the hyphen is Docker's per-network bridge while a real `br0` is left alone, and every address passed over is reported with the rule that ate it, because a listener missing from where somebody expected it has to be a question with an answer. **Bind and advertise become two lists**, since what a socket was opened on is a fact about this machine and what a peer is told to dial is an instruction to another one: a tailnet address is advertised under its node name first, found by asking the resolver and confirming the answer forward, with the address behind it for a peer whose MagicDNS is off; and loopback is advertised only by an instance that has nothing else. Three related repairs on the dialling side, all from the same evening: an address answering with **our own** identity is an address on this machine and is skipped rather than reported as the peer being an impostor; the failure reported when every address fails is the most informative rather than the last, which was the worst by construction; and an identity mismatch prints a pin against a pin, having printed an SSH fingerprint against a pin, which reads as the two ends disagreeing about how to hash a key. Management is `ladulas listen`, keeping its setting in the store because the control socket is the whole management surface (decision K) and rebinding the channel on the spot, with the previous addresses restored if the new ones cannot be bound; `--peer-listen` still outranks it, deliberately, as the way back into a machine whose stored address no longer exists. Rejected: binding every tier and letting the dialler sort it out, which is what this replaced and what made a peer's stored list mostly unreachable; stripping loopback from the advertisement without the dialler's self check, which leaves every already-paired peer holding one; and reading the node name from tailscaled's LocalAPI, which is a dependency and a socket permission for a string the resolver already has. Qualifies decision H, whose "sensible default to decide" this is. Rationale in §8; the report is in `bugs/` |

Added 2026-08-25:

| # | Decision | Resolution |
|---|----------|------------|
| AI | What `ladulas-sign` does with a command line git did not build | **answers it, rather than passing it to `ssh-keygen`.** Everything not a `-Y sign` request was handed over unchanged, which is the promise §5 makes and is right for the ones git makes — `-Y find-principals` and `-Y verify` on every `git log --show-signature`. It is wrong for the ones a person makes, because `ssh-keygen` with no operation flag does not print usage: it *generates a key*. So `ladulas-sign -h` opened a prompt to write a new private key into `~/.ssh`, and `-help`, which getopt reads as `-h -e -l -p`, opened one to change the passphrase on an existing key — a program whose whole purpose is that no key is used without somebody approving it, offering to write one because somebody asked it what it was. The discriminator is `-Y` itself: every invocation git makes of `gpg.ssh.program` names an operation, verified against git 2.55 by logging the argv of both signing arrangements, the key file and the `key::` literal, through sign, `--show-signature` and `%GK`. Without one, the usage is printed — exit 0 for a help request, exit 1 and a sentence naming what was refused for anything else. Rejected: enumerating `ssh-keygen`'s action-selecting flags and refusing only the key-generating shapes, which is a list to keep in step with another project's getopt and misclassifies every flag OpenSSH adds after this is written; and intercepting `-h` alone, which leaves `-help` and `-v` opening the same prompts. What is given up is using `ladulas-sign` as a general `ssh-keygen` stand-in, which it never was — it is a `gpg.ssh.program`, and the fallback is still every command line git builds. Rationale in §5; the report is in `bugs/` |

Added 2026-09-01:

| # | Decision | Resolution |
|---|----------|------------|
| AJ | How long a signing request waits, and who may change it | **an hour, and one field on the control socket.** It was five minutes, and five minutes is the length that fails whenever the phone is in a pocket: long enough to walk to the kitchen, not long enough to be in a meeting or in another room. The two costs are not symmetric — a budget that is too long costs a terminal somebody has walked away from, and one that is too short costs the commit, because git aborts and the work is repeated and the person answering is punished for having been elsewhere. Nothing counts at the requester's end (`ssh-keygen` and git block happily), so the only clock is this one. SSH authentication keeps its ~90 s and must: sshd is counting, and a budget past `LoginGraceTime` is a login that fails after the person answered it. **Two numbers elsewhere are the same number** and moved with it — a request collected out of an inbox by a phone was capped at fifteen minutes, which never bit against five and would have been the shorter of the two against an hour, taking the prompt off the phone while the requester still waited; and the approval-wait histogram's last bucket was 300 s, so every request that ran the clock out would have piled into `+Inf` together. **The budget is also the one setting a surface may change**, through `Settings` and `SetSignTimeout` on the control socket: the desktop's Settings screen draws it from the instance view with the bounds the instance will accept (at least 30 s, at most a day, refused rather than trimmed), the daemon re-reads the document before writing so a hand edit waiting for a reload is adopted rather than reverted, and requests already waiting keep the budget they started under, because a clock that jumps under somebody reading a diff is not a clock. Rejected: a policy editor on the socket, which is what "let the screen change the policy" would grow into — the document decides what is approved *without asking*, so a screen that could write rules is an auto-approve rule one mis-click from every process running as this user, where a number deciding how long somebody has to answer cannot approve anything by itself. Also rejected: bounding the document. A hand-edited `policy.json` stays unbounded, because somebody editing the file has said what they mean. Rationale in §9 |
| AK | Whether a terminal can be a front end | **it is the third shell on the seam decision Z left.** `ladulas tui` attaches to a running daemon as an approver, draws the same `RequestView` the window draws, and answers through the same `POST /api/v1/requests/{id}/answer` — so the bound on a promise, the audit entry naming what was on screen, and the refusal of a request settled elsewhere all stay in one place. Nothing in `internal/tui` parses a commit or knows what a scope is; a second surface answering signing requests is a second chance to disagree about what a commit says, and having nothing there that could disagree is the only way not to take it. **It is not the console approver**, and the distinction is the one `pkg/approval` already wrote down: `ConsoleHandler` is inside the daemon on the daemon's stdin and offers a yes, a no and four fixed lengths, because a line-oriented prompt asked to express a reach and a clock is asking somebody to spell out in the dark the thing the wording exists to make plain. This is a screen with a picker on it, so it offers the whole of decision V, decision X's trust note, and the diff a file at a time. Both may be attached at once, as `console` and `terminal`. Three things a terminal decides for itself: the answer keys are drawn at the bottom whatever is scrolled where (the window's pinned-footer rule, for its reason — an answer underneath the diff means scrolling past the whole change before you can refuse it); the change is read on screens of its own rather than folded into the card (decision AN); and the palette is the sixteen ANSI colours, so red and green are whatever the terminal's owner decided, with every coloured line saying in words what the colour says. The log goes to stderr only when stderr is not the screen. The verb is `tui` rather than `approve` because answering is the first thing it does rather than the only thing it will do — the window it is modelled on grew a status pane, a key list and an activity log around this same seam. It also unlocks the store, because a terminal is often the only surface in front of somebody and a sealed instance is the state where an empty screen is most misleading. **It shipped unable to see a request raised before it started**, which decision AL then fixed. Rationale in §12 |

| AL | Whether an approver that arrives late may answer a request already waiting | **it may, and the set is no longer fixed when the request goes out.** The engine settled the eligible approvers as it fanned a request out and never looked again, so a front end that attached a second later was one it would not ask: a signature blocking a terminal could only be answered by something that happened to be running already, and `ssh` in, start the terminal approver, and the screen was empty while `git commit` hung. **That was never a rule about authority.** The question has been asked of this machine, a front end is authorised by the socket it is on (§14, "possession of the unix account is the authority"), and a late arrival can answer nothing an earlier one could not — the deadline stays the request's, the answer is signed and logged the same way, and the card is drawn from the same bytes (`Display`, §5). It was where the fan-out kept its count. So an approver that registers is offered everything still waiting, and so is a local prompt the moment a soft lock is lifted from one, which is the same event: a set of approvers becoming eligible. **The count is the part this decision is careful about.** `prompt` denies with `NO_APPROVER` once every approver it asked has gone, and decision AC is the bug that lived in exactly that arithmetic — a peer with nobody to ask reported instantly, won every race, and vetoed every signature on the machine. The denominator therefore moves under a lock rather than being a `len()` in the loop, is re-read on each pass, and grows only through the one function that also refuses three things: a request that has been settled, a request whose context has finished, and an approver already asked. The eligibility test itself is shared with the fan-out's rather than copied, so a request from a peer cannot reach another peer through this door and a soft lock cannot be walked around by attaching. Results are sent with a `select` on the request's context, because a joiner may find a channel sized for the approvers asked up front already full and a blocking send would leak the goroutine for the life of the process. What surfaces get for free: a request joined this way carries its own `created_at`, so a card says how long the thing has really been waiting instead of how long this screen has been looking at it. Rejected: parking local requests the way the peer inbox parks them for a phone (§8), which is a second mechanism for the same idea and would have the front end poll for what the engine can hand it. Qualifies decision Z's "restarting the front end does not re-raise it", which is withdrawn. Rationale in §9 |

| AM | What an answer on the control socket names | **the prompt, not the request.** Two front ends attached at once are two approvers and both are asked (decision Z), so one request id names two cards on two screens. `AnswerApproval` carried only the id, so the daemon delivered the answer to every prompt waiting under it: both approvers' `Decide` returned with it, neither reached the branch that sends `WITHDRAWN`, and the desktop's popup went on asking after the terminal had answered and the commit had been signed. **The withdrawal machinery was never broken** — the engine cancels the losers on the first decision and a cancelled approver takes its own card down — it just never ran, because nobody lost. So the daemon mints a token per card, sends it on the `ApprovalPrompt`, and the front end echoes it back; the answer settles that one prompt and the rest are cancelled and withdrawn as they always were. Rejected: matching on the approver id, which two terminals share by default and which would have made the fix work on a desktop-plus-terminal pair and not on two terminals; and broadcasting `WITHDRAWN` to every prompt after an answer, which fixes the symptom by sending the answering front end a withdrawal it is expected to ignore because its card happens to be gone already — correct only by an accident of ordering. A front end that sends no token is answered the old way, which is right when it is the only one attached and cannot be got right when it is not, so it says so in the log. Not found by a test for a year because one attached front end is the case every test had; the reproduction attaches two that share a name. Rationale in §9 |

| AO | How an SSH login gets an approval that is not racing the server's clock | **it is asked for beforehand, as a request that can only be answered with a length.** An SSH login is the one operation here with somebody else's clock on it: sshd closes the connection after `LoginGraceTime`, two minutes by default and not ours to set, so decision AJ gives authentication ~90 s and must — a budget past the grace period is a login that fails after the person answered it. That is fine when the approver is at the keyboard and hopeless when it is a phone in a pocket, which is the case the wake-up path (§11) exists for. `ladulas ssh-grant <destination>` moves the question off that clock instead of trying to lengthen it, which cannot be done from this side: nothing is holding a handshake open, so the request takes the **signing** budget and the answer has as long as a commit signature does. What it produces is an ordinary grant, and the logins afterwards fall under it by the ordinary path. **It has to connect to the server, and that is the load-bearing part.** A grant's scope is matched for strict equality against what the login derives (`covers`), and two of those fields are facts about the server rather than about us: which key it accepts — with several in the agent, guessing wrong is the ordinary case — and the user name ssh's own configuration resolves to. So the command asks, using RFC 4252 §7's query form: a public key offered with `has_signature` false, answered with `SSH_MSG_USERAUTH_PK_OK`, which is what ssh itself does and needs no signature and therefore no approval. A promise built on a guess is not a weaker promise but one that silently covers nothing, and its failure mode is a grant sitting in the list looking like it should have worked. **The host key is checked against known_hosts and an unknown host is refused**, not shown to somebody to decide about: the fingerprint learned here becomes the scope, so a probe that accepted any key would let a machine in the middle name itself as a grant's destination. What makes the remaining assertion safe is the other end — the promise is spent only against a host key proven inside a real login's signed payload (decision X), so a wrong fingerprint yields a promise covering *no* login rather than the wrong one. It can never widen anything; what it costs is the approver's understanding of which host they agreed to, which is why the card shows the label only beside the fingerprint. Three consequences. The request wears `REQUEST_KIND_SSH_AUTH` and is marked `grant_only` rather than taking a kind of its own, because a scope pins the kind and a kind of its own would mint a promise that could never cover the login it was made for. There is no plain approval on the card — a yes with no length attached would settle it having authorized nothing — so the answer routes refuse one and leave the request waiting, and every surface draws the lengths without an Approve button. And it is **local only**, by hard rule: one arriving over the peer channel would be a peer naming a host key of its choosing to mint a promise over a key it borrows, and a peer wanting a standing promise asks for one at a prompt as it always did. Rejected: raising the SSH budget past `LoginGraceTime`, which buys nothing the far end will wait for; and letting the caller name the promise's length, which decision V already settled — `--for` is a suggestion put one tap in front of the approver, dropped in silence when it exceeds this instance's own maximum, because a length trimmed to fit is not the promise anybody asked for. Qualifies decision AJ, which now has three budgets rather than two. Rationale in §9 |

| AN | How a change is read in the terminal, and what `enter` means | **three screens, and `enter` is the answer on one of them.** The card is the facts and a list of the files it touches; `f` opens that list, where every printable key narrows it and `esc` is the only way out; and one file's hunks are a screen of their own, left with `enter`. The window folds the hunks into the card behind disclosures and this deliberately does not, for two reasons that only appear in a terminal. A card whose length follows the shape of the change pushes the four facts a decision rests on (decision W) off the screen on any commit worth reading, which is the same failure the pinned answer line exists to prevent — here the card is the same length whether the commit touched one file or thirty. And a screen somebody is *in* is what makes `enter` safe as the answer given most often: on the card it approves, in a change it closes the change. The letters keep answering from inside a change, being deliberate rather than reflexive; having to come back to the card to refuse something you have just read would be its own small insult. **It went the other way first, and the way it failed is the argument.** The hunks were disclosures in the card with a cursor beside the files and `enter` toggling the one under it. The cursor moved on `n` and `p`, which were in the help table and nowhere else, while the arrows scrolled and `left`/`right` moved between waiting requests — so with one request waiting, which is the ordinary case, every arrow key appeared dead and the second file of a change was unreachable. The first `enter` was spent placing the cursor instead of opening anything, producing a marker beside a file that stayed shut. Widening the cursor's keys to the arrows fixed the reachability and left the real problem: one set of keys that sometimes scrolls and sometimes walks a cursor is two programs sharing a keyboard. Rejected, therefore: tuning the cursor's key bindings, which is what the first repair was. Also rejected: `enter` approving on every screen, which is a one-keystroke approval under the thumb of somebody scrolling through code they are still reading. Extends decision AK. Rationale in §12 |

Added 2026-09-03:

| # | Decision | Resolution |
|---|----------|------------|
| AP | How documentation reaches an approver, and what "published" costs the machine that published it | **Reversed 2026-12-07 (§6):** project publishing and the doc browser are removed, and a project's documentation will reach an approver through a sync replica instead. What follows is the decision as it stood. **per file kind, and markdown is the one that is pushed.** A file over the per-file cap is served cut short at a line ending rather than refused, and says so — the cap bounds what a machine sends, not what a reader may see, and refusing made this repository's own design authority unopenable and then invisible (§6). Decision Q made publishing a state rather than an action, and an approver reads what it opens: a project nobody has opened is not readable offline at all. That is still the right rule for most of a repository, and this does not overturn it — it narrows the set it applies to. A doc set is small, it is what an approver actually reads, and fetching it a page at a time down a link to somebody's laptop is why browsing is slow enough to be worth avoiding. So a kind now carries three separate answers rather than one: whether its contents may be **served** at all, which is the question `servable` used to answer alone; how they are **distributed**, pull or push; and what **versions** are kept of them, none, the commits that touched the file, or those plus the working-tree states since the last commit. The default policy is markdown — served, pushed, snapshotted — and nothing else served, which is exactly what this instance did before. **The objection decision Q raised is answered rather than overruled, and the difference matters.** Q superseded decision F because F paid for offline browsing by shipping every doc set to every approver whether or not anybody would ever open one; `pkg/project/cache.go` states the rule as "nothing is here because somebody might want it". What is pushed here is the documentation kinds, bounded by the approver's cache budget; a repository full of Go files does not become a repository that mirrors itself onto every phone that approves for it, and **that is what must not be reintroduced** — a policy that pushes a source kind, or a default that pushes whatever it finds, is decision F again with a new spelling. The rail is that turning a kind on is one act and pushing it is a second, and a kind arrives pull-only. **The version half is why the watcher is affordable.** Only a snapshotted kind needs a filesystem watch, and inotify is not recursive: a watch over the pushed kinds is a watch over a doc set, while a watch over the tree is a watch over somebody's `node_modules`. A served kind that is not snapshotted costs nothing until it is asked for, which is the normal case. Rejected: **a single global switch** for eager publishing, which is decision F with a flag in front of it and no way to say that documentation and source are different things. Rejected: **bounding the push by bytes alone** rather than by kind, which is a ceiling and not a principle — it makes the answer to "why is my phone full" depend on what somebody committed this week, and it still ships whatever fits. Rejected: **per-project opt-in**, which puts the reader in charge of a decision the publisher's file kinds already answer, and leaves an unfollowed project as slow as it was. Supersedes the part of decision Q that made *every* kind pull-only; the rest of Q stands, including that a listing is wider than what is served (§6) and that provenance travels with an answer. Rationale in §6 |

Added 2026-09-04:

| # | Decision | Resolution |
|---|----------|------------|
| AQ | Whether where a peer can be dialled is ever written again after the pairing | **it is, every time the two are in contact anyway, and the peer's own word replaces the list.** A trust record kept the addresses the peer advertised at the moment of pairing and nothing ever rewrote them, so the record was a photograph of one moment on one network: a tailnet number resolved wrongly during a boot was carried for good (§8), a machine that later began advertising its LAN address stayed dialled over the tailnet alone, and a list pruned of docker bridges on the peer stayed a dozen long here. The only repair was `peers forget` and pair again, which is a human ceremony spent on bookkeeping. **There is no new RPC.** The list rides on calls that are already made: an approver says it on every presence heartbeat, the stream a requester holds open to it; a requester says it as it opens that stream, the one time an approver — which only ever dials a requester back, for documentation — hears from it; and a requester says it on every `FetchPending`, because a phone holds no stream and is dialled by nobody, and the poll is the one call it reliably makes (§3). Three rules. An empty list says nothing and changes nothing — nothing arriving over the wire empties a record, and an instance with its channel off is not thereby forgotten. The address this instance is reaching the peer on right now stays on the list whether or not the peer names it, for the reason a pairing puts the dialled address first: reaching a machine is better evidence than being told about it, and a typed address through a forwarded port is one the peer does not know it has. (Since 2026-10-14 that rule is for **direct dials only**: a peer reached over a path that is not an address has said nothing about its addresses by being reached, the address from before it is marked unverified rather than kept, and only a direct `host:port` is ever written into the list, from a pairing or a beat. §8, "A path is not an address".) And the record is rewritten only when the set differs — order is the first attempt's, and not news. **What this cannot widen:** the peer is authenticated by the channel and can only rewrite its own record's dial list, and every address on it is still dialled with the peer's identity pinned, so the most a peer can do is send this instance's connection attempts somewhere that will not authenticate as it — which advertising an address at pairing already let it do. Rejected: an address-refresh RPC, which is a call nobody makes at the moment it would matter and which a phone could not receive at all; and a refresh only on reconnect, which leaves an approver that changes networks under a held stream unheard until the stream breaks for some other reason — the heartbeat was already carrying a name, and carries a handful of strings as cheaply. Rationale in §8 |
| AR | Whether a tailnet takes the local network out of the default bind | **it does not: the tailnet and the local network are bound and advertised together, tailnet first, and loopback only by a machine that has neither.** Decision AH made them two tiers and bound only the better one present, because a peer holding both addresses spent its reconnections on the one that could not work from where it was. That was right about the reconnections and wrong about what a default is for. The default is what a machine does before anybody has configured anything, which is to say during bootstrap — and a tailnet is the component most likely to be absent at exactly that moment: down, or half up while NetworkManager and tailscaled settle the link, or not installed yet on the machine being paired. With the tailnet alone bound, such a machine advertised nothing a phone on the same Wi-Fi could reach, although the LAN address was up and typed in, and the way out was `ladulas listen set`, which is configuration in the way of the step that exists to avoid it. The flakiness was observed here often enough to count as the normal case. Meanwhile the cost AH was paying for has been paid on the dialling side: the address that last worked is tried alone for three consecutive failures before the rest of the record gets a turn (§8), so a phone away from home does not charge a dial timeout for the LAN address on every round, and a sweep that does reach it reports the most informative failure rather than the last. The `tier` field's `tailnet` and `private` values are gone rather than aliased, since either would read as a claim that the other kind was left out; the one value is `local`, and `ladulas listen` says which of the two the bound list actually holds. Rejected: keeping one tier and asking people to add the LAN address by hand, which is what this replaces; binding both and advertising the tailnet only, which leaves the bootstrap exactly where it was because pairing works off the advertised list; and bringing loopback back beside them, which is the part of the pre-AH list that made peers dial themselves and is the part of AH that stands. Qualifies decision AH; the interface rules and the two-list rule are unchanged. Rationale in §8 |
| AS | Which of the daemon's settings a window may change, and which stay command lines | **anything the daemon stores and already serves a write RPC for, and nothing it was started with.** The settings screen had one number on it (decision AJ) and the CLI had `listen set`, `publish --auto`, `unlock-at-login` and half of `keys` — on a daemon whose whole premise is that somebody is sitting in front of the window, and where the case for each was the same: the tailnet is down and the phone on the Wi-Fi cannot reach this machine, and the way out was a command to remember. The line is drawn by *who owns the value*. A setting kept in the store and changed through the control socket — where the channel listens, whether documentation is published unasked (until §6 was removed), whether the keychain opens the store at login, the signing budget, what the agent offers — is the daemon's, is already validated by the daemon, and takes effect without a restart; a screen for it is a form over a call that exists. A startup flag — `--data-dir`, `--socket`, `--log-level`, `--no-keyring`, the suspend and idle hooks — is the process's, is read once, and belongs to whatever starts the process; a screen that appeared to change one would be writing a unit file it does not own, or lying. The policy document stays out on decision AJ's grounds, which this does not reopen: none of the settings here decides an approval. Two of them cost something the screen has to say before the button: enrolling the keychain hands an unsealed store to anybody logged in as this user (decision I), and a public bind is a consent the flag already required. Importing a key stays a command line for decision AF's reason — a file to pick and a passphrase to type into a webview — and so does anything that takes a policy rule as input. Rejected: a settings screen that mirrors `ladulasd --help`, which is a screen full of fields that do nothing until a restart nobody is told about; and leaving the stored settings on the CLI because the CLI is where they were, which is the state this replaces. The phones inherit the routes through the bridge and wire them when their shells have a settings screen to put them on. Rationale in §12 |

Added 2026-09-15:

| # | Decision | Resolution |
|---|----------|------------|
| AT | Which holder signs when several hold the key, and what happens when that one cannot | **dialled before collecting, and a holder that reports rather than decides sends the request to the next one.** A key on more than one machine is decision S's ordinary shape, and `RemoteSign` asked exactly one of them: the first linked holder, else a collecting one. That choice is kept and is structural rather than a guess about the far end — a live link is a holder that can be asked now, a phone has to be woken and may open the app in an hour. What is added is the fallback, and it is decision AC's rule one layer up: a holder that cannot be reached, and a holder whose engine answers `NO_APPROVER` because nothing was asked of anybody, have both reported on themselves rather than decided the request, so the next holder is asked. Without it a connected holder that was sealed, or whose window had been closed, failed the signature *as though somebody had refused it* — `signRemotely` treated every non-approval alike — while another machine holding the same key sat awake and was never asked. **A denial, a policy refusal, a hard rule and a timeout are decisions and settle it.** The first three because a requester that asks on until somebody says yes is shopping for an answer, which is the one thing this must never do; the timeout because somebody *was* asked, and the budget the next holder would need is the budget that just went. That the two fallback cases are both instant is what makes the rule affordable: neither spends any part of an ssh login's ninety seconds (decision AJ). Rejected: racing every holder and taking the first answer, the way the approval fan-out does (§2). It reads as the obvious symmetry and is not one — an approval fan-out produces a decision while a holder produces the *signature*, so racing wakes a phone for every request a desktop could have answered, splits decision P's standing grants across holders so a grant silently covers half the traffic, and can leave two valid signatures over one payload. Also rejected: preferring a holder that advertises itself as unlocked with an approver attached, which is the idea decision AC turned down for the fan-out and fails here for the same reason — the claim is stale by the time it is used, and the fallback is needed for the gap regardless. Which is the point: the ordering does not have to be clever, because the recovery is. **Superseded in part by BY (2026-12-14):** every holder is asked at once; what settles it stands. Rationale in §10 |

Added 2026-09-29:

| # | Decision | Resolution |
|---|----------|------------|
| AU | What the agent does with a key a program asks it to add | **it parks it: held in memory for as long as the adder asked, never in the store, never lent, and signed with unasked only by the session that parked it.** A parked key is a credential Ladulås is holding, not a key it manages — `ssh-add`'s key, or the twelve-hour certificate Teleport's `tsh` pushes into whatever `SSH_AUTH_SOCK` names on every login — and the refusal that used to meet it was right about the store's keys and wrong about the box: a policy about key management applied to something that is not key management, failing with a bare wire byte that named nothing, fatal for the whole of `tsh`, and fixable only per tool at the cost of a capability each. The lifetime and confirm constraints are honoured, the certificate's own validity counts as a lifetime, `Remove` and `RemoveAll` drop parked keys and leave managed ones standing, sealing drops them all, a soft lock keeps them and suspends the one convenience, and the set is capped at sixty-four. The adding session signs without a prompt because asking it is theatre — it has the bytes — and any other session is asked, which defends against neighbours on the box and nothing more; a deny rule and the forwarded-agent rule still win. They are never sent, by construction: not in the store, so not offered to peers, not resolved by `RemoteSign`, refused by class by `SendKey`. `keys list` gains a second section with who parked each key, `forget` and `promote` are the verbs, the desktop gets the section and a one-press forget with no sidebar count, and `AUDIT_EVENT_KEY_LOCAL` covers added, expired, forgotten and promoted. Promotion writes the private half into the store under a fourth origin, `adopted`, behind the store passphrase and without the certificate. Rejected: proxying unknown keys to a second agent, which §4 used to float and which solves the error while giving up the point of having one agent; keeping the refusal, which concedes Ladulås cannot be the only agent on a working machine; and storing what arrives, which puts twelve-hour credentials in a backed-up store. Qualifies §4's mutation bullet; bounded by decisions S and T. Rationale in §10 |

Added 2026-10-14:

| # | Decision | Resolution |
|---|----------|------------|
| AV | What the code a person types is, and what proves it | **a six-digit PIN, proved with CPace and never with an HMAC.** CPace per draft-irtf-cfrg-cpace-21 (CPACE-RISTR255-SHA512, the draft's §10.4 key confirmation), written in `internal/cpace` on `gtank/ristretto255` and tested on the draft's vectors, run inside the pinned TLS channel by two new RPCs, `PairStart` and `PairFinish`. The listener is the initiator and the joiner the responder, so the joiner commits its tag before it receives anything key-derived and the listener verifies it before answering; both identity keys go into CI, joiner first; the associated data carries `ladulas-pairing-v2` and a direction; the listener mints the session id; both rounds must come from one TLS identity; what the joiner says about itself is read only after its tag verifies. An attempt is charged when round one is accepted and refunded only on a verified confirmation, so an unfinished round counts; one counter of five per window covers the PIN and the older proof, and in-flight exchanges are capped by what is left. The displaying side shows each failed attempt with its source, and offers a new PIN when they are spent. For one release the window also holds an independent ten-character secret for older joiners, the full code stays at version 1 with the PIN as a new field, and a joiner holding a PIN never calls the older `Pair` — an unimplemented `PairStart` is a hard failure that names a possible impostor. A spent window answers late joiners "another machine used this code" until it would have expired. Supersedes decision M's *mechanism* — the ten characters, the HMAC proof and the fifty-bit bound — and leaves M's two halves exactly as they were. Rejected: keeping the ten characters and the HMAC (a code, not a PIN, and the PIN is the point); SPAKE2 (needs nothing-up-my-sleeve constants, and the Go implementation is unmaintained); vendoring `the-sarge/cpace` (unreviewed, and a newer Go than the module's); and above all an HMAC keyed with the PIN on any path, including a fallback for older listeners, because twenty bits of HMAC is an offline search of milliseconds. Rationale in §7 |
| AW | How a joining machine finds the one showing a PIN | **it picks it from a DNS-SD list while both screens are open, and dials the one address the list checked for it.** `_ladulas-pair._tcp` through `github.com/brutella/dnssd` v1.2.14, carried patched as `internal/dnssd` so that its responder answers and its browser asks on the chosen interfaces only (upstream answers queries on every interface whatever `Config.Ifaces` says, which put the name, port and tag in reach of anything on `docker0` while a PIN was up), in `internal/discovery` and reached from `pkg/peer` only through `PairingAnnouncer`. Announced only while a pairing window's PIN is on screen, withdrawn with goodbyes when it is spent, abandoned, replaced or answered and when the node closes; on the interfaces with a bound peer address (every eligible one on an explicit wildcard), minus container and VM interfaces, the tailnet and loopback; instance name as the DNS-SD name, a neutral `ladulas-<random>` host per window, the bound link-local and private addresses, TXT `v=2` and a random session tag that de-duplicates the list and is never a PAKE input. Browsed only while a `BrowsePairings` stream is open — the desktop screen holds one through a lease its polls renew, `ladulas pair --join` for as long as it is listing — and forgotten when nobody is; sealing closes it. The PIN is shown once the probe has settled the name, up to three seconds, and announce and withdraw are serialised per node so a stale withdraw cannot take down a newer window's announcement. A result is listed only if it was heard on an eligible interface (the browse is confined to those, and each answer is checked again on `IfaceName`) and has an address that is link-local or private and inside that interface's subnet; one row per window, every row sharing a name with another flagged as a duplicate and never chosen between. A join names the entry; the daemon resolves it to its one address when the join starts and makes one PIN exchange there, over direct TCP. Phones neither browse nor announce: they pair by the QR, whose identity key a list cannot carry. Supersedes the resolved "mDNS/Bonjour discovery lands with the mobile milestone" and §8's plan for the phone to find `desktop.local`. Rejected: Syncthing-style custom announcements (a port of our own, invisible to standard tools); `grandcat/zeroconf` and its fork (answer on any interface, goodbyes that evict Avahi's host records); `hashicorp/mdns` (no goodbye, no probing, no live browse); Avahi over D-Bus (needs the system bus, announces into `docker0` and `tailscale0`); announcing for as long as the daemon runs, which tells the whole LAN about the box all day for the minute a pairing needs; and listing every address an entry carries, which turns one press into a PIN sprayed at as many addresses as an attacker cares to put in a record. Rationale in §7 |
| AX | Whether two paired instances may reach each other through a NAT traversal layer, and on what terms | **yes, as an upgrade both sides opt into, with the same pinned TLS inside it and the direct path kept as the fallback; this step builds the listening half, and decision AY the dialling half.** The tunnel is [tailcat](https://github.com/tailscale/tailcat) pinned at `main` `52fbad3` (2026-10-07) for its `AllowClient` hook, `KeySet`, `DisconnectClient` and `Server.PeerKey`, which raises the module's `go` line to 1.27.1. **The tunnel never authenticates anybody**: every connection through it is decision A1's TLS 1.3 handshake pinned to the identity key, the tailcat keys (a server node key, a client node key and a pre-shared key per instance, generated once into the encrypted store) decide only who reaches that handshake, and `pkg/transport` asserts X25519MLKEM768 so that the post-quantum claim rests on the TLS rather than on tailcat's pre-shared key. **Opt-in per instance and described as a public exposure** in decision H's sense: `ladulas tunnel on`, `SetTunnel`, or the desktop's switch, each with the daemon's two sentences beside it — what it exposes, and what the DERP operator learns. **Capability rides AQ's carriers** as `TunnelOffer` (versions of ours, server address, client key): `WatchRequest`, every `PresenceEvent`, `FetchPendingResponse`, pairing's `PairRequest`/`PairResponse` and `PairFinishRequest`/`PairFinishResponse`, and `FetchPendingRequest` for a phone that has no other way back. Absent changes nothing, empty versions withdraws (and a build without tailcat or with the upgrade off sends that form on every carrier), a withdrawal from a peer that never offered is not written, the record is written on change only, the offer is kept on the pending pairing too, and an offer no beat has confirmed for fourteen days or that direct contacts without one have contradicted for ten minutes stops being raised — **except for a peer with no direct address**, whose tunnel is the only carrier of the next offer. **The allowlist** is the client keys of the trust records and pending pairings, rebuilt at every server start, changed for free (`KeySet`), with revoke, decline and withdraw removing the key and dropping the client. **The tunnel listener has its own gate**: a paired or pending identity arriving with the client key it offered, never anybody because a pairing window is open, no pairing RPCs, `SettlePairing` only for a pending identity, and `RemoteAddr` shown as the path. **The region is a contract**: picked once from the DERP map, persisted, and never re-picked implicitly; Tailscale's public fleet through tailcat's map is the default, a self-hosted map is a setting, and a re-pick is deliberate (`--repick`) and strands tunnel-only pairs until the two-server grace exists. A peer-supplied region — every one an address embeds — is held to the relay URL's rule (§11), by host name, ports and certificate name because the address does not carry the id, with literal addresses required for a region not our own. **Lifecycle is the inner half's**: unseal starts the server in the background and nothing is offered until it is up, seal closes clients then the server, a closing or closed node offers nothing rather than the withdrawal and takes no new tunnel, and the tunnel keys join the copies zeroing cannot reach. **tailcat stays out of `pkg/`**: `pkg/peer.Tunnel` and `pkg/transport`'s tunnel interfaces are strings and bytes, `internal/tunnel` is the only importer, the binaries hand a factory to `internal/app`, and `notailcat` builds without it. **Dialable** is written to count a usable tunnel server address and switched off until links can dial over the tunnel (§3): counting it on the offer alone moved collectors off their inboxes onto links that could not connect. (Switched on by decision AY, with this instance's own version made part of the rule so that the same failure cannot return through an instance with the upgrade off.) Retires §1's NAT-traversal non-goal (history kept there) and restates decision S's premise (§10); §1's no-mandatory-infrastructure goal survives because LAN pairing needs no relay and an upgraded pair falls back to direct. Not in this step: raising clients and dialling over the tunnel, the path order and hysteresis (all three decision AY's), the pairing server, phones. Rejected: tailcat as the only transport (a relay mandatory on every connection, the allowlist forced off, a flag day); trusting the node key as the identity (loses the hardware phone identity and the fingerprint confirmation); building against v0.7.0's add-only allowlist (revocation would restart the server and drop every other tunnel); a nested module to keep the root on 1.26.5 (two modules for one toolchain gap); a relay of our own as the default (author-hosted infrastructure on the path, §1). Rationale in §8 |
| AY | How an upgraded pair chooses between the tunnel and the direct path, and what moving between them costs | **every side that issues RPCs raises its own client in the background, no call waits for one, and the link moves between paths without its presence ever changing; a punched tunnel beats direct TCP, and direct TCP beats a relayed tunnel.** A link holds a client for its lifetime (a mutual pair has one each way) and the dialer raises one on demand for a peer whose offer names a server, reaped after five minutes unused because `CloseIdle` cannot reach a network stack. A raise runs the same pinned TLS through the tunnel against the same fingerprint and counts only once a pinned `Ping` succeeds; the region rule is applied again at the raise; `Ping` answers any paired peer, since the dial-back that raises is an approver calling a requester. A call with no established path races the raise against the direct probe inside five seconds — direct answering or a punched raise win at once, a relayed raise waits for the probe — and the raise's timeout bounds only the background attempt; this holds for link presence, link calls and dialer calls. The link moves make-before-break (new `Watch`, first beat, then close the old) and, when its path breaks, tries the other before declaring anything lost; neither goes through `link.failed()`, so the agent's key list never blanks, no grant activity is pushed and nothing logs a new link; a key listing that broke on the way leaves the offered set alone, and a call whose only target is a tunnel not yet up returns an error rather than no answer. Precedence is re-evaluated on beats from the listening side's report of how it sees the caller's client (`TunnelPathReport` on every `PresenceEvent` and in `PingResponse`, from `Server.Status`), a fresh tunnel counting as relayed until reported punched; the dialer, with no stream, re-asks with a Ping through the tunnel once a heartbeat. A call's own deadline running out does not tear the tunnel down. A tunnel that failed in use is not preferred again until it has been re-raised and held for three minutes; raises back off between the presence loop's floor and ceiling, reset by presence returning on any path. A direct contact after a failure re-offers. `trust.Dialable` now takes this instance's tunnel version and counts a tunnel offer only when it can be raised, the switch-off constant is gone, and turning the upgrade on or off reconciles; a pending pairing stays dialable by address only until the pairing server. Status: `trust.DescribeTunnel` gains the path and state words from `trust.TunnelFacts`, `PeerStatus.path` names the tunnel, `ladulas status` has a TUNNEL column and an inbound-tunnels section, a tunnel failure has its own error type and rank, and `ladulas_peers` a `path` label beside raise, failure, switch, fallback and re-offer counts. Amends AQ's reached-address rule to direct dials only (§8). Rejected: raise-then-fall-back (spends AJ's ssh budget per holder, turns AT's fall-through into a wait, pushes a woken phone past its grace); the tunnel whenever it is up (a throttled relay carrying pairs that can reach each other in milliseconds); direct first and the tunnel only when direct fails (gives up the punched path where direct TCP is fragile); the tunnel exclusively once upgraded (a pair with the uplink down could not approve, and every upgraded pair would die with the DERP fleet); a switch through `failed()` (blanks the agent's keys for a reconnect); counting a tunnel towards dialable on the offer alone (moves collectors onto links an instance with the upgrade off cannot connect). Rationale in §8 *Amended 2026-12-07:* a phone ranks a direct address inside a tailnet below a relayed tunnel and leaves it out of the race (`peer.Options.TailnetLast`), because on iOS that dial goes through the Tailscale network extension, which hangs under load; a desktop keeps the order above. Rationale in §8 |
| AZ | How a machine on another network joins with the full code | **through a pairing server: a second tailcat server the displaying side runs for one window, whose address only the full code carries.** Started only while the long-lived server is up, before the code is shown and beside the DNS-SD announcement, bounded at eight seconds; otherwise the code is shown without it and says *off-network pairing unavailable:* and why (`PairingProgress.off_network`). Fresh node and pre-shared keys, never stored; `AllowClient` admitting any key up to eight distinct ones and refusing every later one; a pairing-only mux (`transport.Server.ServePairingTunnel`) whose gate admits any identity while its window is open and permits `PairStart` and `PairFinish` only; connections named *via pairing server*. Region picked from the DERP map, or the persisted one when the map fails, and not persisted. **Spent is not closed**: the window refuses new exchanges at once, and the pairing server closes a short grace after the exchange that spent it has returned, bounded by the five minutes, or at once when the window closes unused, is replaced, the tunnel is switched off, or the node seals or shuts down — pairing server first, then clients, then the long-lived server. The joiner tries the direct addresses all at once, pinned, for at most three seconds when the code names a pairing server, then raises a client against the pairing server and pins the handshake through it, and the PIN exchange starts only after the pin holds; joining that way needs the joiner's own upgrade on and its server up ("turn on the tunnel to pair across networks"), a matching tunnel version and the region rule. The dialled address is never recorded. On spend both sides admit the other's long-lived client key and keep its long-lived offer (AX's carriers), decline and withdraw remove them once the peer has heard — a refusal is held in memory, its key admitted and both gates letting the peer in to ask, until it is delivered or asked for (§7; this amends decision M's "propagates by asking", which never reached the question) — `trust.PendingDialable` counts a raisable tunnel, and `SettlePairing` goes through a client raised for the call when no direct address answers a probe. `PairingCode.tunnel_address` and `tunnel_version` are new fields; the code stays at version 1 for AV's overlap. Rejected: the long-lived server's address in the code (a bearer capability for as long as the keys live, admitting anybody for every window); closing the pairing server on spend (tears down the connection carrying the response, stranding the displayer's pending pairing); keeping it up for the joiner until the pairing resolves and sending the long-lived offer only at completion (a pending pairing has no clock, so the server would outlive seals with a persisted key); joining across networks with the upgrade off (a pair with no path that could never settle); dropping a refusal on the spot (the far side is refused at the door for ever). Rationale in §7 |

Added 2026-10-16:

| # | Decision | Resolution |
|---|----------|------------|
| BA | Whether a phone may carry tailcat, and as what | **yes, as a client only, from a public package it opts into.** The tunnel engine moved from `internal/tunnel` to `pkg/tunnel`, and `internal/tunnel` keeps only the daemon's factory, which needs `internal/app`. A `tunnel.Options` with a client key and no server key or pre-shared key builds a client-only tunnel: `Start` answers with no address and no error, `Listen` and `StartPairing` refuse with `ErrClientOnly`, and `Raise` works as it always did, because a client needs nothing but its own key. `pkg/peer` takes an address-less start as client-only: no listener, no allowlist, and an offer that carries the version and the client key and no server address, which a peer already knew how to read — it admits the key, has nothing to dial, and the phone raises clients to its server. So "phones never listen" holds at the tunnel too: a phone runs no tailcat server, and never displays a code another machine joins through one. **What it reverses** is the belief that keeping tailcat out of `pkg/` was a `gomobile` binding requirement; it was a choice about what a phone links without asking, and it still holds for every other package under `pkg/`, which `internal/phonebuild` checks (§21). Every package under `pkg/`, `tunnel` included, cross-compiles for android/arm64, android/amd64 and ios/arm64. Not established here: tailcat's memory and battery cost on a device, and what iOS suspension does to a raised client — the apps' to find out. *Extended the same day, from what the iOS app needed:* `Node.DropTunnelClients` closes every raised client, the links' and the dialers', keeping the tunnel and the offers, for a phone around each suspension (iOS cuts the sockets under a client silently), where replacing the tunnel had withdrawn and re-made the offer every time; `SetTunnel` now drops the links' raised clients too, which it had left holding clients raised by the tunnel it closed; a desktop describes a phone's held call by the path it came in on (`PeerIdentity.Tunnelled`), where it had called every held call `direct`; and a tunnel that did not pick a region this run — a client-only one, or a server with a persisted region — fetches the configured DERP map in the background for the region rule, which had refused a relay the map names but the rule cannot pass alone, such as a self-hosted derper on a port other than 443. Rationale in §8 |

Added 2026-12-08:

| # | Decision | Resolution |
|---|----------|------------|
| BB | What draws the desktop application | **Fyne, in Go: no webview, no JavaScript.** Reverses C; W applies in full on the desktop. Loses the shared viewer there, the tray label, screen-reader access and on-top on Wayland. Rationale in §12 |

Added 2026-12-09:

| # | Decision | Resolution |
|---|----------|------------|
| BC | Requests that are not signatures | **Tool-use and secret-resolution kinds, asked over `RequestDecision`, decided by rules of their own.** docat's rule engine, written from the desktop and the terminal and never from a phone; no grants; away mode suspends allow rules whenever no front end is attached. Rationale in §9 |
| BD | Where env files are resolved | **`ladulasd`, from secrets in the store, after the engine has decided.** ttrun's pipeline as `internal/resolve`; `ResolveEnv` on the control socket; nothing read before approval; a local resolution decided like a remote one; the Vault cache in memory. Rationale in §9 |
| BE | Which trusted machine runs and resolves for an agent machine | **Computed per request: the pinned one, then the ones somebody is at, then any that is up; an undecided request moves when the pin does, keeping its deadline.** docat's election replaced rather than ported; `CredentialService` on the peer channel; the agent named from the channel's proof. Rationale in §9 |
| BF | What a pairing decides, and who may administer whom | **A tier: trusted or agent machine, said once on the side displaying the code.** Replaces AD's intents with the same three pairings named for what the machines are (`PairingTier`, same numbers); trusted pairings lend every key; trusted machines administer each other and agent machines over the peer channel, reversing K, behind a tier written at pairing and a list of procedures that leaves out writing tool rules (BC: never from a phone, and a phone is a trusted machine); a record older than tiers is never administered. Rationale in §7 and §14 |
| BG | How an agent uses an MCP server that needs the operator's credentials | **A stdio shim on the agent's side; the server runs on the machine that publishes it, one per session, and the broker there asks the engine about every call that acts.** docat's shim and executor moved in; sessions are bidirectional Connect streams, so the sockets speak HTTP/2 too; a session moves by ending and being reopened with the recorded handshake. Rationale in §9 |
| BH | What the terminal is drawn with, and how it writes tool rules | **Bubble Tea v2, and docat's rule editor asking the daemon.** `ladulas tui` is the one terminal program; `e` opens the tool rules and a form over one, every save and delete is a control call, and the check of the rule being written against the request on the card is `ToolRules` with a candidate. docat's session-lifetime rules are not carried. Rationale in §12 |

Added 2026-12-10:

| # | Decision | Resolution |
|---|----------|------------|
| BI | How sync reaches its peers | **Through `ladulasd`, which terminates the peer TLS and routes sync's services to the sync process over unix sockets.** One identity, one pairing, one listener; sync trusts the paired machines with a tier; the sync process holds no key and never signs a handshake; sealing stops sync; bulk sync takes no relayed tunnel. Rationale in §8 |
| BJ | Whether an agent machine's updates to git's own configuration are applied on a trusted machine | **Not until a person approves that one update.** `.git/hooks`, `.git/config`, `.git/info` and the receiving machine's own `core.hooksPath` directory from an agent machine are synced and held, and the agent machine is told of a decline; a card of its own kind goes through the engine, answered by a person only (no rule, grant or away mode); a yes applies the content and nothing more, a newer update supersedes a waiting one. Rationale in §9 |
| BK | What a project is, across the merged programs | **psync's project: a directory directly inside a parent folder, identified by the folder's shared ID and its name.** A git card names the synced project as the asker's claim, with the caution that the approver's copy came from the asker and is no second witness; `ladulas exec` sends its directory as (project, path) and the executing machine runs in its own copy; `cwd_allow` can name projects; a chat room is a project, its members the machines that sync it, with nothing to join. Rationale in §8 |
| BL | How a phone syncs | **As a read-only replica over sync's own stream, filtered by the serving side.** `*.md` by default and a project in full on request; nothing under `.git/`; a replica that announces an index loses its stream; the phone dials through its node and never listens; a full stream takes no relayed tunnel and falls back to the patterns. The protocol and `pkg/replica` (filter, SQLite index, verified fetch) are portable; the two-way engine stays Linux-only. Rationale in §8 |
| BM | Whether an agent may change sync's rules | **Yes, except a person's ignore rules.** Every rule has an owner, a person or an agent, replicated with it and believed as "person" only from a trusted machine; the app is a person, MCP the agent, the CLI a person on a trusted machine and the agent elsewhere, a machine's tier read from its own pairings and "not trusted" when they do not say; an agent cannot edit, move or delete a person's ignore rule, locally or on the replica path, and its negations do not re-include what one excludes; an agent machine's CLI protects a rule by asking a trusted machine, whose person answers a card of its own kind; rules at migration and psync's are a person's; demotions and approvals stay open. Rationale in §9 |

Added 2026-12-11:

| # | Decision | Resolution |
|---|----------|------------|
| BN | What sync is called on disk and at runtime | **Ladulås's names; psync's only where psync's own state is read.** Journal identifier, reflog and keep messages, the remote-admin header (read and sent under psync's name too, for windows across an upgrade) and backups say `ladulas-sync`; nothing between machines changed. The per-folder directory is `.ladulas-sync`, `.psync` used in its place until the sync process renames it at start (`ladulasd sync migrate` until 2026-12-13), both names reserved for good. Rationale in §8 |
| BO | How ladulasd runs what it does not hold | **As its own children, started from its own executable and supervised over their standard input and output.** One unit; a yamux session on the pipe with Connect on top; restarted with backoff, never on a state a person has to fix. Rationale in §3 |
| BP | Where the audit log and the tool rules are kept | **In SQLite, two files; the secrets stay in `store.age`.** `audit.db` is unencrypted, readable while sealed, and hash-chained; `audit.jsonl` is imported once and renamed `.imported`. `rules.db` holds one row per tool rule and the read-only setting, each HMAC'd under a key derived from the data key, and a signed list of the rules in force; rules load at the unlock and go with the seal, an unverifiable row is reported and never evaluated, an unverifiable deny row denies everything, and nothing allows while anything is reported. Hand-editing `tools.json` is replaced by `ladulas rules export`/`import`; rule writes are not decided. A `local://` secret or folder can be strict: no allow rule answers a resolution, a run or a session opening that hands one over; marking is immediate and lifting is a `STRICT_LIFT` request a person decides. **Extended 2026-12-12 (step 5) to Vault paths:** a mark on a `vault://` path or folder is scoped to a Vault address, matched against the address the resolution uses when the configuration names it and against every address when it does not; the paths on offer are the ones resolutions have read, kept sealed in the store, since nothing here may list Vault. A run's or a session opening's card marks its strict secrets from `ToolUseRequest.strict_refs`. Rationale in §10 |
| BQ | How a published server or command gets its secrets | **`ladulasd` resolves the references in the entry an approved request names, and hands the values to the broker for that run or session alone.** An `mcp.json` value or header and a command's new `env` may be `{{local://…}}` or `{{vault://…}}`; the card names them; approving a run approves its command's secrets; opening a session whose entry references secrets is a decision of its own (`ladulas/open`), never read-only; a program on the control socket never receives a value. Rationale in §9 |

Added 2026-12-12:

| # | Decision | Resolution |
|---|----------|------------|
| BS | How a card on another machine marks a requester's secrets strict | **It asks the requester, by label, and the requester marks only what its own copy of the request offers.** `ApprovalService.MakeStrict` carries a request id and the labels the card showed; the requester works the offers out again from the request it has out to that approver, at its own Vault address, and refuses the whole call over one that is not on offer. Only a paired approver the request is out to may ask; it only tightens, a lift staying a `STRICT_LIFT` request; it answers nothing. The phones' cards use it through `POST /api/v1/requests/{id}/strict`; the desktop's card still marks only its own instance's requests. Rationale in §10 |
| BT | When Enter may answer a card | **Once the default button has filled, and only with a key that went down after that.** 900 ms, 1600 ms on a warned card, once per card on the desktop and 400 ms again when the terminal gets the focus back; clicks held back for 300 ms; Escape and Deny never delayed; a pairing waits for its fingerprints to be ticked as matching and takes a click, never Enter. The terminal arms `enter` and `a` the same way, with a bar for the fill, and takes a key close behind an ignored one for the same key held. Rationale in §12 |

Added 2026-12-13:

| # | Decision | Resolution |
|---|----------|------------|
| BU | How the relay runs without a machine | **A Cloudflare Worker in `contrib/cloudflare-push`, in TypeScript on D1, serving the same `RelayService`.** `ladulas-relay` stays the reference and the way to self-host on a box. Rationale in §11 |
| BV | How several machines get paired without a PIN each | **Mechanics revised by CF (2026-12-16).** **A trusted machine introduces the machines it is trusted for to each other.** An introduction is half of a pending pairing, pinned on the introducer's word. Each trusted side's person confirms with no code. An agent machine accepts a trusted machine from its own approvers, and a pairing made with "bring in my other machines" accepts the other side's introductions for an hour. Revocation travels and is remembered; it does not cascade by default. A pairing from before the tiers does not stop an introduction, which replaces it once both sides confirm (2026-12-13). Rationale in §7 |
| BW | How a parent folder reaches another machine | **It is shared from the machine that has it.** An agent machine joins at once through remote admin, at the path mirrored from the sharer's home; a trusted machine gets an invitation it accepts, at that path or another, or declines; only trusted machines invite or are invited, and sharing through remote admin is refused. Sharing can start the machine seeding: until the sharer's `RoundDone` has been applied it announces nothing and takes every peer's version over its own, kept as a conflict loser; with mirror, the files no peer has then go to its trash, except what is ignored, held back as large, under `.git` or in a project the sharer does not announce. Rationale in §8 |
| BX | What becomes of the files lying directly in a parent folder | **They are the root project, `.`: flat, never a directory or a reserved name, and synced like a project.** Nothing reaches through it into the folder, applying or serving; it is never gone, never opted out of, and paused instead; the directory wins over a loose file of the same name; it travels in `FolderState.root`, so only a peer that knows it, and has scanned it, is sent it, and never a phone; it is no project to git cards, runs, chat or `cwd_allow`. `.git` became a reserved project name, and the default ignores cover OS and editor droppings. Rationale in §8 |
| BY | Whether a request from another machine reaches the person's other devices | **Yes, one hop, and every holder of a borrowed key at once.** Every approver is the same person; a request from a peer is passed on, marked (`relay`), to each device that draws where it started, never back and never further. Copies of one request share one card and one push; the answer goes to one road. A promise is placed on the machine the person picks. Supersedes AT's order. Rationale in §9 |
| BZ | How sync runs on a Mac | **The Linux engine with darwin primitives, and a case variant kept as a conflict.** `renameatx_np` swaps, `F_FULLFSYNC` after per-file fsync for durability, FSEvents for watching; on a volume that folds names a peer's new path that folds onto a different one here is kept among the conflicts rather than swapped with it. A launchd agent runs `ladulasd`, unlocked from a terminal. Rationale in §8 |
| CA | How loudly a request is put to the person | **Quietly unless it needs them.** Auto-approvals are recorded, not announced, by default; a push waits 1s, and 20s while somebody is at a screen (here or at an approver); a screen lock no longer suspends approval. Rationale in §9 |
| CB | Who may print a secret | **A trusted machine, as a reveal.** `ladulas secrets get` is a resolution flagged `reveal`, naming no env file; an agent machine refuses it itself and a holder refuses it from any peer not trusted. Agents get secrets resolved for what they run. Rationale in §9 |
| CC | What the window's Home shows | **A dashboard.** The machines as tiles of their faces, the live grants as cards with the time they have left, the latest decisions as they happen, and sync's time to reconcile; "Waiting for you" only while something waits. Rationale in §12 |
| CD | What happens to a grant when it ends | **It is kept, dimmed, for a day.** A grant that runs out or is revoked moves to the store's `ended_grants` with its ledger and how it ended, twelve at most; `ListGrants` returns them as `ended`, and Home draws them under the live cards without buttons. Matching never reads them. Rationale in §12 |
| CE | How a front end learns what changed | **It is told, on one stream.** `ControlService.Observe` is bidirectional: the client sends the set of topics it wants, the daemon sends each one's whole state at once and on every change. Answered while sealed. Since 2026-12-15 every producer touches its topic, the slow tick is gone, and the window draws every page from the stream — `desktop.Poller`, `Stamp` and `PollInterval` were removed. Rationale in §14 |

Added 2026-12-16:

| # | Decision | Resolution |
|---|----------|------------|
| CF | How an introduced pairing is settled | **By the pair, through the introducer.** One session per pair in a ledger; one pending per subject with an alias per introducer; settled by fingerprint; reports, relayed yes and no, ends and re-sends; declines remembered 30 days. Rationale in §7 |
| CG | How a desktop is told not to interrupt | **Do not disturb, from the tray.** For a span or until turned off: popups and notifications are held back, requests still queue on the tray and Home, and the window reports its person idle so the phone is woken at once. The window's state, not a setting. Rationale in §12 |

**Decision L in full.** It sharpens K rather than contradicting it: K
said the socket is the complete management surface, and L says it is the
only one. §14 used to say "daemon first, store fallback":
the CLI preferred the socket and opened `store.age` itself when nothing
was listening. That is withdrawn. The store is opened by exactly one
process — the one serving the instance's sockets — and every other path
to it is gone, including the one `ladulas init` used to have.

What the fallback cost, and why it is not a close call:

* `Vault.save` rewrites the whole document with no lock, so a second
  opener could silently discard the daemon's changes. There was never a
  guard, and one owner means there never needs to be one.
* It normalised the dangerous path. The `keys` verbs were written with
  only the direct-store path and no socket path at all, which meant they
  did not work at all on the box they were most needed on; `grants list`
  and `grants revoke` had the same defect until this change. Both were
  found by using the thing, not by reading it.
* It bought nothing. §14's authority model already makes the uid check
  the whole gate, so the socket is not the weaker path — it is the same
  authority, held by the process that already has the key.

The recovery story is `ladulasd run` in the foreground, and an age file
plus a passphrase if it comes to that. An explicit `--offline` flag can
be added if a real need appears; taking one away later is much harder
than adding one.

**Decision M in full.** The two halves of a pairing were treated as one
thing with one clock, and the clock belonged to the half that needed it
least. The code's five minutes pay for walking between two machines and
for keeping the code out of reach of online guessing (a fifty-bit secret
when this was written; a six-digit PIN behind a PAKE since decision AV,
which moved the bound from the secret's length to the attempt count); the
confirmation asks a person whether two hashes match, which no amount of
time makes easier to fake. Sharing a deadline between them meant that
running out of time was a way for a pairing to fail, and running M6 on a
phone found what that costs: an approval in one machine's audit log, a
card taken off the other's screen, and no record anywhere of either.

What follows from splitting them:

* **The pending pairing is persisted, in the store.** Session id, the
  peer's identity key and fingerprint, its addresses, the roles this side
  would grant, which side dialled, and each side's answer so far. In the
  store rather than beside it because it is the same map the trust records
  are — and therefore invisible while sealed, which is a stated cost.
* **Completion is a reconciliation, not a report.** `SettlePairing` is
  idempotent and callable from either end as often as it likes, which is
  what makes a phone — the side that can never be dialled — able to finish
  a pairing it started before falling asleep. A completed pairing keeps
  its session id on the trust record so it can still answer for it.
* **Withdrawal is manual and propagates by asking.** No tombstone: a
  phone could not be handed one, and the ask-on-reconnect path has to
  exist regardless. The cost is a less precise reason when the peer was
  unreachable at the moment of the decision. *Amended 2026-10-14 (decision
  AZ, §7):* asking never reached the question, because both gates refuse an
  identity with nothing pending, so a refusal made here is now held in
  memory until the peer has heard it, and answers its asking.
* **The pending set is bounded** at one per identity and sixteen in
  total — clutter control, not a boundary, since every entry is listed and
  dismissible.
* **A timeout is never an outcome.** The confirmation prompt has no
  budget in the policy at all (§9), and an engine that found nobody to ask
  leaves the pairing untouched and is asked again when an approver
  appears.

**Decision N in full.** M4 gave a requester one way to know a holder's
keys: ask. The answer lived in the link and nowhere else, so a holder that
could not be reached had no keys as far as every surface was concerned.
For two desktops that is defensible — unreachable is a fault, and it is
brief. For a phone it is not: a phone advertises no address and dials only
while its app is in the foreground, so "unreachable" is what it is nearly
all of the time. Dogfooding found the consequence in the plainest possible
form — a desktop paired with a phone holding a key, and `ladulas keys
list` reporting one local key and no trace of the phone's at all.

Two things had to be decided deliberately rather than fallen into.

**Whether the SSH agent socket advertises a cached key whose holder is
unreachable: no.** The argument for is symmetry — the complaint is
"a key silently missing", and the agent is one of the places it goes
missing. The argument against is what ssh does with an identity list: it
tries each identity in turn, each attempt counts against the server's
`MaxAuthTries`, and a key that cannot sign converts a clean failure into a
wasted attempt and, with a few such keys, into a login that fails with
"Too many authentication failures" — an error about ssh, when the truth is
that a phone's screen is off. The agent protocol has no field for "present
but unavailable", so it cannot tell the truth here even in principle;
`ladulas keys list` and the windows can, and do, with the holder's name and
a last-seen. And the case that made the complaint concrete is not the
identity list at all: a git signature resolves a named key by blob, does
not consult the list, and is answered — see below. So the agent keeps
advertising what can sign, and being able to see what exists is served
where it can be served properly.

**What a signing or authentication attempt against an unreachable holder
does: it fails at once, naming the holder.** No new machinery was needed.
The requester already knows the state of the link, so the failure is
produced from what it knows rather than by dialling and waiting — measured
in milliseconds, against a default signing budget of an hour (§9).
Nothing here retries: the link reconnects on the backoff it already has
(§8), and the next attempt finds a holder that is there. Two things the
error must not be, and is not: a denial — nobody was asked, nothing was
refused, and somebody who reads "denied" goes and looks at their policy
instead of unlocking a laptop — and a reason to fall back to `ssh-keygen`,
since the private half is in another machine's store or another machine's
Secure Enclave and handing over can only bury the sentence worth reading.

What it costs: a store rewrite when what a holder offers changes, and one
more thing that can be stale. The staleness is bounded by saying so on
every surface, and the rewrites by not making one for a heartbeat that
learned the same answer again.

**What decision T changes about this, and what it leaves alone.** Both
answers above stand as written; what T revises is the word
"unreachable". N was written with a link in mind, so a holder was
reachable when a connection to it was up — and by that test a phone never
was, which made "the agent advertises what can sign" and "the phone's
keys are never advertised" the same sentence. A phone that is polling or
has announced a wake-up route can be reached, in the only sense that
matters here: the request gets to it and a signature comes back. So its
keys are advertised, and a holder that genuinely cannot be told anything
is still left out — which is the same rule, applied to what reaching a
phone actually consists of. The failure for one that cannot be reached is
unchanged, and now names a phone that cannot be woken as readily as a
laptop that is asleep.

**Decision T in full.** Two things had to be settled to make a key in a
pocket usable by ssh, and only one of them is about reachability.

**Who decides which keys an agent offers: whoever holds them, per key.**
The alternative was for the requester to decide, since it is the machine
whose agent socket does the advertising — and it is the wrong side. The
person with an opinion about whether a key should be thrown at every
server they log into is the person whose key it is, sitting at the device
that holds it; the requester is frequently a headless box with nobody at
it at all. So the setting is stored with the key, is projected onto the
public half like the label and the comment, and is respected by every
agent that borrows it. Making it advertising rather than permission is
what keeps it cheap: nothing about it can deny a signature, a stale copy
cannot break one, and the existing per-peer key permission (§7) remains
the thing that decides whether a key may be used at all. `disabled`
stays what it was — a key switched off entirely — and the two are
deliberately separate, because "do not offer this to ssh" and "do not
sign with this" are different sentences and the first one is the one
somebody with five keys actually wants.

**How the request gets to a phone: the inbox, again.** The dialled path
could not be reused, and nothing else had to be invented — the shape was
already there twice, for a parked approval (§3) and for a queued key
handover (decision S). A borrowed signature is a parked request with the
payload beside it and a signature on the answer, decided by the holder's
own engine through the same reconstruction of the payload the dialled
`RemoteSign` does. What is genuinely new is only the clock: an approval
can wait fifteen minutes for somebody to pick up their phone, and an ssh
login cannot wait more than about two, so this is the first thing in the
design where the wake-up is required rather than an optimization — and
the honest consequence is that a phone with notifications switched off
lends keys for signing and does not appear in the agent's identity list.

**Decision O in full.** §12 said the rich request UI is one HTML bundle
on every platform, and for a tray window that is right. On a phone it was
not. The first non-placeholder build put the whole shell in a
`WKWebView` — status pane, peer list, approval card — and what that
produced was a desktop tray window rendered at 390 points wide: no tab
bar, no swipe back, no pull to refresh, a list where a row is not a row,
and a card whose buttons a thumb reaches by scrolling. None of that is
fixable by writing more CSS, because none of it is about pixels. It is
about a phone having a navigation model, and the bundle having a
different one.

**So on iOS the shell draws, and the webview keeps the documents.** The
tabs, the home screen, the peer rows, the banners and the approval card
are SwiftUI. The diff behind a commit and the markdown a paired machine
published stay in the bundle, unchanged, opened as pages of it. (The
markdown went with §6 on 2026-12-07; the diff is the document left.)

The line is not "native is nicer". It is what each side is good at:

* **A document is a document.** The diff is long, deeply structured and
  the most attacker-influenced content in the prompt; the markdown is
  the same shape of problem (§6). Both were already parsed in Go and are
  drawn by a renderer with a strict CSP, no network and no `innerHTML`
  in it. Rewriting either natively would be rewriting the one part that
  was genuinely expensive, to get a result no better.
* **Chrome is not.** Navigation, biometrics, gestures, a tab bar and a
  list belong to the platform, and every one of them was already native
  on the desktop too — the tray, the menus, the windows. The phone's
  equivalents were simply missing.
* **The seam does not move.** Everything the shell draws it reads from
  `/api/v1/*` through the same `Call` boundary the webview uses, and the
  answer goes back the same way. There is still one place that decides
  what a request means, one place that verifies it, and one place that
  words it.

What it costs, stated plainly: **the request card now exists twice.** A
new field on `RequestView` has to be drawn in `viewer/assets/cards.js`
and in `RequestCards.swift`, and a kind added to the engine has to be
added to both. (Since decision BB the desktop's card is
`desktop.CardOf` and `cards.js` is gone; the tax is now paid in Fyne,
SwiftUI, Compose and the terminal.) That is a real, recurring tax and it was accepted with
open eyes — the alternative was one card that is wrong on the surface
where it is answered most often. The mitigation is that the two draw the
same JSON: neither can quietly disagree about what a request *is*, only
about how much of it is shown, and the fields with no drawing are
invisible rather than wrong.

Two consequences worth writing down. The shell's deployment target is
now iOS 26, because Liquid Glass is iOS 26 API and a second design for
older systems would be a second design nobody looks at — the phone is on
26 and an upload built against an older SDK is rejected anyway. And the
unlock screen, which §12 already argued should be native, stops being
the exception and becomes an ordinary case of the rule.

**Decision R in full — the doc browser goes the same way the card did.**
*Reversed 2026-12-07 with §6: the doc browser is gone, on the phone and
on the desktop, and this is kept as the record of what it was.*
Decision O left the whole of §6's browser in the bundle, and it had the
same three problems the approval card had, for the same reason: a
directory listing is a list, a project is a place you navigate into and
back out of, and a search field belongs where a thumb is. What the
webview held that was worth holding was one markdown document. So the
bundle keeps exactly that — a document-only mode, the note saying which
reading of the project it is, and the outline and in-document search that
belong to the text — and the shell draws the rest.

Two things fall out of that, and neither is cosmetic:

* **A phone is shown what it can open.** The publisher lists more than it
  will hand over on purpose, and a viewer that renders markdown says so
  per entry rather than pretending the rest of the repository is not
  there. That is right for a window with room for a greyed-out row and a
  reason beside it, and wrong for a phone, where the same honesty is
  forty taps that do nothing. So a caller says which it is —
  `only=readable` on a directory or a search — and the core drops what
  cannot be shown *and reads on*, because paging is the publisher's and
  filtering can otherwise turn a full page into an empty one with a token
  still in it. The desktop does not ask, and is unchanged.
* **The technical details are behind an (i).** A repository's path,
  remote, branch and commit are what makes documentation worth reading
  beside a signing request, and they are also four lines between a reader
  and a README. They go in one sheet, reachable from the browser and from
  every page, ending with the sentence §6 requires be findable: none of
  this is evidence.

A link inside a document is handed back to the shell rather than followed
in place, which is what keeps one gesture doing one thing. Following it
in the webview meant two competing back gestures on the same screen and a
navigation title describing a file nobody was reading any more; handed
back, each document is a screen, and the swipe means what it means
everywhere else in the app.

**The picture beside a fingerprint.** A peer row draws an avatar
generated from the peer's identity fingerprint — a DiceBear Loops
pattern with a Lorelei character in front of it, composed in
`pkg/avatar` and served by the bridge, so every host draws the same
face for the same key. It exists because a fingerprint is the thing a
person is asked to compare and forty-four base64 characters are exactly
what a person does not compare: two instances with different keys look
nothing alike, and a row whose face is suddenly a stranger is worth a
second look at the characters underneath it.

**It is decoration, not security, and that has to stay written down.**
Nothing about it is checked or signed, and two fingerprints that draw
the same face are a collision in a hash a few bytes wide rather than a
collision in an identity key. It is a prompt to look, not a substitute
for looking, and the pairing card shows both fingerprints in full (§7) —
which is where the comparison a person is actually asked to make
happens, and it has not moved.

**On the desktop, since 2026-12-09, the face is flattened before Fyne
draws it.** Fyne renders SVG through oksvg, which does not draw what the
composed document leans on — a nested `<svg>` with its own viewBox,
`<use>` into `<defs>`, clip paths, a list of transforms in one attribute,
a one-argument `scale` — and fed the document as it is drew one rectangle
in a corner. So the first Fyne window (decision BB) drew a disc in a
colour taken from the fingerprint instead. `desktop.AvatarSVG` rewrites
the document into the subset oksvg does draw: the nesting becomes
transformed groups, every `<use>` a copy of what it names, the clips go
(each clips to its own whole canvas), a mask becomes the mask's own
shapes in the masked content's colour, and the backdrop's overlay blend,
which oksvg has no notion of, becomes the colour the blend produces over
the backdrop's one flat fill. The face is the phones' face, from the same
seed. The disc remains only for a missing fingerprint or a drawing that
fails.

**What the first flattening got wrong, corrected 2026-12-14.** It dropped
masks without replacing them, and the beards draw the mouth through one:
a 40% white rectangle masked to the mouth. Unmasked, the rectangle was a
white veil over the backdrop, the hair and the beard, which read as a
washed-out face with a grey beard. And it drew the overlay as faint
white, which is a pale backdrop rather than the phone's bright one.

**Strokes are outlined, everywhere Fyne draws our SVG, since
2026-12-14.** oksvg takes `stroke-width` in output pixels: it scales a
path's points by the viewBox and the transforms, and never the width of
the line along them. So the line icons' width of 2 in 24 units was two
device pixels at every size, heavier than the design at sixteen points
and straddling pixel edges, which smeared the boxy icons (server,
terminal) worst; and the avatar's 8-unit loops were fat wedges in a
34-point disc. `internal/svgoutline` runs oksvg's own fill and stroke
pipeline once at a large size, records the polygons it would have filled
instead of filling them, and writes them back as filled paths, which
scale like anything else. A stroke under a scaling transform has to have
its width baked in before that, since oksvg keeps the transform out of
reach; the flattener does so. **Do not hand Fyne a stroked SVG** —
through `kit.LineIcon`, `desktop.AvatarSVG` or anything new — without
outlining it.

**Where the characters are, since 2026-08-14.** They used to be on the
peer card as well, shortened to sixteen characters under the name, on
both the home screen and the peer's own screen. That is gone. The reason
it went is that a truncated fingerprint is not a thing anybody compares
— it was two more lines of monospace teaching people to skim the one
surface where the characters matter, and it made the peer card tall
enough that the description of what the pairing allows had to be cut off
mid-clause to fit beside it. So the card is now the face, the name, what
the pairing allows in up to two lines, and the state; and the
fingerprint is whole, full-width and un-ellipsised one tap away in the
pairing settings, beside the addresses. **Do not put a shortened
fingerprint back on a row.** If a surface needs the characters it needs
all of them, and a surface that cannot give them the width should send
somebody to one that can.

The peer card is also one view, `PeerCard` in the phone's shell, drawn by
the home screen and by the
heading of the peer's own screen. Two near-identical cards that differed
in type size, in what they showed and in where the state pill sat read
as two different things about one machine; opening a peer should be a
card growing a list under it.

**Decision P in full.** Dogfooding M6 produced the complaint that settles
this: approve for an hour, and the next commit still waits for the phone
to be picked up. A grant that only applies while its approver is awake is
not a grant, it is a shorter prompt.

The 2026-08-08 resolution put grants on the approver, and gave a reason:
"a compromised requester cannot self-extend a grant". That reason does
not survive being looked at in the case that matters.

**When the key is the requester's own, the approval engine is already an
honour system about that machine.** The daemon holds the key. Nothing
cryptographic stops it signing whatever it likes; what the engine does is
gate the *programs* that come to the agent socket — git, ssh, anything
else running as that uid — none of which ever hold the key. So handing
that daemon a delegated grant gives it nothing it did not have:

* **Self-extension** is not the risk. A delegated grant is signed by the
  approver over a fixed scope and a fixed expiry; a requester cannot mint
  or widen one. What it can do is sign within the scope it was given —
  which is what the grant said.
* **Scope still binds the programs.** The delegation is held by the
  daemon, which goes on applying the scope to what its clients ask for,
  exactly as it applied the grant before.
* **Revocation** and **audit** are only weakened against a compromised
  daemon — and a daemon that would ignore a revocation is a daemon that
  would sign without a grant at all, and one that would drop a usage
  report is one whose account of itself was never evidence. Against an
  honest daemon both still work, and revocation works *better*: the party
  that must be reached is the always-on machine rather than the phone.

**When the key is in an approver's Secure Enclave, none of that applies
and nothing changes.** The private half cannot leave, so the holder
produces every signature itself; there is nothing to delegate. Worse, on
iOS a signing key is created with `.biometryCurrentSet`, so the platform
demands presence *per signature* whatever the engine decided. A grant
over a borrowed key can therefore only ever remove the reading, not the
tapping — and a background wake-up cannot raise that prompt at all. That
is a property of the hardware, and it is the reason the two cases get
different answers rather than one compromise.

The artifact: the existing `GrantScope`, an expiry, **both**
fingerprints — so a delegation issued to one machine cannot be replayed
at another — an id for revocation, and the approver's signature over the
whole thing under **its own domain separator**. Not
`ladulas-approval-v1\0`: a standing permission and an approval of one
specific request must never be confusable as bytes.

**Use is reported back.** The honest loss in delegating is that an honest
requester's grant-covered signing stops appearing on the approver at all,
and that is worth fixing rather than accepting: the requester keeps what
it self-approved and hands the list over the next time the two are
connected. The approver's log records those as **an account received,
not a decision made** — the distinction §18 already draws between a
requester's own narrative and the signed artifacts that are evidence.

How it is shown follows from that. A reported use is not an event in its
own right; it is something the grant did. So the activity list does not
gain a row per signature — the **grant** carries a count, and its detail
view lists what it covered. A grant used two hundred times is one line
that says two hundred, which is the number worth reading, and the two
hundred lines are there for whoever wants them.

**Decision Q in full.** *Reversed 2026-12-07 with §6, together with
decisions F and AP: publishing is removed, and documentation will reach an
approver through a sync replica. This is kept as the record of what it was
and why it took this shape; §6 says why it went.* Decision F chose a
snapshot push with live refresh, and the snapshot was the wrong half.
Publishing was an *action* that shipped a project's whole doc set to every
approver, which is a lot of bytes to move on the strength of a guess that
somebody will read them — and the guess gets worse the moment the set is
not only markdown, which it will not be.

**So publishing becomes a state, and browsing becomes a pull.** A project
is marked published on the requester and nothing leaves; an approver that
wants to read one asks for it. The RPCs that exist for the "live" half of
F3 stay, and grow the shape a real browser needs:

* **list** the projects a requester publishes;
* **list a directory**, a page at a time, with a name filter — never the
  whole tree, because a tree is unbounded and most of it is never looked
  at;
* **search by filename** across a project, also paged, because "where is
  the deployment runbook" is the actual question and walking a tree by
  hand to answer it is not browsing;
* **fetch one file**.

**And the approver keeps what it has opened.** The store that held pushed
snapshots is already content-addressed and sealed with the instance's own
key (§10), which is exactly what a cache wants: a page that has been read
stays readable on a phone with no signal, a page that has changed is
visibly a different digest, and nothing is ever stored because somebody
*might* read it.

The exchange, stated rather than glossed: **a project nobody has opened
is not readable offline.** F3 bought that with a push, and a push is what
this is getting rid of. A phone is offline by construction, so this is a
real loss — it is accepted because the alternative is every phone holding
every doc set of every machine it approves for, against the chance that
one page gets read on a bus.

What does not change: the staleness labelling of §6, which was always
computed from digests rather than from having a copy; and every safety
rail, which matters more here rather than less. Paths are canonicalized
against the project root on the serving side, so browsing cannot be
turned into reading arbitrary files from the requester. Names, page
sizes and file sizes are all capped — a directory listing is
attacker-influenced content too, and an approver that asked for one page
should not be handed a hundred thousand names. And everything served is
still requester-asserted context rather than evidence, rendered as
untrusted display content and labelled as such.

**Publishing gets a default worth having**: an instance may be set to
publish, automatically, any project it sends an approval request for. It
is the case that matters — the moment an approver most wants a project's
documentation is while it is being asked to sign something in it — and
having to remember to publish first is how nobody ever has it. It is a
setting rather than the only behaviour, because a machine that signs in
repositories it would rather not name should be able to say so.

The two places an approver reaches a project follow from that: from a
**peer**, which is "what does that machine work on", and from the
**approval card**, which is "what is this change part of".

Open questions resolved 2026-08-08:

* **TTL grants live approver-side.** The grant is the approver's promise:
  requests still flow to the approver and are auto-answered there with a
  passive notification; a compromised requester cannot self-extend a
  grant. Cost accepted: grants don't apply while the approver is
  unreachable. **Superseded in part by decision P**, which is that
  accepted cost coming due: it holds for a key the approver's hardware
  holds, and not for one the requester holds itself.
* **The encrypted store uses age** (`filippo.io/age` as a library), with
  scrypt passphrase recipients — a store backup is recoverable with
  standalone age/rage tooling and the passphrase.
* **Audit log is append-only JSONL** with identity-key-signed approval
  responses stored on both ends; hash-chaining the log itself is deferred.
  — **superseded 2026-12-11 by decision BP.** The log is a SQLite
  database, append-only as before, and its rows are hash-chained: the
  format was being rewritten anyway, which was the cost the deferral was
  avoiding.
* ~~**mDNS/Bonjour discovery lands with the mobile milestone** (Bonjour is
  native on iOS); until then pairing types `host:port`, and the pairing QR
  carries the address anyway.~~ — **superseded 2026-10-14 by decision AW.**
  Discovery landed for desktops and headless boxes, and not for phones at
  all: a phone pairs by scanning the QR, which carries the displaying
  side's identity key and pins the right machine from the first byte, so
  a list a phone browsed would be a strictly weaker channel than the camera
  it already has — and would have brought the iOS multicast entitlement
  and a Swift and a Kotlin half with it.

Still open, to resolve during early implementation:

1. Exact protobuf schema for requests/approvals, and the signed-response
   format (approval-as-artifact).
2. ~~Wake-up registration: how requesters learn which wake-up endpoint (relay
   instance ID, UnifiedPush URL) maps to which paired approver (likely
   exchanged at pairing, updated over the channel)~~ — settled by M9:
   **announced by the approver over the channel, and never exchanged at
   pairing.** The guess had two halves and only the second survives contact
   with a device token.

   A token does not exist at pairing time and does not stay the same
   afterwards. iOS issues one asynchronously, after the user has been asked
   about notifications — which on a phone paired the minute the app was
   installed is minutes later — and reissues it on a restore, a reinstall
   and sometimes an OS upgrade. So a field on `PairRequest` would be empty
   in the ordinary case, would need the announcement anyway, and would make
   a pairing something a wake-up can break, which this section forbids in as
   many words. One mechanism, and it is the update one.

   The approver drives it, for the reason it drives `ReconcileGrants`
   (decision P): it is the side that can always dial. `AnnounceWakeup` is
   idempotent, is authorized by the same half of a pairing as
   `FetchPending` — the caller is a peer this instance agreed may approve
   for it — and carries a route or nothing at all. Nothing at all is a
   withdrawal, which is what switching wake-ups off and having notification
   permission revoked both look like from the requester's side. The
   requester writes the route into the store beside the trust records,
   because the announcing side is asleep most of the time and a route kept
   in memory would be forgotten at every restart and not relearned until
   the phone was next picked up — precisely the moment it was there to
   save.

   **A rotated token is handled from both ends, and needs both.** The phone
   announces a new route the next time it has one, which covers the case
   where somebody is holding the phone. The relay answers
   `WAKE_OUTCOME_UNREGISTERED` when the platform says a token is dead, and
   the requester drops the route on that answer — which covers the case
   where the phone is in a drawer and the requester would otherwise knock
   at a door that has moved for as long as the pairing lasts. Revoking a
   pairing drops the route too, beside the borrowed keys and the
   delegations: a capability that wakes somebody's phone has no business
   outliving the trust it arrived under.

   The announcement carries one thing beyond the route: **until when this
   approver would answer that requester without asking anybody**, computed
   from its own live, undelegated grants. It is what the silent-push
   carve-out is decided from (§20, M9), and it is a hint in the strict
   sense — a requester that ignores it sends the alert it would always have
   sent. UnifiedPush, when it is built, is another `WakeupKind` on the same
   message and needs none of this to change.
3. Keyring library choice (`99designs/keyring` vs `zalando/go-keyring`).
4. ~~iOS first: verify Secure Enclave P-256 + biometry-gated signing
   through the gomobile boundary~~ — settled by M6. The boundary is four
   calls over strings and byte slices, the Go side holds a `crypto.Signer`
   that asks the platform for each signature, and `x/crypto/ssh` re-encodes
   the DER the platform returns. Nothing about a hardware identity reaches
   the transport or the approval engine: they see an identity like any
   other, which answers more slowly.
5. ~~Viewer bridge API shape~~ — settled by M2 and confirmed by M6 on a
   third host: one `http.Handler`, and each host differs only in how a
   method, a path and a body reach it.
6. ~~**Drawing a pairing QR on the requester.** The code a QR carries is
   specified and the phone reads one; what is missing is something that
   renders one. Either the viewer takes its first dependency, or a QR
   encoder is written, or `qrencode` stays the documented step (§12).~~ —
   settled by **decision AE**: the dependency is Go's rather than the
   bundle's. `rsc.io/qr` encodes, this repository renders the matrix to
   SVG, and the bridge serves it on a route beside the avatar's. `qrencode`
   remains what a headless box prints, which was never the part that was
   missing.

## 20. Milestones

1. **M1 — local agent, Linux**: core library skeleton; `ExtendedAgent`
   with request parsing + session-bind; encrypted store; local approval
   via a minimal Wails tray app; policies + audit log. *Replaces 1Password
   on one machine.*
2. **M2 — `ladulas-sign` + shared viewer**: rich git prompts locally; the
   viewer bundle (cards, commit/diff) in the Wails webview.
3. **M3 — desktop↔desktop**: identity, pairing, pinned-TLS transport,
   remote approval, first-response-wins fan-out. *Headless box approved
   from the desktop.*
4. **M4 — remote signing + project publishing**: keyless requester using
   desktop-held keys; `PublishProject`/doc browsing in the viewer; the
   projects verbs on the control surface (§14). The publishing half was
   removed on 2026-12-07 (§6).
5. **M5 — lock states + unlock surfaces**: passphrase-primary cold start
   with a GUI unlock dialog; sealed/locked/unlocked states in the engine;
   suspend/session-lock triggers via logind; seal-on-sleep option;
   `systemd-ask-password` headless unlock; `ladulas lock`/`unlock`.
   *Full daily-driver security posture on desktop and headless.*
6. **M6 — iOS**: gomobile core, SwiftUI shell, viewer in WKWebView,
   Secure Enclave P-256 keys, pairing via QR; biometric app unlock with
   passphrase fallback; poll-on-open approvals (open-app-to-approve until
   push exists). The TestFlight pipeline is already in place from the M0
   groundwork.

   What it turned out to be: an inbox on the requester, because a phone
   never listens and a request has to wait somewhere until it comes (§3,
   §8); a store whose private halves are handles into the Secure Enclave
   rather than key material (§10); app unlock spelled with the wrappings
   the store already had, differing from the desktop only in the access
   control on the keychain item (§10); and a binding surface small enough
   that everything interesting stayed in Go and could be tested on a
   machine with no Apple hardware anywhere near it (§12).
7. **M7 — delegated grants** (decision P) — **built**: the signed
   `Delegation` under `ladulas-delegation-v1\0`, the requester-side engine
   path that applies one before asking anybody, `ladulas grants` showing
   where each promise lives and how much has been done under it, and the
   grouped presentation — a count on the grant, the individual uses in its
   detail view, on both surfaces.

   What it turned out to be: one question at the moment a TTL is agreed —
   whose key is this — answered with `HoldsKey`, and two shapes of the
   same promise sharing an identifier. Reconciliation is a single RPC on
   the requester's `InboxService`, driven by the approver in both
   directions at once, because the approver is the side that can always
   dial. Nothing about it is load-bearing: a delegation that cannot be
   reconciled goes on being honoured until it expires, which is what
   handing it over was for.

   It comes before push deliberately. "Approve for an hour" not working
   with the phone in a pocket is what dogfooding actually complained
   about, and this fixes it for requester-held keys **without any
   wake-up at all**. Push is a different problem — being told a request
   exists — and solves this one only while the app is resident.
8. **M8 — project browsing** (decision Q) — **built, and removed
   2026-12-07** with the rest of §6: publishing as
   state, the paginated directory listing, filename search, fetch-and-keep
   on the approver, auto-publish for the project a request belongs to, and
   the two ways in — from a peer, and from the card asking for a
   signature.

   What it turned out to be: a cache with one rule — a page is here
   because somebody opened it, never because somebody might — and
   everything else following from that rule. The store that held pushed
   snapshots kept its shape and lost its meaning: content-addressed and
   sealed exactly as before, but what it holds is a record of reading,
   with the commit each page was read at, because that is what §6's
   staleness label now compares against. Confinement on the serving side
   is `os.Root` rather than a check, which is the one place in the
   codebase where the filesystem on the other side belongs to the machine
   the design distrusts most.

   The surprise was that every browsing surface has two states rather than
   one, and that the second is not an error. What the publisher says now,
   and what was true when somebody last read it: an unreachable machine
   gets a directory listing made of the pages that have a reader, marked
   as exactly that rather than as the directory. A phone is offline by
   construction, so a browser that answered "could not connect" would be
   useless precisely when it is wanted.

   Naming a project turned out to be the load-bearing detail. Once a
   project is named by the peer that publishes it and the identifier both
   ends derive — rather than by a key an approver invented when something
   arrived — the approval card can link to a project nothing has been read
   of, which is the ordinary case and the thing this milestone was for.
   The name goes in the query string rather than the path, because a
   fingerprint is base64 and every host would otherwise have to remember
   to escape one.

   `projects refresh` did not survive, and the verb that replaced it is
   `projects auto`: the setting rather than the action, which is what the
   whole of decision Q turns out to be.
9. **M9 — wake-ups** (decision G) — **built**: the publisher-hosted relay
   (APNs first, FCM when Android lands), `AnnounceWakeup` over the peer
   channel, and notification actions where the platform allows.

   For iOS specifically, a silent `content-available` push is worth having
   for grant-covered requests even though §11 rules it out for prompting a
   human: nothing is being asked, so a throttled wake that misses degrades
   to the alert push that would have been sent anyway. It works only while
   the app is resident — a terminated app cannot reach its data encryption
   key without a biometric prompt, and a background wake cannot raise one.

   What it turned out to be: one sentence, sent to a service that is told
   nothing else, at the one moment it is worth sending. The relay holds an
   opaque identifier and a device token and never learns a request, a
   fingerprint or a peer; the notification says the same words whoever
   asked and whatever they asked for — one of two sets of them since
   decision S, chosen by a subject the caller sends and this repository
   enumerates; and the payload is asserted whole in
   a test, because a test that looked for particular leaks would pass the
   day somebody added a field nobody thought to look for.

   §19's second open question answered itself once a device token was a
   real thing rather than a field: it does not exist at pairing time and
   does not stay the same afterwards, so there is one mechanism and it is
   the announcement (§19). Rotation needs both ends — the phone announces
   a new route when somebody is holding it, and the relay's
   "nothing is registered here" is what rescues a requester knocking at a
   phone in a drawer.

   The carve-out came out narrower than it was written. It is not "silent
   for grants" but "silent first, then loud", decided from a timestamp the
   approver announces and re-checked against whether the request is still
   parked twelve seconds later — so the quiet wake is an optimization on
   the loud one rather than a substitute for it, and a phone whose grant
   was revoked a second ago is woken quietly once and then asked properly.
   The iOS notification lost its Approve and Deny in the process, and the
   reason is the same one that makes a background wake useless on a
   terminated app: both buttons end at a Face ID sheet, and a Deny that
   ends at a sheet is a Deny people learn to tap without reading (§11).

   Everything here is layered on M6 and nothing is load-bearing, which is
   the test the milestone is actually judged by: with the relay pointed at
   a closed port, a request is still parked, poll-on-open still finds it,
   an approval still happens, and a fresh pairing still completes.
10. **M10 — Android** (intent, not started): Kotlin shell, Keystore P-256
    keys, the opt-in foreground-service live connection; Windows/macOS
    desktop parity. It is the one milestone in this list that has had no
    code written for it, and the numbering is deliberate rather than
    chronological — M11 and M12 landed first because dogfooding asked for
    them.
11. **M11 — portable keys** (decision S) — **built**: generating and
    importing a store-resident key on the phone, the LocalAuthentication
    gate in front of every signature made with one, and handing one to a
    paired peer — passphrase on the way out, an explicit acceptance on the
    way in, and the transfer written into both audit logs. The desktop half
    is a receiver and a `keys send`, because the store code is already the
    same code (§10). The receiver had no window until 2026-08-19: the
    control calls were there from the start and the CLI used them, and the
    desktop application listed neither what had arrived nor a way to answer
    it, so a key sent to a laptop looked from the sending side like a key
    sent into nothing.

    What it turned out to be: almost nothing in the store. `Vault` already
    decided per key rather than per instance, so a portable key on a phone
    is a key with no handle and every path it touches — listing, signing,
    lending over `RemoteSign`, removing — was code the desktop had been
    running since M1. What had to be built was the two ends and the road
    between them.

    The road is the surprise. A send is a queue entry first and always,
    because half the peers here cannot be dialled: a desktop is pushed at
    with `OfferKey`, and a phone is woken and comes to collect with
    `CollectKeyOffers` — the shape a parked approval already had. The
    acknowledgement rides on the next collection rather than having a call
    of its own, which makes a lost answer cost a redelivery instead of a
    key, and left exactly one case that had to be handled by hand: an offer
    accepted before its acknowledgement got out would otherwise be
    redelivered for ever, so a key the receiver already holds is
    acknowledged rather than refused.

    Two things came out honest rather than clean. The relay's alert body
    was one fixed sentence, so a phone woken about a key would have been
    told a signature was pending — the wake-up carries a subject now, and
    §11's claim about what a relay learns is one bit weaker for it. And the
    per-signature prompt on a portable key is LocalAuthentication, which is
    the app's promise rather than the enclave's; it is written down as that
    in §10 rather than presented as the same gate under a different name.
12. **M12 — the phone's keys in the agent** (decision T) — **built**: a key
    held on the phone appears in the desktop's agent socket and answers an
    ssh login, which is the half of "keyless requester" that M4 built for
    two desktops and no phone. The pieces are the announcement that replaces
    dialling a holder for its key list, the parked signature that replaces
    dialling it for a signature, the per-key setting for what an agent is
    offered, and — on the phone — a way to say that a paired machine may
    use its keys at all.

    What it turned out to be: three seams that already existed, pointed at
    a fourth case. What a holder offers was already remembered in the store
    (decision N), so a phone only had to be able to write to it from its
    own side; a request was already parked and woken for an approver that
    collects (§3, M6, M9), so a signature only had to be allowed to ride
    along with the payload; and a signature was already produced from a
    reconstruction of that payload by the holder's engine (§8, M4), which
    is the code both roads now end at.

    The uncomfortable discovery was the pairing rather than the keys.
    Nothing on the phone could grant a paired machine the use of a key: the
    permission existed, `ladulas peers allow --key` set it, and the device
    most likely to be holding the interesting key had no way to say yes.
    Until that was fixed the announcement was correct and empty, which is
    the least useful kind of correct.

    Then the first real login was refused by Ladulås itself, and the reason
    was two milestones old: ssh authenticates with
    `publickey-hostbound-v00@openssh.com`, not `publickey`, so the payload
    classified as opaque and the hard rule denied it before anybody was
    asked. §4's verified mechanics had been verified against the RFC and not
    against what ssh sends. The fix is worth more than the bug cost: the
    hostbound blob carries the server's host key *inside* the signature, so
    a phone deciding a login for a machine it does not trust now reads the
    destination out of the bytes instead of believing the requester, and a
    requester that claims a different one is refused. The audit entry naming
    the method is the only reason this took minutes to find — which is the
    argument for keeping opaque denials descriptive rather than tidy.

## 21. The public surface, and what nothing here checks

`pkg/` is a published import path, and the packages under it — `agent`,
`apns`, `approval`, `avatar`, `bridge`, `gitctx`, `hardware`, `identity`,
`keystore`, `peer`, `peercred`, `project`, `protocol`, `relay`, `sshsig`,
`storepb`, `transport`, `trust` and `tunnel` — are out there because a
mobile core built out of this module reaches them. `tunnel` is the one a
core links only by asking for it (decision BA). A phone is a peer and not a
client: it opens a store, serves an approval engine, holds keys in
hardware, dials the peer channel and renders the viewer bundle's diff pane,
which is what `ladulasd` assembles, arranged for a device that sleeps. So
"what a bound core needs" turns out to be very nearly everything that is
not the desktop, and §18 is why the promise is still not made with it.

`internal/` is what nothing outside this module can reach, and that is
the whole of the distinction. Everything below is a consequence of the
other side of the seam being built somewhere this repository cannot see.

### What a phone needs from `pkg/`, and the rule that was wrong

**Two things, both checked.** Every package under `pkg/` has to compile
for the phone platforms (android/arm64 and amd64, ios/arm64), and no
package a phone links without asking may bring a desktop-only dependency
with it: the Tailscale stack under tailcat, gVisor, the Prometheus client.
`internal/phonebuild` checks both as part of `go test ./...`, the second
with an allowance for the packages a core opts into — `pkg/tunnel`, which
is tailcat (decision BA). The cross-compile runs without cgo, so it finds a
package that cannot be built for a phone at all and not a linker problem;
the device build is still the consumer's, and §21's list below still says
what only a phone notices.

**It used to say something else, and it was wrong.** This subsection was
"the gomobile constraint on exported signatures": that `gomobile` binds
strings, signed integers, booleans, `[]byte`, errors and the bound
package's own types, so a `pkg/` signature taking a map, a slice of
structs, an interface or an unexported type would compile here and fail to
bind, with nothing on this side to catch it — and CLAUDE.md told every
change to `pkg/` to say so out loud. The first half is true of the package
`gomobile` is handed. The second does not follow, because that package is
the consumer's: `gomobile bind` binds `ladulas-apps/mobile` and nothing
else, and `mobile` reaches `pkg/` through `mobilecore`, which is ordinary
Go. A slice of structs in `pkg/bridge` is a slice of structs to
`mobilecore`. It was established by binding the apps' surface against this
module after the tunnel work (decisions AV–AZ), whose `pkg/` signatures
took interfaces and slices of structs freely and which the rule had flagged
six times: `gobind` exited cleanly with nothing skipped. Where the type
rules do bite, the fix is an adapter in `mobile/`, which the apps' own
documents already said.

What the rule cost while it stood: signatures drawn around a constraint
that was not there — deadlines as Unix nanoseconds, `peer.TunnelStatus`
returned by pointer "because gomobile binds structs by pointer only",
strings of JSON where a slice would do — and, worse, the belief that
keeping tailcat out of `pkg/` was a binding requirement rather than a
choice about what a phone links, which is what kept the engine in
`internal/` where a phone could not use it. **Do not reinstate a type
rule on `pkg/`** on the strength of those comments; they describe the old
belief. The checks above are the constraint.

Versions flow the same way. A consumer pins a pseudo-version of `main`
rather than a release, deliberately: a tag per consumer-visible change is
a tag for every one-line fix, and the thing worth having — knowing
exactly which commit is inside a given build — is what a pseudo-version
already is. The cost is that `main` has to stay green, because nothing
can be built out of a commit that does not compile.

### What else nothing here checks

This is the part worth reading before concluding that something is fine.

* **An acceptance that needs a phone.** M6 — a phone paired to a headless
  instance approving a real commit — and M12 — a key on the phone signing
  an SSH login through the agent socket of a machine that holds no key at
  all — need a device and a signing identity that this repository's CI
  does not have (§20). A regression in `peer`, `agent` or `approval` that
  only a phone would notice is not noticed here.
* **The icon.** The hand-made drawings are in `internal/branding/source/`,
  and `make icons` composes the app icon's master
  (`internal/branding/icon-1024.png`, which the Linux packages need) and
  the embedded copies from them. The test in `internal/branding` catches a
  stale copy of anything in this repository; it cannot catch a copy kept
  anywhere else.
* **The daemon harness.** `startPeerInstance`, `buildCLI`, `buildSigner`
  and the `testutil` helpers are not exported. Publishing a test harness
  would be a second public surface for the sake of about three hundred
  lines, and a duplicated harness fails loudly when it drifts, which is
  the failure mode to prefer.

### What was rejected

Building `Mobile.xcframework` here and publishing it as a versioned
binary — a SwiftPM `binaryTarget` with a checksum, say — keeps every
package `internal/` and leaves nothing to bind against. That is a
genuinely smaller public surface, and it was turned down for the release
path it implies: a macOS runner inside this repository's CI, the relay URL
baked in on this side of the seam rather than by the application that
talks to it, and a release of this module standing between every change
made here and the consumer that needs it. The public surface is the price
paid for a consumer that can move at the speed of a `go get`.
