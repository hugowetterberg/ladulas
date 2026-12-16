# Ladulås — operations

For somebody running an instance, or working out why one is not signing
anything. It assumes the reader is at a terminal on the machine, or has
SSH to it, and that they are the account the instance belongs to — that is
the whole of the authority model
([architecture §14](architecture.md#14-management-surface-the-control-socket-and-cli)).

| Document | What it settles |
|---|---|
| [`README.md`](../README.md) | What the repository holds, how to build and run it, every configuration flag, and what is still missing. |
| [`docs/architecture.md`](architecture.md) | How the service is built: roles, process model, subsystems, protocol, and the decisions behind them. |
| **`docs/ops.md`** (this) | Running it: dependencies, ports, bootstrap order, failure modes and what to do about each. |
| [`docs/observability.md`](observability.md) | Every metric the daemon and the relay export, and what a change in one means. |

What this document does **not** cover: why anything is built the way it is
(architecture), or what an individual metric means (observability) — each
failure mode below names its signal, and observability defines it.

> **There is no cluster and no deployment pipeline for the daemon.** It is
> a systemd **user** unit on a laptop or a headless box, one process per
> logged-in account, installed with `go install`. "Operations" here means
> one person's machines. The relay is the only piece that is a service in
> the ordinary sense, and there is exactly one of it.

## What the service is

An instance is two halves that fail separately, and knowing which half is
broken is most of the triage:

* **The outer half** — the agent socket, the control socket, the audit log
  and the lock state. It exists from the moment the process starts and does
  not need the store. A daemon in this state answers `ladulas status` and
  `ladulas unlock`, lists no keys, and signs nothing.
* **The inner half** — the vault, the approval engine and the peer
  channel. It is built by unsealing and destroyed by sealing.

**A sealed instance is not a broken instance.** It is the state every
daemon comes up in unless the keychain is enrolled, and the fix is a person
typing a passphrase. Almost everything below that looks like a failure is
this, and `ladulas status` says so in one line.

## Components

| Repository path | What it is to us |
|---|---|
| `cmd/ladulasd` | The daemon. What runs under `ladulas.service`, and what it starts beside itself (decision BO): the sync process as `ladulasd child sync` and the broker as `ladulasd child broker`, on every machine. The sync process migrates its database as it starts; `ladulasd sync migrate` is what imports psync's configuration. |
| `cmd/ladulas` | The management CLI, and — in a build with `-tags gui` — the desktop application, `ladulas gui`. Both are clients of a running daemon; neither opens the store (decision Z). |
| `cmd/ladulas-sign` | The git signer, run by git as `gpg.ssh.program`. Not a service. |
| `cmd/ladulas-relay` | The wake-up relay. One instance, on guppy, on the tailnet. |
| `pkg/` | The packages a mobile core builds against, which is why they are not `internal/` (§18, §21); `pkg/tunnel` is the tailcat engine, which a core links only by asking (decision BA). |

## Deployment shape

| Role | Configuration | Runs |
|---|---|---|
| Desktop instance | `contrib/ladulas.service`. `LADULAS_UNLOCK=ask-password`, suspend and session-lock triggers on | One per logged-in account, `~/go/bin/ladulasd` |
| Desktop application | `contrib/nu.wetterberg.ladulas.desktop`, started at login by the session's autostart and attached to the daemon over the control socket. Not a unit | Zero or one per session, `~/go/bin/ladulas gui` |
| Headless instance | `contrib/ladulas.service` with `LADULAS_CONSOLE=off`; approvals come from a paired peer | One per account on the box |
| Broker | Not a unit: `ladulasd` starts it as its child on every machine, trusted or agent (decision BO). On an agent machine it is where `ladulas exec` and `ladulas mcp serve` arrive before going to a trusted machine | One per instance, `ladulasd child broker` |
| Sync | Not a unit: `ladulasd` starts it as its child (decision BO). Nothing: it migrates its own database at start. `ladulas child start sync` after `ladulas child` says it is blocked and the cause is fixed | One per instance, `ladulasd child sync` |
| Relay | `~/.local/bin/ladulas-relay` under a user unit bound to guppy's tailnet address, APNs key through systemd `LoadCredential=` | Exactly one |

**There is one unit on a desktop too, and the window is not it.** Until
decision Z there were two — `ladulas.service` and `ladulas-tray.service` —
and they were alternatives rather than companions, because the tray was an
instance in its own right and the two fought over the agent socket: the
second to start lost it and exited saying an agent was already listening, an
error naming the socket rather than the mistake. They declared `Conflicts=`
on each other so systemd refused first. Both are gone: the desktop
application holds no keys and serves no socket, so it starts from a
`.desktop` entry beside the daemon rather than instead of it, in any order,
as many times as somebody clicks it.

### Installed from a package rather than `go install`

Two things move. The binaries are at `/usr/bin` instead of `~/go/bin`, which
is what the packaged units' `ExecStart` says — `package()` rewrites the
`%h/go/bin` that `contrib/ladulas.service` carries for the `make install`
case. And the units themselves come from `/usr/lib/systemd/user/` rather than
`~/.config/systemd/user/`, so a hand-copied unit from an earlier install
**shadows the packaged one and keeps pointing at `~/go/bin`**: an upgrade
then changes nothing, and the running daemon is whatever was last
`go install`ed. `systemctl --user cat ladulas` says which file is in force,
and that is the check when a packaged upgrade appears to have done nothing.

The same crossing runs the other way when you want the tree on a box the
package owns: `ExecStart` is `/usr/bin/ladulasd`, so installing into
`~/go/bin` and restarting brings the packaged binary back up and changes
nothing. `make install-dropin` writes a drop-in overriding `ExecStart` to
the installed `ladulasd`, and `make uninstall-dropin` removes it;
`systemctl --user show ladulas.service -p ExecStart --value` resolves the
unit and every drop-in together, which `cat` does not.

The packaged `contrib/ladulas-relay.service` is generic — site values in
`~/.config/ladulas-relay/env`, the `.p8` at
`~/.config/ladulas-relay/apns.p8`. The relay running on guppy predates it and
has its address and key ids in the unit body; the row above still describes
that one.

**Replicas are not a thing here, and adding one would break the store.**
The store document is held whole in memory and rewritten whole on every
change, with no lock and no compare-and-swap, so a second process opening
it can silently discard everything the first has learned
([decision L](architecture.md#14-management-surface-the-control-socket-and-cli)).
One process owns `store.age`; every other path to it goes through the
control socket.

The relay is not replicable either, for a smaller reason: its state is a
JSON file it rewrites, and two of them would each hold half the devices.

## Runtime dependencies

| Dependency | Needed for | What happens without it |
|---|---|---|
| A person with the passphrase | Unsealing after every restart | The daemon serves, lists no keys and signs nothing, until somebody runs `ladulas unlock` |
| logind over D-Bus | Lock on suspend and session lock | The daemon starts and says so; the store stays unlocked through a suspend, which is the security posture silently weakened |
| Secret Service keyring | Only if `ladulas keyring enrol` was run | Falls back to the passphrase, which is the default posture anyway ([decision I](architecture.md#10-keys-and-key-storage)) |
| A reachable paired peer | Approving on a keyless or headless box | Requests reach nobody and time out; `source="no_approver"` |
| The tailnet (or any IP path) | Peer links, and reaching the relay | Peers go offline; the phone can neither collect nor be woken. Nothing is lost — requests wait as long as the requester does |
| A DERP region (tunnel upgrade only) | The tunnel's server coming up, and any tunnel set-up | The tunnel stays down and every peer keeps its direct path. The region is persisted, so a region that is gone stays gone until a deliberate `ladulas tunnel derp-map … --repick` ([decision AX](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)) |
| The relay + APNs | Waking a phone that is not already polling | Approvals degrade to poll-on-open. **ssh authentication does not degrade** — it needs the wake-up, so a phone-held key stops being advertised |
| `git` on PATH | `ladulas-sign` collecting commit context | The signer still signs; the prompt loses the diff and the branch |

**Truly required: the daemon's own store, and a person to unlock it.**
Everything else in that table degrades to something the design already
calls a normal state.

## Endpoints and ports

| Endpoint | Default | What is on it |
|---|---|---|
| Agent socket | `$XDG_RUNTIME_DIR/ladulas/agent.sock` | The SSH agent. `SSH_AUTH_SOCK` points here. 0600 in a 0700 directory, plus a peer-uid check |
| Control socket | `$XDG_RUNTIME_DIR/ladulas/control.sock` | `SigningService` (`ladulas-sign`) and `ControlService` (the CLI). HTTP/1.1, and HTTP/2 with prior knowledge for the broker's `RemoteMCPSession` streams (decision BG) and `Observe` (decision CE). Same gate |
| Broker socket | `$XDG_RUNTIME_DIR/ladulas/broker.sock` | `BrokerService`: `ladulas exec`, `ladulas commands list` and the `ladulas mcp serve` sessions. HTTP/1.1 and HTTP/2 with prior knowledge, as the control socket. Same gate as the control socket |
| Sync sockets | `$XDG_RUNTIME_DIR/ladulas/sync.sock`, `sync-mcp.sock` | The sync process's local API (`ladulas sync`, the window) and its MCP tools (`ladulas sync mcp`). Same gate as the control socket. None between it and `ladulasd` (decision BO) |
| Peer channel | TCP 7373, on the tailnet **and** the local network, whichever the machine has; loopback only when it has neither | Pinned-TLS connect RPCs from paired instances. `ladulas listen` says what was chosen and what was passed over; public binds need `--peer-listen-public` |
| Pairing discovery | UDP 5353 multicast (mDNS), shared with Avahi | `_ladulas-pair._tcp`, announced only while a PIN is on screen and browsed only while a joining screen or `ladulas pair --join` is listing ([decision AW](architecture.md#7-identity-pairing-and-trust)). Nothing is sent or listened for at any other time; a firewall that drops it costs the list, never the pairing |
| Tunnel (opt-in) | **off**; when on, a UDP socket on a random port, plus outbound HTTPS/WebSocket to the DERP region | The long-lived tailcat server ([decision AX](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)). Nothing new listens on TCP: inside the tunnel the peer handler is served on 7373 behind its own gate, reachable from anywhere the DERP region is, for client keys paired machines offered. The first start ever also fetches `https://tailcat.dev/derpmap.json` (or the configured map) to pick the region; no later start does |
| Daemon debug | **off** | Prometheus metrics and pprof, when `LADULAS_DEBUG_ADDR` names an address |
| Window debug | **off** | The desktop application's own Go runtime metrics and pprof, when `LADULAS_GUI_DEBUG_ADDR` names an address. The one to reach for when `ladulas gui` itself is large or slow: `go tool pprof http://<addr>/debug/pprof/heap` |
| Relay API | TCP 8443 (guppy's tailnet address) | `RelayService`, cleartext HTTP/2 by design — WireGuard is the transport security |
| Relay debug | `127.0.0.1:8444` | Prometheus metrics and pprof |

**Nothing authenticates the debug ports.** A heap profile of an unlocked
daemon is a copy of a heap that holds the store key, and the relay's holds
a push key and a device list; the address they are bound to is the whole of
the protection, and a non-loopback bind is logged as the widening it is.

## Data flows

### 1. Signing with a key that is here

```
ssh / git ──▶ agent or control socket (uid-checked)
                │  parse: SSHSIG, or RFC 4252 §7 / hostbound blob (§4)
                ▼
          approval engine ── hard rules ─▶ deny, audited
                │           ── policy / TTL grant ─▶ approve, notified
                ▼
          fan out to eligible approvers: local prompt, paired peers
                │  first response wins, everyone else cancelled
                ▼
          sign with the vault's key ──▶ audit: decision, then signature
```

The weight is in the fan-out and the timeout. An SSH login has about two
minutes before sshd gives up regardless of what the policy says; a git
signature has minutes to spare because git waits happily. A request that
reaches no approver is not an error until it times out — it sits, which is
why `pending` and `no_approver` are different signals.

### 2. Signing with a key that is on a phone

```
ssh ──▶ agent ──▶ key resolves to a borrowed key (decision N/T)
                    │
                    ├─ holder polling? ──▶ hand it down the open poll
                    │
                    └─ no poll ──▶ park in the inbox
                                     │
                                     ▼
                              relay ──▶ APNs ──▶ phone
                                     │
                       phone opens/wakes, FetchPending ◀────┘
                                     │
                       holder's own engine decides and signs
                                     │
                       AnswerPending ─▶ signature ─▶ ssh
```

**The wake-up is load-bearing on this path and only this one.** Everything
else degrades to poll-on-open; an ssh login cannot, because of
`LoginGraceTime`. That is why a holder with no wake-up route is not
advertised in the agent's identity list at all
([decision T](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)).

### 3. Waking a phone

```
requester ──(signed RelayCall, https or tailnet http)──▶ ladulas-relay
                                                            │
                                             devices.json lookup by
                                             opaque instance id
                                                            │
                                                            ▼
                                              APNs (api.push.apple.com)
                                                            │
                                                   empty payload,
                                              one of two fixed sentences
                                                            ▼
                                                          phone
```

The relay is never told a request, a fingerprint or a peer. What it can
learn from a full read of its database is which devices exist and roughly
how often somebody signs something. A dead token answers
`WAKE_OUTCOME_UNREGISTERED`, the registration is dropped as that is
counted, and the requester drops the route — which is the half of token
rotation that works while the phone is in a drawer.

## Where state lives

| Store | Path | Authoritative for |
|---|---|---|
| The encrypted store | `~/.local/share/ladulas/store.age` | Keys, identity key, trust records, pending pairings, grants, wake-up routes, borrowed-key cache, and the tunnel setting, keys, persisted DERP region and each peer's tunnel offer, and the `local://` secrets env files resolve from (decision BD) with their strict marks (decision BP), the strict marks on Vault paths and the Vault paths resolutions have read (decision BP, step 5), and the introductions ledger and remembered declines (decision CF) |
| The audit log | `~/.local/share/ladulas/audit.db` (SQLite, WAL) | Every request, decision, signature and transfer, hash-chained (decision BP). Outlives the store's key deliberately. `audit.jsonl.imported` beside it is the JSONL log from before, kept after its one import |
| The policy | `~/.config/ladulas/policy.json` | Auto-approve, deny and prompt rules for signing. Re-read on SIGHUP and on `Reload` |
| The tool rules | `~/.local/share/ladulas/rules.db` (SQLite, WAL) | Rules for tool-use and secret-resolution requests, and read-only auto-approval (decision BC), each row signed with a key derived from the store's data key (decision BP). Written by the daemon for the desktop, the terminal and `ladulas rules`; loaded at the unlock and on `Reload`, empty while sealed. `~/.config/ladulas/tools.json.imported` is the file they were kept in before, kept after its one import |
| Env-file configuration | `~/.config/ladulas/secrets/config.json`, `profiles.yaml` | ttrun's Vault address, cache setting, `api://` template and profiles, in ttrun's format (decision BD). Read per resolution |
| Broker configuration | `~/.config/ladulas/broker/commands.json`, `mcp.json` | The published commands and MCP servers, in docat's format, brought in by the first-unlock import (decision BD). Values may reference secrets, resolved by `ladulasd` per approved run or session (decision BQ); never resolved values |
| Sync's database | `~/.local/state/ladulas/sync/sync.db`, backups beside it in `backups/` | Parent folders, the index, rules and their history, peers' watermarks, conflicts and trash rows, chat. Migrated by the sync process as it opens it, after a backup (decision BI) |
| Sync's per-folder directory | `<parent folder>/.ladulas-sync/` (`.psync/` until migrated, decision BN) | Temporary files, conflict losers and the trash of one parent folder; its presence says the folder's disk is there |
| Relay registrations | `%S/ladulas-relay/devices.json` | Device tokens by opaque instance id. The whole of the relay's state |

A data directory from before 2026-12-07 may also hold `projects/` and
`versions/`, the sealed pages and working-tree snapshots of project
publishing ([architecture §6](architecture.md#6-project-publishing-and-doc-browsing)).
Nothing reads them, and the daemon removes both the next time the store is
unlocked, saying so at info level.

The store is a plain age file with scrypt passphrase recipients, so
`age`/`rage` plus the passphrase opens a backup of it with no Ladulås
involved. That is the recovery path of last resort and it is deliberate.

**Backing up the databases.** `rules.db` is useless without the store it
was written under: its rows are signed with a key derived from that store's
data key, and a copy restored beside another store verifies nothing. Back it
up with `store.age` and `dek.age`, or keep `ladulas rules export` output,
which any instance can import. `audit.db` is in WAL mode, so a copy of the
file alone while the daemon runs can miss the newest entries, which are in
`audit.db-wal` until a checkpoint. Copy the three files together, or take
the copy with `sqlite3 audit.db ".backup audit-copy.db"`, which is
consistent whatever the daemon is doing. A restored `audit.db` that is
older than the one it replaces verifies: the hash chain catches an entry
changed or removed in the middle, not rows missing from the end
([decision BP](architecture.md#10-keys-and-key-storage)).

## Bootstrap order

1. **`go install ./cmd/ladulasd ./cmd/ladulas`**, then
   `systemctl --user enable --now ladulas.service`. Order does not matter
   here any more: a daemon with no store comes up uninitialised and serving
   rather than exiting, which used to be a restart loop under
   `Restart=on-failure`.
2. **`ladulas init`** — creates the store, the identity key and the default
   policy through the running daemon, and leaves it unlocked. Asks for the
   passphrase twice.
3. Nothing for sync: the sync process `ladulasd` starts (decision BO)
   creates and migrates its database once the store is unlocked.
   `ladulas child` shows it running. On a machine that ran psync, see
   [moving a machine from psync](#moving-a-machine-from-psync-to-ladulas-sync)
   first.
4. **`ladulas keys generate <name>`** — or `keys import`. Add the public
   half wherever it needs to go; nothing does that for you.
5. **`ladulas pair --listen --tier <trusted|agent|this-agent>`** on the
   machine displaying the PIN and **`ladulas pair --address <host:port>
   --pin <PIN>`** on the other (or `--code` with the full code, which needs
   no address), then **`ladulas pairings approve`** if the
   confirmation outlived the command. The tier is required and settles
   both sides; the joining side has no flag of its own
   ([decision BF](architecture.md#7-identity-pairing-and-trust)). A trusted
   pairing lends every key; an agent machine borrows only what step 6
   lends it.
6. **`ladulas peers allow <peer> --approve --key <label>`** (or
   `--all-keys`) — the separate decision that lends a key. Its flags
   describe the state wanted, so anything left out is withdrawn. A pairing
   that skipped this is correct and useless, which is
   [M12's discovery](architecture.md#20-milestones).
7. **`make install-env`**, and set `gpg.ssh.program`/`user.signingkey` for
   signing. That writes `SSH_AUTH_SOCK` into `~/.config/environment.d/`,
   which reaches everything systemd starts from the next login; a session
   systemd did not start — an `ssh` into the box, a bare TTY — still needs
   `export SSH_AUTH_SOCK=$XDG_RUNTIME_DIR/ladulas/agent.sock` in a shell rc.
8. **`ladulas doctor`**, which is how you find out that any of the above did
   not take.

Out of order, the failures are quiet rather than loud: a pairing with no
key allowed announces an empty key list, and an agent socket exported
before `init` lists nothing.

## Failure modes

### `ssh-add -l` says "Could not open a connection to your authentication agent"

The variable is unset, or points somewhere with nothing listening. It is
not a fault in the daemon, and the daemon cannot see it: `SSH_AUTH_SOCK`
lives in the environment of whatever shell is asking.

**Action:** `ladulas doctor`. It says which of the three it is — unset,
pointing at another agent, or pointing at a path that does not answer — and
names the remedy. Step 6 of the bootstrap order above is the one that gets
skipped.

### `ssh-add -l` lists keys, but not the ones Ladulås holds

Worse than the above, because everything appears to work. `SSH_AUTH_SOCK`
is pointing at a different agent — GnuPG's `gpg-agent-ssh.socket` is the
usual one, since it is enabled on many desktops and wants the same variable
— and every login and signature goes to it, unapproved, with keys Ladulås
never saw.

**Signal:** `ladulas doctor` reports the variable pointing elsewhere and
names the agent it guesses from the path. Ladulås's own metrics stay flat
while ssh works fine, which is the tell.
**Action:** `make install-env` orders Ladulås's `environment.d` snippet at
50, ahead of a user's own `90-`; if something later in the ordering is
setting it, that is the thing to remove.

### `tsh` says "failed to add one or more keys to the agent"

`tsh` parks the certificate it just minted in whatever `SSH_AUTH_SOCK`
names, on every login, and treats a refusal as fatal for the whole
command — `tsh version` included, because the login path runs first.
Since 2026-09-29 the agent takes the key
([decision AU](architecture.md#10-keys-and-key-storage)), so on a current
build this means one of three things: the daemon is the older binary
([the change that was tested is not the change that is running](#the-change-that-was-tested-is-not-the-change-that-is-running)),
the store is sealed, which parks nothing because a sealed machine holds
nothing usable, or the parked set is at its limit of sixty-four.

**Signal:** `journalctl --user -u ladulas` has a `refused an agent
key-management request` line with the reason; `ladulas status` says
`sealed`, or `Parked keys 64`.
**Action:** unlock, or `ladulas keys list --local` to see which session
has been filling the agent and `keys forget` to make room. A machine
with `TELEPORT_ADD_KEYS_TO_AGENT=no` set from before the change can have
it unset: the workaround costs `tsh` the ability to forward its
certificate, and nothing needs it now.

### A tool's login is gone after a restart

A key a program parked in the agent lives in the daemon's memory and
nowhere else, and a restart or a seal drops it
([decision AU](architecture.md#10-keys-and-key-storage)) — which is what
happens with `ssh-agent` too, and is the semantics every tool that calls
`ssh-add` was written against. `tsh` logs in again; `ssh-add` is run
again. Nothing was lost that the program cannot re-create, and nothing
here will ever accumulate expired certificates across reboots.

**Signal:** `ladulas keys list --local` is empty where it was not, and
`ladulas audit` has a `parked key` line reading `dropped with the seal`
for each.
**Action:** none, unless the key was one worth keeping, in which case
`ladulas keys promote` next time it is parked takes it into the store,
where it survives.

### A grant was made and the login still asks

A promise is matched by strict equality on the key, the kind, the user
name, the proven host key and the session (§9). If any one of them differs
from what the login derives, the grant covers nothing and there is no
error anywhere — it sits in `ladulas grants list` looking as though it
should have worked.

The two ordinary causes, both about `ladulas ssh-grant`:

* **A different session.** The promise is scoped to the session it was
  asked from (decision U), so a grant taken in one terminal window does not
  cover a `git push` in another. Answer with the **Machine** reach on the
  card, or ask again in the shell doing the work.
* **A server too old for `publickey-hostbound-v00@openssh.com`.** A login
  that method cannot cover derives an empty destination, and a promise made
  with a host key in it does not match one without (§4). OpenSSH 8.9 and
  later on both ends is the requirement.

**Action:** `ladulas audit` shows what the login's request actually looked
like beside the grant's scope, which is where the difference is visible.

### Every ssh login is refused, with `agent refused operation`

ssh says nothing useful about why; the audit log does. Historically this
was **the request classifying as opaque**: OpenSSH ≥ 8.9 authenticates with
`publickey-hostbound-v00@openssh.com` rather than `publickey`, and an agent
that knows only the RFC 4252 blob denies the real one by hard rule, before
anybody is asked. It cost most of a debugging session in M12 and the fix is
in; what is left is the shape of the symptom.

**Signal:** `ladulas_approval_decisions_total{source="hard_rule"}` rising
with every login, and an audit entry naming the method.
**Action:** read `ladulas audit`. A hard-rule denial names what it refused.
If it is a classification failure against a client nobody has tested,
that is a bug in `pkg/agent/classify.go` rather than a configuration
problem.

### The agent lists nothing and nothing can sign

**Signal:** `ladulas_lock_state{state="sealed"} 1`, or `ladulas status`
saying `sealed`. The store gauges are absent rather than zero.
**Action:** `ladulas unlock`. If a `systemd-ask-password` prompt is
standing in somebody else's session, `status` says so — either answers, and
whichever wins withdraws the other. After a reboot this is the expected
state, not an incident.

### A signature hangs and then times out

**Signal:** `ladulas_approval_decisions_total{source="timeout"}` or
`{source="no_approver"}`; `ladulas_peers{state="online"}` at zero on a box
that has no local approver.
**Action:** on a headless box, check that a peer is paired and reachable —
`ladulas status` lists both. `no_approver` means the engine had nowhere to
send it at all: nothing retries that into working, and on a machine whose
only approver is a phone it means the phone has no route and is not
polling.

**A `timeout` now means an hour went by**, not five minutes
([architecture §9](architecture.md#9-approval-engine-and-policies),
decision AJ), so it says something rather different than it used to: not
"somebody was slow" but "nobody answered all morning". `ladulas policy
show` prints the budget in force and the desktop's Settings screen
changes it. Two consequences worth having in mind before reading the
graph. A hung `git commit` is now hung for an hour, so somebody reporting
a stuck terminal is describing a request that is still waiting and can
still be answered — from the desktop window, from a paired phone, or by
starting `ladulas tui` on the box now, which picks up what is already
waiting (decision AL). And the wait histogram's
buckets go to 3600s to match, so a p99 read off an older dashboard is
comparing against a scale that has changed.

**Not to be confused with the denial that names a peer.** Until 2026-08-19
a refusal reading `<peer>: no approver is available to answer` was a
different failure wearing the same source: the peer had answered, instantly,
to say it had nobody to ask, and that answer won the fan-out against the
local prompt before anybody could look at it. Every signature on the machine
failed at once and deterministically, and unpairing the peer was the only
cure. It is fixed — a peer's `no_approver` is a report and not a decision
([decision AC](architecture.md#9-approval-engine-and-policies)) — so the
tell is worth keeping: a `no_approver` denial that carries a peer's name
and arrives instantly rather than after a wait is this, and means the
binary predates the fix.

### A key that is on the phone is missing from `ssh-add -l`

This is usually correct behaviour rather than a fault, and there are three
different reasons for it.

**Signal:** `ladulas_borrowed_keys{state="unreachable"}` non-zero, or the
key absent from `ladulas keys list` entirely.
**Action:** `ladulas keys list` shows borrowed keys whether or not the
holder is there, with a last-seen — that is the surface that can tell the
truth, because the agent protocol has no way to say "present but
unavailable". Then, in order: the holder may not have announced a wake-up
route (notifications off — the key is deliberately not advertised), the
key may have its agent-offer setting off (still signs when named), or the
peer may never have been allowed the key.

**A holder that is reachable but has nobody at it — sealed, or with its
window closed — no longer fails the signature.** It answers `no_approver`
instantly, that counts as a report rather than a decision, and the next
holder of the same key is asked
([decision AT](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)).
With one holder nothing changes and the refusal names it. With two, the
tell is a `DEBUG` line on the requester, `a holder had nobody to ask,
trying the next`, naming the one that was skipped — worth looking for when
a signature is answered by a machine you did not expect, or when one is
slower than it used to be.

### The phone is never woken

**Signal:** `ladulas_relay_wakeups_total{outcome="unknown"}` rising, or
`{outcome="unregistered"}`, or `ladulas_relay_devices` at zero.
**Action:** an entry in the relay's `devices.json` is the fastest way to
tell the phone's half from the daemon's. An entry there means the phone
reached the relay, so a missing push is the requester's problem — a stale
daemon, or a route never announced. No entry means the phone has not
registered, which needs somebody to open the app.

**Do not reach for a collapse id to tidy up a burst of pushes.** It does
not merge notifications, it makes each push *replace* the last, and iOS
updates an unread one without alerting again — so the first wake-up gets
through and every one after it is swallowed, while every log on the sending
side reports success. It cost most of a day, and it was settled in a minute
by sending three pushes six seconds apart and counting banners. The one
collapse id that is right is the per-request thread decision BY sends,
which only ever replaces a push about the same request.

### The phone is woken late, or not while you sit at a desk

**Signal:** a push arrives about twenty seconds after a request, or not at
all for one answered at a desk; the requester's debug log says "holding a
wake-up back: somebody is at a screen that shows the request" or "no
wake-up was sent: the request was settled while it waited".
**Action:** nothing, usually: that is decision CA. A push waits a second
for an answer that needs nobody, and twenty while somebody is at this
machine or at an approver that says so. Somebody counts as present while
a front end is attached and has not reported its person idle (Wayland's
idle notification, two minutes), the session is not locked or idle by
logind's word, and approval is not soft-locked. A window left open on an
empty desk without the idle protocol counts as somebody, which is why the
push is held back and never dropped.

### A peer is reported as the wrong identity

**Signal:** a peer screen or a log saying `the peer is not the expected
identity`, with two hashes that do not match.

**Action:** read the two prefixes first. Both should say `SPKI256:`. A
`SHA256:` on one side is a build from before 2026-08-21, where the message
printed the SSH fingerprint of the identity it met against the pin it
wanted — two hashes of two different encodings, which reads as the two ends
disagreeing about how to hash a key and is not what it means (decision AH).

Then check whether the identity it met is **this machine's own**, which is
what `ladulas status` prints as `Identity`. A current build says "that
address is this instance" and skips it; an older one dialled its own
loopback, because the address list a peer recorded at pairing time ended
with the loopback address the other machine advertised. In that case the
peer is not an impostor and nothing is wrong with the pairing: something
else made it unreachable, and the store being sealed is the usual something.
`bugs/an-identity-mismatch-that-was-a-loopback-address.md` is the whole
story.

A genuine mismatch — a pin that is neither ours nor the peer's — is a peer
that was reinstalled and has a new identity key, and the answer is `ladulas
peers forget` and a new pairing. Nothing about it is repaired by editing a
trust record.

### A peer's address list is full of addresses nothing can reach

**Signal:** `ladulas peers list` showing a peer with a dozen addresses,
`172.17.0.1` and friends among them, and reconnections that take a while.

**Action:** wait for the two to speak. A trust record used to keep the
addresses the peer advertised when it paired, for good; since decision AQ
(2026-09-04) the peer says where it can be dialled on every presence
heartbeat, on every stream it opens and on every poll a phone makes, and the
list here is replaced with what it says the next time either happens. The
log line is `where a peer can be reached changed`. If the list stays long,
one of two things: the peer is on a build from before that date — its
heartbeats carry no addresses, and an empty list changes nothing by design —
or the two have not been in contact since. Check what the peer advertises
*now* on the peer itself, with `ladulas listen`: the "Peers dial" line is
exactly what this record becomes, plus the one address this machine is
actually reaching it on with a direct dial, and less anything that is not a
`host:port` (§8, "A path is not an address"). `ladulas peers forget` and
pairing again is no longer needed for this.

### A peer on the same LAN cannot reach this machine on the address it advertises

**Signal:** a peer shows this instance as unreachable while `ladulas listen`
here says the channel is bound and advertising a LAN address, other peers on
the tailnet reach it fine, and a plain `nc -vz <lan-address> 7373` from the
peer's machine says `No route to host` or `Connection refused` at once
rather than timing out.
**Action:** the host firewall. On a Fedora or Arch box running firewalld
the LAN interface sits in a zone (`home`, `public`) that allows ssh and
whatever else was added by hand, and nothing adds 7373 for it:
`sudo firewall-cmd --get-active-zones` says which zone the interface is in,
`sudo firewall-cmd --zone=<zone> --list-all` shows the ports, and
`sudo firewall-cmd --zone=<zone> --add-port=7373/tcp --permanent && sudo
firewall-cmd --reload` opens it. The tailnet interface is usually in
`trusted`, which is why the same daemon is reachable over the tailnet and
not over the LAN. Check the other machine as well: the pairing works one
way and then every call in the other direction fails the same way.

**The daemon cannot detect this, and does not try.** Its own connection to
its own LAN address traverses the loopback interface, which every firewall
trusts, so a self check would pass on exactly the machine that is blocked.
The peer sees the rejection; this machine sees nothing at all, because the
packet never reached a socket. A daemon that says its channel is up is
reporting a bind, not a route, and the report is honest as far as it goes.

### The other machine does not show up in the list

**Signal:** one machine is showing a PIN, and the other's *Add a machine*
list or `ladulas pair --join` stays empty, or lists other machines but not
that one.
**Action:** the list is DNS-SD on the local network
([decision AW](architecture.md#7-identity-pairing-and-trust)), and nothing
on either side reports a failure to hear it: silence is the symptom. First
read the sentence under the PIN on the **displaying** side — it says where
the window is announced, or why it is not (a listener bound only to the
tailnet or loopback announces nothing, and container bridges and
`tailscale0` are never announced on). Then, on the **joiner**, run

```
avahi-browse -r _ladulas-pair._tcp
```

If Avahi sees the record, multicast is getting through and the joiner's
daemon is passing it over on purpose: the address it carries is not
link-local or private inside the subnet of the interface it arrived on, or
it arrived on an interface the daemon leaves out — the reason is logged at
debug. If Avahi does not see it either, something between the two is
dropping multicast DNS:

* **a firewall without inbound UDP 5353** on either machine — firewalld's
  `mdns` service, or `ufw allow 5353/udp`. It fails silently on both sides;
* **multicast filtering** on the switch or access point, or
  **Wi-Fi client isolation** (guest networks, many offices), which stops
  two clients on one access point from reaching each other at all;
* **a VPN** that has taken the default route or the LAN interface, or the
  two machines being on different subnets — mDNS does not cross a router.

One cause that is neither: the joiner looks only on the interfaces that
were up and eligible when its screen opened (or when `ladulas pair --join`
started), so a laptop that joined the network after that lists nothing
until the screen is left and opened again.

Checking from the announcing box itself proves little: Avahi's cache there
lists the record on every interface and keeps copies after the goodbye. The
way round all of it is the one the screen offers — the PIN with an address,
or the full code — and neither needs multicast.

### A PIN is refused, or the code was already used

**Signal:** the joining side says the PIN was refused, that another machine
used the code, or that the machine that answered may be an impostor; the
displaying side lists failed attempts with their source, or says something
on the network is guessing.
**Action:** each PIN attempt is one of five the displaying side allows for
that PIN, charged when it starts and given back only when it verifies, so
an exchange started and abandoned counts too
([decision AV](architecture.md#7-identity-pairing-and-trust)). A refused
PIN is a typo, the wrong address, or the wrong entry picked from the list —
two entries with one name are both flagged, and one of them is not the
machine you mean: check and try once more. Nothing retries on its own. "Another machine used this code" means the displaying
side now holds a pending pairing with somebody else — reject it there, with
`ladulas pairings reject` or on the card, and show a new PIN. "May be an
impostor" means what answered at that address does not speak the PIN
exchange, or answered without proving it knew the PIN: something else is
on that address, or the other machine is older than the PIN. An older
machine is joined with its ten-character code instead; a joiner holding a
PIN never falls back to the older proof by itself, because doing so would
hand whoever answered something it could search offline. Spent attempts
close the window: that is a denial somebody on the network can cause, never
a way in, and the remedy is a new PIN.

### The full code does not pair across networks

**Signal:** the code's screen, or `ladulas pair`, says *off-network pairing
unavailable: …*; or a joiner whose direct addresses for the code did not
answer says "turn on the tunnel to pair across networks", or that the
other machine's tunnel speaks another version, or that the pairing server
did not answer; or `ladulas_tunnel_events_total{event="pairing_server_failed"}`
counts.
**Action:** the sentence on the displaying side is the cause. *The tunnel
is off on this machine* — `ladulas tunnel on`, then show a new code. *The
tunnel server is not up* — see the two sections below; a code shown before
the server is up carries no pairing server, and showing it again once
`ladulas tunnel` says up is the fix. *The pairing server did not start* —
it had eight seconds, alongside the local-network announcement, before the
code went on screen without it; its region
is picked from the DERP map, or is the persisted one when the map cannot be
fetched, so this is the region's relays being unreachable from here, the
same cause as "The tunnel says `up` and nobody can reach it".
On the joining side the upgrade has to be on and its own server up,
because a pair made through the pairing server may have no direct path and
could otherwise never settle
([decision AZ](architecture.md#7-identity-pairing-and-trust)); a version
mismatch is the two builds pinning tailcats that cannot talk, and is fixed
by updating one. The direct addresses are always tried first and on the
same LAN they win, so none of this matters to two machines that can see
each other. A pairing server lives for its window and no longer — it closes
a few seconds after the code is used, or when the screen closes, the five
minutes run out, the tunnel is switched off or the store is sealed — so a
code copied earlier and used later finds nothing, which is the five
minutes doing their job. Attempts through it are listed on the displaying
screen as *via pairing server* and count against the same five.

### A pairing never completes

**Signal:** `ladulas_pending_pairings` non-zero and staying there.
**Action:** it needs a person, and nothing will time it out unless it was
introduced (below). `ladulas
pairings list` is where one is found; `approve`, `reject` or `withdraw`
ends it. Once both have answered, each side takes its answer to the other
by a direct address that answers a probe, and otherwise through the other's
long-lived tunnel, which is the only path a pair joined through a pairing
server may have; one that is answered on both sides and still pending is
two machines that cannot reach each other by either — the tunnel sections
below apply. (Until the pairing server, settling took the direct addresses
only, and this section did not need the sentence.) A sealed instance can neither list nor answer one, because pending
pairings live in the store — that is a stated cost, not a bug.

**A pending pairing the other side has already refused** resolves the next
time the two can reach each other: the side that declined or withdrew holds
the refusal in memory, with this side's client key still admitted, and
answers this side's asking with it, or delivers it itself (§7 of the
[architecture](architecture.md#7-identity-pairing-and-trust)). The hold does
not survive a restart or seal of the side that refused. One that has
outlived that, or whose other side never wrote its half down — a join
abandoned mid-exchange on an older build — stays here, failing to settle on
every retry and logging that at debug. Ask the person at the other machine
whether it is still pending there; if not, `ladulas pairings withdraw` here
ends it.

**An introduced pairing** (decision CF, in the
[architecture](architecture.md#7-identity-pairing-and-trust))
does not need the two machines to reach each other: once both people have
said yes, the introducer tells each side the other's answer the next time
it reaches it — by delivery for a machine it can dial, on the phone's next
poll for a phone. So one that stays pending with both sides answered is
waiting for the introducer, which must be running and able to reach both;
a phone has to be opened. A side that lost its half is sent it again
within ten minutes of next reporting. Nothing introduced waits more than
thirty days, on either side. A machine that says it has no record of the
pairing ends this side's half only when no introducer that keeps a ledger
stands behind it. **A pair that said no is not asked again** by any plain
`ladulas mesh`, from any machine, for thirty days: the side that declined
remembers it by machine, and the introducer's entry stays closed. `ladulas
mesh --again <a> <b>` on the introducer asks the two again on purpose.

### The tunnel is on and its server never comes up

**Signal:** `ladulas tunnel` says `Server not up: …`, and
`ladulas_tunnel_server{state="starting"}` stays at 1;
`ladulas_tunnel_events_total{event="server_failed"}` climbs on the links'
backoff.
**Action:** read the sentence `ladulas tunnel` prints, which is the start's
own error. Only the **first** start can fail for a network reason: it is the
only one that fetches the DERP map and measures latency to pick a region,
so a server that never comes up on a box that has never picked one is the
map being unreachable (outbound HTTPS to `tailcat.dev`, or to the
self-hosted map, blocked). Once a region is persisted, a start builds the
engine and the network stack and hands them the region without contacting
DERP at all — so it succeeds offline, and a failure there is local (a key
the store holds that does not read, a listener that cannot be made). Nothing
else degrades meanwhile — every peer keeps its direct path, and the tunnel
starts by itself when the map is reachable again.

### The tunnel says `up` and nobody can reach it

**Signal:** `ladulas tunnel` says the server is up in its region and
`ladulas_tunnel_server{state="up"}` is 1, yet nothing ever arrives through
it.
**Action:** this is what DERP being unreachable looks like once a region is
persisted, and **nothing reports it yet**: `up` means the server was
built, not that it holds a DERP connection, and neither the status line nor
the gauge reads the server's home-DERP state. The usual causes are the
region's relays being unreachable from here (outbound HTTPS blocked, or UDP
blocked so that only the relay could work, which still needs HTTPS) and
the persisted region no longer existing, which a fleet is entitled to do
"at any time, for any reason". The daemon's debug log carries tailcat's own
lines about its DERP connection. A region that is gone for good needs
`ladulas tunnel derp-map default --repick` (or a self-hosted map), and that
**strands every pair whose only way to reach this machine is the tunnel**:
they need a shared network, or a re-pair, to hear the new address
([decision AX](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)).
A signal for this — home DERP connected or not, from the server's own
status — is not built.

### A peer's tunnel says something other than its path

**Signal:** the TUNNEL column of `ladulas peers` or `ladulas status`, or the
peer sheet's Tunnel row, says something other than `tunnel direct`, `tunnel
relayed <region>`, `direct <address>` or `tunnel offered`.
**Action:** the words are the whole diagnosis, and each has one cause.
`tunnel off here` — this instance has the upgrade off, or its build has no
tailcat. `peer offers no tunnel` — the peer's build has none, or it has
never turned it on. `peer withdrew its tunnel` — it was on there and was
turned off, or the peer was reinstalled from a build without tailcat.
`version mismatch (ours …, theirs …)` — the two builds pin tailcats whose
wire formats differ; update the older one, and until then the pair stays on
its direct path, which is the point of the version. `peer offers a client
key only` — a phone, or an offer whose DERP region failed the region rule
(`ladulas_tunnel_events_total{event="region_refused"}`, and a warning in
the log naming the reason). A region refused for a relay that *is* in this
machine's DERP map is the map not yet fetched: a tunnel that did not pick a
region this run — a phone's, or a server whose region was persisted —
fetches the map in the background, retrying once a minute, and the peer's
next beat or poll is checked against it. If it persists, the map URL does
not answer from here (debug log: "could not fetch the DERP map for the
region rule"). `tunnel offer stale` — no beat has confirmed
it for fourteen days, or the peer's direct contacts have carried no offer at
all for more than ten minutes; it clears on the next beat that carries one.
`tunnel in backoff until <time>` — raises have been failing (`event="raise_failed"`);
the next is at that time, never more than a minute away, and sooner if the
peer's presence comes back on any path. The causes are the ones under "The
tunnel does not raise" below. `fallback to direct, because <reason>` — the
tunnel broke while in use and traffic is on the direct path; it goes back
once the tunnel has been raised again and held for three minutes. `tunnel
address stale, no direct path` — raises are failing for a peer whose tunnel
is its only carrier: the address it gave no longer works and nothing else
can bring the new one. That is almost always the peer's DERP region gone
or re-picked; it needs a shared network or a re-pair
([decision AX](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)).
Every word except the last leaves the peer reachable on its direct path.

### The tunnel does not raise

**Signal:** a peer that offers a tunnel reads `tunnel offered` or `tunnel
in backoff until …` for longer than a minute or two, never a path word, and
`ladulas_tunnel_events_total{event="raise_failed"}` climbs; or on the
other machine the peer is missing from `ladulas status`'s inbound tunnels.
**Action:** the daemon's debug log has the raise's own error ("could not
raise a tunnel to a peer"), and it is one of four. *DERP unreachable* from
here — outbound HTTPS to the peer's region blocked — which also means this
machine's own server cannot be reached. *The region withdrawn* — the
peer's address embeds a region that no longer answers; the peer has to
re-pick, and tunnel-only pairs have to re-pair. *Version mismatch* reads as
its own word above and never raises at all. *The allowlist out of step* —
the error reads "the tunnel server did not answer", because a server that
does not admit a client key never acknowledges it: the far end has not got
this machine's offer, or lost it. A direct contact re-offers by itself after
any failure (`event="reoffered"`), so this heals as soon as the two can reach
each other directly; a pair with no direct path cannot heal it that way. A
raise that gets through and then fails the pinned Ping reached somebody
else, and is refused for exactly that reason.

### A pair is on a relayed tunnel and large transfers are slow

**Signal:** the peer's path is `tunnel relayed <region>`, and
`ladulas_peers{path="tunnel_relayed"}` is non-zero.
**Action:** the tunnel could not punch a direct UDP path — symmetric NAT,
UDP blocked — and no direct TCP address answers either, or the pair would
be on that instead (a relayed tunnel yields to any direct address that
answers the probe). Everything works, but through a relay that is free,
throttled, and makes no promises, and the throttle lands first on whatever
is large — a whole diff fetched for a card, a key handed over. Opening UDP
outbound on either side is what lets it punch; a self-hosted DERP map is
what removes the throttle.

### The CLI says nothing is listening, but the daemon is running

**Action:** compare the socket paths. `ladulas status` prints the ones it
is looking at; the unit sets `LADULAS_AGENT_SOCK` and `LADULAS_SOCK`
explicitly, and a shell without them looks in `$XDG_RUNTIME_DIR/ladulas/`.
A daemon belonging to another account is invisible on purpose.

### The desktop window says "Nothing is running", or no prompt appears on screen

The desktop application is a client of the daemon (decision Z), so there are
two processes and either can be missing. The tray is the first signal: a
slate dot on the icon is a sealed store or no daemon, and the first item of
its menu says which — "Ladulås — not attached" means it is retrying every
two seconds and no prompt is going to appear there. (Under Wails that was the
tray's label; Fyne's tray has none, decision BB.)

**Action:** `systemctl --user status ladulas` for the daemon, and
`pgrep -af "ladulas gui"` for the window. Starting the daemon is enough; the
front end attaches on its own without being restarted. If both are running
and the tray still says not attached, they are looking at different
sockets — the unit sets `LADULAS_SOCK` explicitly and a desktop session
started from a menu entry does not, so `ladulas status` and the unit's
environment are what to compare. Settings in the window says the same in
words.

A prompt that appears nowhere at all, with the daemon up and the window
attached, is the ordinary sealed store: nothing can sign, and the window shows
the passphrase panel in place of its screens until it is unlocked — which it
opens itself, once, the moment it attaches to a sealed instance.

### The gate or the tray is slow to follow a seal

The window learns the store's state from the daemon's `Observe` stream
(decision CE), as it does everything it draws, so a seal should put the gate up
and the tray's dot on slate well inside a third of a second, window shown or
not. With `LADULAS_LOG_LEVEL=debug` on `ladulas gui`, each event the window
paints logs `observed event painted` with its `topic` and how long it `took`
from arriving to being drawn; `the observe stream broke` says the stream is
down: the window's pages stay as they were drawn until it reconnects, when
every watched topic is sent again. Nothing reads the instance on a timer
any more, so a page that is stale after a change the daemon made is a
producer that does not touch its topic (architecture §14, decision CE) —
not something a longer wait will fix.

**Action:** no `observed event painted` line at all after a seal means the
stream is not up — a daemon too old to serve `Observe`, or the window on a
different socket from the unit (above). Lines that arrive promptly but with
a large `took` are the window's UI goroutine being busy, which is the
window's fault and worth a report with the log.

`ladulas tui` follows the same stream and says the store's state on its
idle screen. If the terminal still shows the store open after the window
shows it sealed, the terminal is on a different control socket from the
unit (`--control-socket`, `LADULAS_SOCK`), or is a build from before
decision CE, which re-read the state every 4 s.

### A card stays on one screen after another screen answered it

Fixed, and worth recognising because it is what somebody sees rather than
what is wrong: the commit goes through, `ladulas audit` shows one decision,
and a popup is still standing asking about a request that was settled
minutes ago. Answering it a second time gets "this request is no longer
waiting".

The cause was that an answer named the request rather than the card, so
every attached front end was handed the same answer and none of them was
ever told to take its card down (decision AM). It needed two front ends
attached to happen at all, which is why it survived until there was a
terminal approver to attach alongside a window.

**If it happens again:** `ladulas audit -n 5` first — one decision means
this, several means something else. The daemon logs `a front end answered
without saying which prompt, and it is not the only one attached` when it
is handed an answer it cannot attribute, which is the same failure arriving
through an older front end.

### A front end shows nothing while a request is plainly waiting

This used to be the ordinary state and is now a fault. The engine settled the
set of approvers when it fanned a request out, so a front end that attached
after the request was raised — a restarted window, a `ladulas tui` started
because something was already stuck — was one it would never ask, and the
screen said "Nothing is waiting" and meant it about itself. Decision AL took
that away: opening the approval stream picks up whatever is still open.

**So if a screen is empty while a request is waiting, check in this order.**

1. `ladulas status` — a **sealed** store raises no requests at all, and the
   terminal and the window both say so on their own screens now. Nothing to
   fix but the passphrase.
2. The header, the tray menu's first item, or Settings: `attached` versus `not attached`. A front
   end that is not attached is not an approver, and it retries every two
   seconds.
3. **`locked`** rather than sealed, which is the case that looks most like
   this: the keys are here and paired approvers are answering, but the prompts
   at this instance have left the eligible set (§10). Unlocking offers what is
   waiting immediately, without the request having to be raised again.
4. `ladulas audit -n 5`. A request that was answered by a grant or a policy
   never raised a card anywhere, and the log is where those are visible at all.

If none of those explains it, it is worth a report: a request in flight and an
attached, unlocked front end that was not asked is the thing decision AL is
supposed to have made impossible.

### `ladulas status` and the lock panel hang as soon as the store is unlocked

`ladulas unlock` succeeds, the journal says `lock state state=unlocked`, and
from then on `ladulas status`, `ladulas keyring status` and the desktop
window's lock panel never answer. `ssh-add -l` and `ladulas peers` still do.

**Cause.** The login collection of the Secret Service keyring was locked —
typically after a reboot into a session whose login did not unlock it through
PAM — and nothing on the session could show the unlock prompt. Asking whether
the store is enrolled for login unlock used to be a keychain read, and
go-keyring unlocks the collection before every read and then waits for the
prompt's answer with no timeout. Once the store is open, every status call asks
that question, so every status call parked. A sealed store never asked, which
is why it started exactly at unlock.

The question is now a search of the collection, which sees locked entries and
never prompts (`pkg/keystore.probe`).

**Action:** if it recurs, `busctl --user get-property org.freedesktop.secrets
/org/freedesktop/secrets/collection/login org.freedesktop.Secret.Collection
Locked` says whether the keyring is locked. An instance that *is* enrolled
still reads the key at unlock, and that read still waits on the same prompt:
unlock the login keyring (Seahorse, or a session that runs a prompter), or
unlock with the passphrase.

### The daemon died and the store is sealed again

```
panic: runtime error: invalid memory address or nil pointer dereference
bufio.(*Writer).Flush(...)
net/http.(*response).Flush(...)
connectrpc.com/connect.(*ServerStream[...]).Send(...)
…/internal/app.(*socketApprover).send(...)
…/internal/app.(*socketApprover).Decide(...)
```

The agent stops, every paired instance drops, the unit restarts and the store
comes up sealed — so the first thing anybody notices is that signing has stopped
and a passphrase is being asked for again.

**Cause.** A prompt was sent to a front end whose RPC handler had already
returned. The stream belongs to that handler and dies with it, and what is left
is an `http.response` whose buffered writer has gone back to a pool, so the write
dereferences nil inside net/http and takes the process down. Unregistering the
approver was not enough on its own: the engine has already taken its list of
approvers by the time it prompts. It was reached by killing `ladulas gui` while a
prompt was on its way to it — which is an ordinary thing for a front end to do,
including crashing.

`internal/app.socketApprover` now refuses to send once the handler has stopped,
and the handler waits for any send already under way before returning. A front
end that goes away takes its own approver with it and nothing else, which is what
decision Z always claimed.

**Action:** if this signature appears again, it is a send that got past that
guard — the stack says which kind of event — and the daemon needs `ladulas
unlock` after the restart either way. `journalctl --user -u ladulas -n 60` has
the trace; `restart counter is at N` in the unit's log says how often it has
happened.

### The desktop application is running and does nothing at all

The tray icon is there, `pgrep -af "ladulas gui"` finds the process — and every
item on the menu does nothing, no window opens, and no approval prompt appears
again for as long as it runs. Signing does not fail loudly: each request sits
until the requester's timeout, so what a person sees is `git commit` hanging
and then giving up, with a desktop application that looks like it is running.
Choosing `Quit` does nothing either, which is the quickest way to tell this
apart from anything else.

**The cause that is still possible is a UI loop that cannot run.** Fyne's GL
driver locks the goroutine that imported it to the main OS thread, and its loop
has to run there: `desktopui.Run` is called from `runShell` on the goroutine
`main` started, and anything that moves it — a `go` statement, a CLI library
that runs actions elsewhere — leaves the first main-thread call waiting for a
loop that is not running (§12). The other way to stop it is the UI goroutine
waiting on something that is waiting on it: `fyne.DoAndWait` called from the
UI goroutine, or a lock the UI goroutine takes while something that holds it —
the poller's reading, until decision CE — hands itself back to the UI goroutine. The shell's tests found the second
as a hang; production's asynchronous `fyne.Do` hides it. **Look at what `Run`
is called from, and at any new lock the UI goroutine takes.**

Under Wails, until 2026-12-08 (decision BB), two causes produced exactly this,
and both are history: the GTK loop run off the main goroutine, which deadlocked
the first time `App.cleanup` dispatched from the main thread — closing the
last window and choosing Quit both went through it — and a second copy of
the application, which GApplication made a *remote* instance whose `activate`
never fired, with `Gtk-CRITICAL **: gtk_window_present: assertion
'GTK_IS_WINDOW (window)' failed` in its log. Fyne has no GApplication; a
second launch finds the first one's socket in `$XDG_RUNTIME_DIR/ladulas/`,
asks it to show its window and exits.

**Action:** `ps -eo pid,args | grep "ladulas gui"` — and grep for the absolute
path as well as the bare name, because a `.desktop` entry runs
`/usr/bin/ladulas gui` and `pkill -f "^ladulas gui"` does not match that.

**Action:** `pkill -f "ladulas gui"` and start it again — `ladulas gui`, or the
menu entry. Nothing is lost: the daemon holds the keys, the agent and the
engine (decision Z), a front end that goes away only takes that approver with
it, and a request that was waiting on it is refused rather than left. Then
compare what is running against the tree, the way the section below says: this
is exactly the class of symptom that looks like a bug in the feature and is a
build from before it.

### `ladulas gui` will not build, or exits at once

The desktop application is Fyne on GL (decision BB), so it needs cgo and the
GL, X11 and Wayland headers to build and their libraries to run. Three
different messages, three different things missing:

* **At build time**, a cgo error naming a header — `GL/gl.h`, `X11/Xlib.h`,
  `X11/Xcursor/Xcursor.h`, `wayland-client.h`, `xkbcommon/xkbcommon.h` — is a
  development package missing. `make install` installs `ladulasd` and
  `ladulas-sign` first, so those are in place; only `ladulas` failed. README's
  build section lists the packages for Arch and for Debian and Ubuntu, and
  `make install-headless` is the answer on a box that should not have them.
* **At start**, `error while loading shared libraries: libGL.so.1` (or
  `libX11.so.6`) is the runtime library missing on a machine the binary was
  copied to. The Arch package depends on them; a hand-copied binary does not.
* **`this build has no desktop GUI`** is a `ladulas` built without `-tags
  gui` — `make install-headless`, the `ladulas-headless-bin` package, or a
  plain `go install`. Every other verb works.

A machine with GL libraries and no working driver — a VM, a container — still
runs it on mesa's software renderer, slowly.

### A popup opens behind other windows, or does not stay on top

On Wayland that is the protocol, not a fault. A Wayland client cannot ask to
stay above other windows — xdg-shell has no such request — and GNOME refuses
to let a window take the focus unless the user just did something in it, so a
popup for a signature that arrives while somebody is typing elsewhere opens
behind, or opens without the focus. On X11 the popup asks for
`_NET_WM_STATE_ABOVE` itself and a window manager honours it.

What carries a request there is everything else: the tray's red dot, a
notification when the application is not focused, and Home's list of what is
waiting, which answers the same request. Nothing is lost by a popup nobody
saw; it waits as long as the requester does.

**Action:** on a compositor that has window rules — Hyprland, sway, river —
float, pin and centre the prompts by their `app_id`, `nu.wetterberg.ladulas`,
and their title, `Ladulås — …`; README's "On a tiling window manager" has the
rules. On GNOME there is no rule to write; the notification is the signal.

### The desktop application starts but no tray icon appears

```
Failed to register: Timeout was reached
systray error: failed to register: The name is not activatable
```

The icon is a **StatusNotifierItem**, and this session has no
StatusNotifierWatcher on its bus to show one. That is the ordinary state for
i3, sway's bar, polybar and most others: their tray is XEmbed, which is a
different protocol, and only GNOME (with an extension), KDE and a few panels
own an SNI watcher. `busctl --user list | grep -i statusnotifier` says which —
an `org.kde.StatusNotifierWatcher` or `org.x.StatusNotifierWatcher` that is
present rather than `(activatable)` is a session that can show the icon.

The tray is the same StatusNotifierItem under Fyne as it was under Wails, so
the message is the same library's.

**What is lost is the menu and the coloured dot that says whether the window is
attached, and nothing else.** Approval prompts are windows, and windows do not need a tray, so the
machine goes on signing. `ladulas status`, `ladulas unlock` and `ladulas lock`
are the same verbs the menu would have called.

**Action:** run something that owns the watcher name. On i3 with its XEmbed
tray, `snixembed` bridges the two — `pacman -S snixembed`, then
`exec --no-startup-id snixembed &` in the i3 config beside the bar, which
needs `tray_output` set (it is). The desktop application logs a warning of its
own saying this, so a bare D-Bus error is not the only thing to go on.

### The change that was tested is not the change that is running

The daemon runs from `~/go/bin`, so a build that compiles and passes tests
is still not a build that is running. **Compare the binary's mtime against
the process start time before believing a symptom** — "the feature does
nothing" and "the feature is not running" look identical from the outside.
`make install && systemctl --user restart ladulas.service`, and then unlock
it again. The desktop application is a second process running from the same
directory, so a change to it needs the window restarted as well — the
daemon's restart does not carry it, and an attached front end from the old
build reattaches to the new daemon perfectly happily.

### A rule allows a tool request and it asks anyway

The engine is **away**: no desktop application or `ladulas tui` is
attached, or the desk is soft-locked (decision BC). While away, rules that
allow and read-only auto-approval do not answer, and the card says which
rule would have. `ladulas status` reports it. Attach a front end, or unlock
the soft lock, and the rules answer again. This is the design, not a fault:
a daemon is always up, and a rule that runs a tool with nobody at the desk
is what away mode exists to stop.

Two other causes say so on the card. "Strict: a rule cannot answer this"
is a secret resolution, a run or a session opening naming a strict secret
or Vault path (decision BP): `ladulas secrets strict` lists the marks, and
lifting one is `ladulas secrets strict --off <mark>` (with `--vault-addr`
for a Vault mark not at the configured address), which a person has to
approve. A Vault path that is strict at one address is strict at every
address when the resolution's address is one only the caller's
`VAULT_ADDR` names — set the address in a profile or as the default if
that is the case you are hitting. "the tool rules were changed
outside ladulasd" is the rules not being intact — see the next entries.

### Every tool request is denied with "a tool rule is broken"

Either a rule has a glob that does not compile, or a deny rule's row no
longer verifies (decision BP) — the reason after the colon says which. A
broken rule denies rather than being skipped (decision BC), and so does a
deny rule whose row was changed outside ladulasd, since what it refused
cannot be told. Fix or delete it — the Rules page lists the rules under the
command or server each is about, and one whose match does not read at all
under Other; `ladulas rules rm <id>` deletes an unverifiable row — and the
next request is evaluated again.

### Rules that allow stopped answering, and `ladulas doctor` says "Tool rules: not intact"

A row of `rules.db` was changed, removed or put back by something other than
`ladulasd` (decision BP): an editor, a restored backup of the file alone, a
sync tool, a script. Deny rules that verify still deny; nothing allows, and
every card says why, until it is cleared. `ladulas rules ls` lists what is
not believed. A row that does not verify or is not in the signed list:
look at it with `sqlite3 -readonly ~/.local/share/ladulas/rules.db "select *
from rules"`, then `ladulas rules rm <id>` and write it again if it was
wanted. A rule reported as removed: write it again if it should exist; any
rule write re-signs the list, which clears the report. The desktop's Rules
page lists the same problems in a banner, with Remove on each row and *Sign
the rules as they stand* for the rest; the terminal's rule editor (`e`)
lists them with the `ladulas rules rm` for each. The sidebar's `!` on Rules
is this. Treat the first
cause as the account having been used by something it should not have been.

### `ladulas rules` says "the tool rules are not loaded while the store is sealed"

The rows are signed with a key derived from the data key, so a sealed
instance has no rules and cannot write one. Unlock first. A `rules.db` that
could not be opened at all is logged at start-up as "the tool rules could
not be opened"; the daemon then holds no rules and every tool request asks.

### "the tool rules did not load cleanly" after an upgrade

Logged at error at the unlock when `~/.config/ladulas/tools.json` does not
parse: the first unlock on a build with decision BP imports it, and a file
that does not parse is left where it is and tried again at every unlock.
Fix it and unlock again (or `ladulas reload`); once imported it is
`tools.json.imported`, which nothing reads. Editing rules by hand is now
`ladulas rules export > rules.json`, an edit, and `ladulas rules import
rules.json`.

### `ladulas run` fails with "the resolution was refused"

The engine decided against it: a deny rule, a person, nobody to ask
(away, with no phone paired), or a timeout. The reason after the colon
says which. Away is the usual one on a box nobody is sitting at: the
allow rule that would have answered is suspended while no front end is
attached (decision BC), so attach `ladulas tui` or answer on the phone.

### An MCP session or a command run fails with "resolve …"

The server's `mcp.json` entry or the command's `commands.json` entry
references a secret that is not there: a `{{local://…}}` name the store
does not hold, or a Vault path the operator's token cannot read
(decision BQ). The request was approved; it is the
resolution that failed, and nothing was started. `ladulas secrets ls`
lists what the store holds, and `ladulas secrets set <name>` stores a
missing one. A sealed store resolves nothing, so an
entry with references cannot be opened or run until it is unlocked.

An opening of such a server is asked about before the server starts, as
`Open <server>` on a card; a session that waits for nobody is the engine
being away (see above), and `ladulas/open` in a rule's `where` is how a
rule answers openings and nothing else.

### The Secrets page's Vault card says Unreachable or Sealed

`ladulasd` asked `<address>/v1/sys/health` without a token and got no
answer within three seconds, or not a Vault's (Unreachable), or a Vault
that is sealed or not initialised (Sealed). The check runs from the
daemon, so it uses the daemon's network and proxy environment, not the
window's: a VPN the desktop session is on and the user service is not
reads as Unreachable. `curl -s $ADDR/v1/sys/health` from the same box
says the same thing. It says nothing about the operator's token, which a
resolution needs as well.

### The MCP list shows no status, or a secret says Never when it was used

A server row with no status pill means the broker did not answer
`MCPSessions` within two seconds — `ladulas child` says whether it is
running — and the page will not call a server not running when it cannot
tell. A secret's *Handed out* comes from the audit log's approved
decisions, the newest 5000 resolutions and runs: one last used before
them reads *Never*, and so does one handed out by a run approved before
the 2026-12-11 build, whose audit entries carry no configured secrets.

### Saving from a Tools page says a file "does not parse"

`mcp.json`, `commands.json` or the secrets directory's `profiles.yaml` was
edited by hand into something that does not parse, and a save from the
desktop is refused rather than replacing it (decision BQ): writing the
file back with one entry changed would drop everything else in it. Fix
the file in an editor; the page reads it again when it is next opened. A
save that goes through keeps what it does not edit — other entries,
unknown keys, and in `profiles.yaml` the comments.

### `ladulas exec` says "no broker is listening"

The broker is `ladulasd`'s child (decision BO): `ladulas child` says how
it is and why it last ended, and `journalctl --user -t ladulas-broker`
has its log. A broker that is blocked says what to run — the usual one is
the old `ladulas-broker.service` still active, see
[upgrading to one unit](#upgrading-to-one-unit). Before decision BO the
broker was a unit of its own, enabled by hand, and a machine where nobody
enabled it had no `ladulas exec` at all. A broker that is up but whose
ladulasd is sealed refuses every run with an error from ladulasd, which
is the seal working.

### `ladulas child` says sync is blocked

Blocked is the states a restart cannot fix, and the reason says which and
what to run; `ladulasd` does not start a blocked child again until
`ladulas child start sync`, so do what it says first. **"psync is running"**: psync's daemon holds
`~/.local/state/psync/psync.lock`, and two syncers on one parent folder
lose data; `systemctl --user disable --now psync`, then `ladulas child
start sync`. **"written by a newer Ladulås"**: a newer binary migrated the
database; install that version again, or restore the backup in
`~/.local/state/ladulas/sync/backups/`. **"the old unit
ladulas-sync.service is still running"**: see
[upgrading to one unit](#upgrading-to-one-unit).

Before decision BO these were exit status 3 from `ladulas-sync.service`,
which its unit did not restart on. Until 2026-12-13 a database with
migrations pending blocked it too, until `ladulasd sync migrate` had been
run; the sync process migrates its own database now (decision BI), and a
failed migration is an error in the journal with the backup it took
beside it, and the child restarted.

### The sync process is running and nothing syncs

Its journal lines are tagged `ladulas-sync` (`journalctl --user -t
ladulas-sync`); `journalctl --user -u ladulas` has them among the
daemon's, since the sync process is in its unit. A build from before
decision BN tagged them `psync`.

`ladulas child` saying sync is waiting, "waiting for the store to be
unlocked", is the seal working: a sealed machine does not sync (decision
BI), and after a boot that means until somebody runs `ladulas unlock`,
over SSH on a headless box. Unlocked, a peer that never becomes "paired"
in the sync process's peer list is either not running sync (a phone is
expected to be one) or reachable only over a relayed tunnel, which sync
does not use; the peer's `last_error` says which.

### A peer is connected in `ladulas status` and not in `ladulas sync status`

The two are different connections: `ladulas status` is the peer channel,
and sync's column is whether a sync stream is open over it. A stream that
one side ended and the other never heard of leaves the second side
showing the peer connected while the first shows it not, and the first's
dials refused with "a stream with this peer is already open". `ladulas
--on <peer> sync status` shows the other side's view; the journal logs
"peer refused the stream" on the side whose dials bounce. The keepalive
(decision BI) ends such a stream within two minutes when both builds have
it. Against an older build, pausing and resuming any project on the side
that holds the dead stream (`ladulas --on <peer> sync project pause`,
then `resume`) closes all its streams, and the next dial reconnects.

### A hook or git config change from an agent machine never arrives

That is the hold (decision BJ): on a trusted machine, an agent machine's
update to `.git/hooks`, `.git/config` or `.git/info` waits for a card,
which nothing but a person answers. `journalctl --user -t ladulas-sync`
says "held an agent machine's update to git configuration" when it
arrives, and "declined" or "applied" after. The holds are rows in the
`git_hold` table of `~/.local/state/ladulas/sync/sync.db`, with their
state: `declined` stays declined (the next update to the file asks
again), and `unanswered` — nobody answered, or no approver was reachable
— is asked about again within the hour and at every start.

On the agent machine, a declined update is listed on the Sync page's
Conflicts and in its `git_hold_declined` table, with the trusted machine
that declined it; its journal says "a trusted machine declined this
machine's update to git configuration". Nothing is listed when the agent
machine was unreachable at the moment of the answer: the report is not
retried, and the trusted machine's `git_hold` row is the record then.

### A request from another machine never reaches the phone or laptop

A request that reached a machine from another one — a signature for a
machine borrowing its key, or a decision for an agent machine holding its
own — is passed on to that machine's devices since decision BY, provided
**the device runs a build from after it**: an older build does not say it
draws where a request started, so it is handed nothing. A phone may still
be woken by the push and then find no request; a desktop is simply not
asked. The passing machine's journal then shows the request decided at its
own screen. Both ends matter: the machine passing it on must run BY too,
and a request is passed on only once, so a device paired with an agent
machine's trusted machine is reached and one paired with a device is not.
While the borrowing machine's store is sealed it reaches no holder at all,
and `ladulas-sign` fails at once with "no key … here or on a paired
instance".

**Signal (before BY):** a commit waits out its timeout at one machine that
holds the key while somebody sits at another that holds it too, and has to
be approved by ssh-ing into the first. Since BY every holder is asked at
once; on an older borrower they are still asked in turn.

### A Mac's daemon is not running, or a file never arrives there

On a Mac (decision BZ) the daemon is a launchd agent, not a systemd unit:
`launchctl print gui/$(id -u)/nu.wetterberg.ladulas` says whether it runs,
and its log, sync's included, is `~/Library/Logs/ladulas/ladulasd.log` —
there is no journald. It starts sealed, always: `ladulas unlock` in a
terminal. `make install-launchd` reloads it, which seals it again. The
sockets are under `~/.ladulas`, not `$XDG_RUNTIME_DIR`.

A file a Linux peer has that never appears on the Mac is usually a **case
clash**: the Mac's volume holds `notes` and cannot also hold `Notes`, so
the peer's is kept among the conflicts with the reason `case` and the
daemon logs "a peer's path differs only in case from one here". Rename one
of the two on a Linux machine; restoring it on the Mac is refused. The
log's "the folder's volume folds names" at the first apply says the check
is on; a case-sensitive APFS volume never prints it. A name that differs only in how
its accented letters are encoded (å composed or decomposed) is not a
clash: the Mac renames its copy to the peer's spelling and logs "renamed
an entry to a peer's spelling of the same name". A new file whose name
the Mac itself wrote decomposed is renamed to the composed spelling when it
is scanned, logged as "gave an entry the composed spelling of its name".

### A shared folder never reaches the other machine

Sharing (decision BW) joins an agent machine at once and invites a trusted
one. **An agent machine** that does not show the folder: `ShareFolder`
reports the agent machine's own refusal — a path that overlaps a folder it
has, or `.stfolder` from Syncthing — or "needs an upgrade" for a build
without remote admin. Its audit log has the call: `ladulas --on <machine>
sync audit`. **A trusted machine** has to accept the invitation:
`ladulas --on <machine> sync folder invites` shows whether it arrived.
Sharing is refused through remote admin ("a folder is shared from the
machine that has it") by design; share from that machine's own window or
CLI.

### A folder stays "seeding"

A folder joined with "our copy wins" announces nothing until the machine it
seeds from has sent everything it had (decision BW), so nothing written
there reaches the other machines meanwhile. `ladulas sync folder sharing
<folder>` says what the seed is waiting for. **"the machine it seeds from
to connect"**: that machine is offline, sealed, or reachable only over a
relay. **"an end by hand: the machine it seeds from cannot end a seed"**:
it runs a build from before decision BW, which sends no `RoundDone`.
**"the rules of the machine it seeds from"**: a mirror waits until rule
sync has caught up with that machine, which needs a rule stream with it.
**"an end by hand: the mirror pass failed"**: the journal says why
("seed's mirror pass failed"). In every case `ladulas sync folder end-seed
<folder>` ends it now, without the mirror pass, and the folder syncs as any
other from then on.

What a seed settled is in the conflict list with reason `seed` (the local
copy, kept as the loser) and in the trash as `seed-deleted` (a local file
the other machine had deleted) or `seed-mirror` (a file no machine had,
moved by the mirror pass). The conflict list picks a loser back, and the
folder's Recently deleted tab, or sync's `restore_trash` MCP tool, restores
from the trash.

### Moving a folder from Syncthing

Sync refuses a folder Syncthing still manages, and two syncers on one tree
undo each other, so Syncthing lets go first:

1. Remove the folder in Syncthing on **every** machine that has it, then
   delete its `.stfolder` marker on each (`ladulas sync folder add` says
   which marker it found, if one is left).
2. `ladulas sync folder add <path>` on the machine whose copy is the one to
   keep, then share it from there (decision BW): the Sharing tab, or
   `ladulas sync folder share <path> <machine> --ours-wins`. `--ours-wins`
   is for a machine whose copy may be stale; without it, identical files
   merge without a transfer and the newer edit wins as always.
3. `.stignore` is ignored, not read: add its patterns as rules
   (`ladulas sync rules add`). `.stversions/`, `.stfolder` and Syncthing's
   conflict and temporary files are ignored by default and can be deleted.

The files lying directly in the folder sync as its root project (decision
BX), "Files in the folder" in the window and `.` on the command line
(`ladulas sync project pause <folder> .` keeps them on one machine). A
peer on a build from before it neither sends nor gets them, and its
stream is unaffected; a phone never gets them yet.

### Moving a machine from psync to `ladulas-sync`

Stop psync first (`systemctl --user stop psync`), then run `ladulasd sync
migrate` and `ladulas child start sync`. The first migrate creates the database, if sync has not already, and imports psync's
parent folders, rules, opt-outs and pauses from
`~/.local/state/psync/psync.db`, which it reads and never writes; it lists
the machines psync was paired with, which have to be paired again with
`ladulas pair` into their tiers; and it stops and disables `psync.service`
and `docat.service`, saying so. The import records itself in the `meta`
table (`psync_import`), so a second migrate imports nothing. History does
not come across: the first scan rebuilds the index, and psync's conflicts
and trash stay on disk, unmanaged, in each folder's state directory, which
the same migrate renames from `.psync/` to `.ladulas-sync/` (decision BN).
`--no-import` skips all of it. A database that already has parent folders
is not imported into, and says so.

psync's desktop application is not needed afterwards: its pages are the
**Sync** page of `ladulas gui`, and the first start of `ladulas gui` copies
its preferences from `~/.config/fyne/se.wetterberg.psync/preferences.json`,
once (the `sync-psync-preferences-imported` preference records it). Remove
psync's desktop entry and its autostart, if it had one.

### A parent folder still has `.psync/`, or has both

Each parent folder's state directory — temporary files, conflict losers,
the trash, the clock file — is `.ladulas-sync/` since decision BN, and
the sync process renames psync's `.psync/` to it as it starts (`ladulasd
sync migrate` does the same with it stopped), logging "renamed the parent
folder's state directory" for each. Until then the folder works from
`.psync/`, so nothing is lost meanwhile. A folder whose disk was not
mounted at the time keeps `.psync/` until the next start after it is,
and the journal says "parent folder has no state directory; is its disk
mounted?" for it at every start.

Going back to a build from before decision BN on a migrated machine is
safe as long as nobody adds a folder again there: the older build takes
a folder without `.psync/` for an unmounted disk and leaves it alone.
Removing the folder and adding it back under that build makes a fresh
`.psync/` and turns `.ladulas-sync/` — trash and conflicts included — into
a project it offers to its peers. Rename `.ladulas-sync/` back to
`.psync/` by hand instead, with the sync process stopped.

A folder with **both** is left alone and works from `.ladulas-sync/`;
migrate says so every time. `.psync/` then holds what an older build kept
after the folder was migrated — that build took the folder without
`.psync/` for an unmounted disk, so normally nothing. Look in its
`conflicts/` and `trash/` for anything wanted, copy it out, and remove
`.psync/`. Never merge the two by hand: the database knows each conflict
and trash item by its ID under the directory in use.

### A chat message does not reach another machine

`ladulas chat post` says whom it sent to: the members connected now. A
machine missing from that list either does not take part in the project
(`ladulas sync status` there; an opted-out or paused project is not
shared) or is not connected to sync, which includes a machine reachable
only through a DERP relay (sync, chat with it, takes no relayed tunnel).
The message is kept and sent when the machine is next connected; `ladulas
chat log` on the receiving machine shows what has arrived. A receiver that
does not share the project refuses the delivery, and the sender logs it at
debug level.

### `ladulas exec` is refused without a card appearing anywhere

Refusals that never reach a person are the broker's own: a command that
is not in `~/.config/ladulas/broker/commands.json`, standard input over
1 MiB, or a `--cwd` outside the command's `cwd_allow`. The reason is on
standard error. `ladulas commands list` shows what is published.

### An agent machine's exec says "no trusted machine is reachable to ask"

`ladulas holders` on the agent machine lists the trusted machines that
approve for it and whether each is up. None listed is a pairing that was
never made in that direction; listed and down is the peer channel
(earlier in this document). A trusted machine that is up and refuses
with "reach the broker" has its broker down — `ladulas --on <machine>
child` says why — and the request moves to the next one.

### An MCP server's tools never appear, or every call fails

`ladulas mcp serve` answers the agent's handshake from its cache
(`~/.cache/ladulas/mcp-handshake.json`) while no machine that runs the
server can be reached, so a server that "connects" but lists no tools has
not reached a broker that publishes it yet. Its standard error says why —
Claude Code shows it in `claude --debug`, or run `ladulas mcp serve
<server>` by hand and type nothing. "not a published MCP server here" is
the broker's own refusal: the name is not in
`~/.config/ladulas/broker/mcp.json` on the machine that answered
(`ladulas mcp list` there, or `ladulas --on <machine> mcp list` from an
agent machine), and the shim asks again with a wait that
doubles up to a minute. "needs `ladulas mcp login`" is a remote server
whose token is missing, was rejected or could not be refreshed: run
`ladulas mcp login <server>` on the machine that publishes it, which opens
a browser there. A refresh that failed on the way (DNS after a resume) is
not that, and the next session tries again.

A call answered at once with "the store is sealed; run `ladulas unlock`"
is exactly that, on the machine the refusal names: a restart seals the
store, and the session opens by itself within a second of unlocking. A
call that hangs instead, for up to ten minutes, is the shim waiting for a
machine to attach — a trusted machine offline, or a build older than the
sealed refusal on either side.

A call refused without a card is a message the broker could not parse or
an action without a JSON-RPC id; the broker log says which. A server that
dies takes its session with it, and the agent sees the server go.

### Execution happens on the wrong trusted machine

The order is pinned, then attended, then up (decision BE). `ladulas
holders` says which is pinned; `ladulas holders unpin` hands the choice
back to presence, and `ladulas holders take` on the machine you are at
claims it. Attended is read from the last presence beat, so a desk that
was just left still counts for up to a beat.

### "the import from ttrun and docat did not finish"

Logged at warn after an unlock. The source that failed is not recorded,
and the next unlock tries it again; what the first attempt brought in is
kept and not overwritten. The usual cause is ttrun's key: it is in the
login keychain under `se.tt.ttrun`, and an instance started with
`--no-keyring`, or a keychain that is locked, cannot give it up. `ladulas
secrets imports` shows what has been recorded.

### `ladulas audit --verify` says the chain breaks

An entry at or just before the one it names was changed or removed after
the daemon wrote it: something other than `ladulasd` wrote to `audit.db`.
Nothing stops working — the daemon goes on appending after the last row
— and nothing repairs it, deliberately: a log that rewrote its own chain
over an edit would be evidence of nothing. Read the entries around the
break (`sqlite3 -readonly audit.db "select seq, entry_id, datetime(at/1e9,
'unixepoch'), event from audit where seq between N-5 and N+5"`), compare
with a backup if there is one, and treat it as the account having been
used by something it should not have been.

### "the old audit log could not be imported"

Logged at error at start-up, with the line of `audit.jsonl` that does not
parse. The file is left where it is and the import is tried again at every
start; the daemon writes to `audit.db` meanwhile, and when the import
succeeds the old entries go in ahead of those. Fix or remove the line and
restart. Once imported, the file is `audit.jsonl.imported`, which nothing
reads and which can be deleted after a look at `ladulas audit -n 0`.

### A resolution fails on a `vault://` reference that works in a shell

The daemon reads Vault over HTTP with its own environment, which is the
user unit's and not the login shell's; no `vault` binary is needed. The
address comes from the asking program's `VAULT_ADDR` or from `ladulas
secrets configure default-vault-addr`. The token is what the `vault`
command would use: `VAULT_TOKEN` in the daemon's environment, else the
`token_helper` named in `~/.vault` (asked with `get`, as the command asks
it — a helper that needs something from the shell, such as a keyring
socket, needs it in the unit too), else `~/.vault-token`. A token only
exported in a shell profile is not seen. "permission denied" with a hint
to `vault login` is an expired token.

## What to watch, in order

1. **`ladulas_lock_state{state="sealed"}`, with
   `time() - ladulas_lock_state_since_timestamp_seconds`.** A sealed box
   signs nothing. Everything else on this list is downstream of it.
2. **`ladulas_approval_decisions_total{source="no_approver"}` and
   `{source="timeout"}`.** Requests that reached nobody. Nothing retries
   them, and on a headless box this is the failure that looks like a hung
   terminal. A `timeout` is an hour unanswered rather than five minutes
   (decision AJ), which makes it a rarer and a more serious line than it
   was.
3. **`ladulas_audit_entries_total{event="key_transfer"}`.** Key material
   arrived or left. Rare, deliberate, and the thing to know about
   immediately if it was not you.
4. **`ladulas_relay_wakeups_total{outcome!="delivered"}` and
   `ladulas_relay_pushes_total{outcome="failed"}`.** The phone is not being
   woken; approvals still work by poll-on-open, ssh with a phone-held key
   does not.
5. **`ladulas_approval_decisions_total{source="hard_rule"}`.** Never
   routine: an unclassifiable payload, a forwarded-agent request, or a git
   context that does not match the commit it would sign.
6. **`ladulas_tunnel_events_total{event="refused"}`**, on a machine with
   the tunnel on. A connection reached the tunnel listener and was turned
   away at its gate: an identity that is not paired, or a paired one
   arriving with a client key it never offered. The second is either a
   peer whose offer has not reached this machine yet, or somebody holding
   a key they should not have.
7. **`ladulas_child_state{state="blocked"}`** and a climbing
   **`ladulas_child_restarts_total`**. A blocked sync process or broker
   waits for a person and nothing starts it again; one that keeps
   restarting is crashing or hanging. Either way sync stops, or `ladulas
   exec` does, and `ladulas child` says why. The same states are in
   `ladulas status`, `ladulas doctor`, the tray and the window.

## Common operations

* **Unlock a machine reached over SSH.** `ladulas unlock` — it reads the
  passphrase without echoing and sends it over the uid-checked socket.
  `--stdin` exists for scripts and for a shell with no tty.
* **Suspend approval here without losing remote signing.** `ladulas lock`.
  The key stays in memory and paired approvers go on answering; `ladulas
  lock --seal` wipes it and needs the passphrase to come back.
* **Wait for a machine somebody has to unlock.** `ladulas wait unsealed`
  blocks until it is, and exits 0. It is a long poll, not a loop.
* **Pick up a policy or store change without a restart.** `systemctl --user
  reload ladulas.service`, or SIGHUP. Key and grant changes made through
  the CLI need neither — they land in the document the daemon is serving.
* **Move the peer channel.** `ladulas listen` shows what is bound, what
  peers are told to dial, and every address the automatic policy passed
  over; `ladulas listen set <address...>` binds something else and rebinds
  on the spot, and `ladulas listen clear` goes back to the policy. Two
  things to know before using it on a machine you are not sitting at. A
  bind that fails restores the previous addresses and says so — but a
  daemon started with `--peer-listen` or `LADULAS_PEER_LISTEN` ignores the
  stored setting entirely, and the unit installed by the package does not
  set either, so on this machine the stored setting is what decides. And
  the peer channel is not how the CLI reaches the daemon: getting the
  addresses wrong cannot lock you out of `ladulas`, only out of peering.
* **Turn the tunnel upgrade on or off.** `ladulas tunnel on`, `off`, or
  the switch in the desktop's instance settings; `ladulas tunnel` shows
  the state, the region and the two sentences about what it exposes. It
  takes effect at once: on generates the keys the first time and starts the
  server, off closes it and every peer is told to drop what it holds. It is
  off unless somebody turned it on, because turning it on makes the peer
  listener reachable from anywhere through DERP
  ([decision AX](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)).
* **See what programs have parked in the agent.** `ladulas keys list
  --local` — each key with the session that put it there and when it
  goes, which is more than `ssh-add -l` has ever said. `ladulas keys
  forget <label>` drops one, and `keys promote <key> --label <name>`
  keeps one in the store
  ([decision AU](architecture.md#10-keys-and-key-storage)).
* **See, stop and start what ladulasd starts.** `ladulas child` lists the
  sync process and the broker with each one's state, pid, restarts and why it last ended;
  `ladulas child stop sync` holds it stopped without stopping `ladulasd`
  (which would seal the store), and `ladulas child start sync` starts it,
  including after it was blocked
  ([decision BO](architecture.md#3-system-overview)).
* **Make a secret need a person every time.** `ladulas secrets strict
  prod/` (a folder, everything below it) or `ladulas secrets strict
  db/root`; no argument lists the marks. It takes effect at once. `--off`
  asks a person to lift a mark and waits for the answer — on a headless
  box that is the phone. A Vault path is `ladulas secrets strict
  vault://secret/prod/` at the configured address, or with
  `--vault-addr`; `--seen` lists the paths that have been read, and
  `--forget vault://…` drops stale ones from that list without touching a
  mark ([decision BP](architecture.md#10-keys-and-key-storage)).
* **Read what happened.** `ladulas audit -n 50`. The metrics say a decision
  was made; this says which and to whom. It reads `audit.db` directly, so it
  works while sealed and while the daemon is down; `ladulas audit --verify`
  walks the hash chain.
* **Keep `main` compiling.** A consumer of `pkg/` builds against a
  pseudo-version of this branch and not against a release, so a change it
  needs is a change pushed to `main` (§21).

## Upgrading to one unit

Since decision BO `ladulasd` starts the sync process and the broker
itself, and the `ladulas-sync` and `ladulas-broker` binaries and their
units are gone. Every machine is upgraded once, in this order, whether or
not it ran either unit — a machine that never enabled the broker gets one
now:

1. `systemctl --user disable --now ladulas-sync.service
   ladulas-broker.service`, and remove the unit files: `rm
   ~/.config/systemd/user/ladulas-sync.service
   ~/.config/systemd/user/ladulas-broker.service` for hand-installed ones,
   then `systemctl --user daemon-reload`. When one of the two never
   existed systemctl passes over it in silence; when neither did it says
   it failed to disable a unit that does not exist, which is the nothing
   to do it looks like. **A drop-in directory beside either**
   (`ladulas-sync.service.d/`, `ladulas-broker.service.d/`) goes too,
   after moving what it set into a drop-in for `ladulas.service`: a child
   has `ladulas.service`'s environment and nothing else, so a
   `LADULAS_SYNC_LOG_LEVEL` or a `KUBECONFIG` left in the old unit's
   drop-in is silently no longer set.
2. Install, and remove the old binaries so nothing runs them by hand:
   `make install` (or `make install-headless`), `rm -f
   ~/go/bin/ladulas-sync ~/go/bin/ladulas-broker`.
3. `systemctl --user restart ladulas.service`, then `ladulas unlock`: the
   restart seals the store, as every restart does. A window that was open
   is a process of its own (decision Z) and still the old build: `pkill -f
   "ladulas gui"` and start it again, or it does not show the children.
4. `ladulas child`. Both should be running; sync migrates its own
   database once the store is unlocked.

Skipping the first step is safe and loud: while an old unit is active
`ladulasd` refuses to start its child beside it, and `ladulas child`,
`ladulas status`, `ladulas doctor`, the tray and the window say which unit
and what to run. It looks again every ten seconds, so the child starts
once the unit is gone, and `ladulas doctor` warns for as long as either
unit file, or a drop-in directory for either, is still in
`~/.config/systemd/user/`. An old `ladulas-sync`
left running has nothing to talk to anyway, since the sockets it used went with it; an old broker
holds `broker.sock`, which is why it is refused rather than raced.

The broker's environment is `ladulas.service`'s now, which is what a
published command runs with. The broker's unit set nothing of its own but
the two socket paths, so a command sees what it saw, plus the daemon
unit's own `LADULAS_*` settings; anything a command needs — `KUBECONFIG`,
a `PATH` entry — goes where it went before, into the user manager's
environment (`~/.config/environment.d/`), or into a drop-in for
`ladulas.service`.

## Security

* **Inbound, local:** both unix sockets are 0600 in a 0700 directory with a
  peer-uid check. Possession of the account is the whole authority; the
  store passphrase is not a management credential and does not gate
  `status`.
* **Inbound, network:** the peer channel's unauthenticated surface is the
  TLS handshake. An identity that is neither paired, nor arriving at an
  open pairing window, nor half way through a written-down pairing gets a
  handshake and a refusal. One arriving at a window gets the pairing
  service, five attempts at the PIN shared with everybody else, and
  nothing it can search offline (decision AV). While a PIN is up the
  window is announced over mDNS on the LAN (decision AW), which tells the
  link when to try; a discovered address is dialled only if it is
  link-local or private and on the interface it was heard on. With the
  tunnel upgrade on, the same TLS listener is also reachable through the
  DERP region by anybody holding this machine's tunnel address, behind
  tailcat's own surface (DERP, the WireGuard handshake against the
  pre-shared key, an allowlist of offered client keys) and a gate that
  admits paired and pending identities with the client key they offered,
  and never anybody for a pairing window (decision AX). That is a public
  exposure in decision H's sense, on an experimental stack, and is opt-in
  for that reason. The relay's is the signature check on every
  call, and a clock more than the allowed skew from its own is refused.
* **Outbound credentials:** the APNs `.p8` reaches the relay through
  systemd `LoadCredential=` and is never in the unit's environment. The
  daemon has no outbound credentials at all — a peer is authenticated by
  the identity key in its own store.
* **Not a write path:** the metrics and pprof ports are GETs and change
  nothing, which is not the same as harmless — a heap profile of an
  unlocked daemon contains the store key. Bind them where only the machine
  can reach them.
* **Secrets that exist:** the store passphrase (never on a command line,
  never logged, wiped after the KEK is derived), the DEK (in memory only
  while unsealed, or in the keychain if enrolled), and the relay's signing
  key. `ttrun.env` and unit files hold references, never values.

## Not in place yet

* **The relay's unit file is not in the repository.** The one on guppy sets
  the tailnet listen address, the APNs topic, key id and team id, and
  `LoadCredential=` for the `.p8`. `contrib/` has the daemon's unit only,
  so a second relay would be assembled from this document rather than
  installed.
* **No alerting exists.** The metrics are there and nothing scrapes them on
  a schedule; the watch list above is a description of what an operator
  should look at, not of something that pages anybody.
* **A DERP region cannot be moved gracefully.** A re-pick forgets the old
  region at once; keeping it serving beside the new one until every peer
  has the new address is designed and not built.
* **Socket activation is designed and unbuilt** ([architecture
  §13](architecture.md#13-platform-notes)), so the agent socket exists from
  start-up rather than on first connection.
* **Log aggregation is `journalctl --user -u ladulas.service`.** There is
  nowhere central for the audit logs of several machines to be read
  together, and the audit log deliberately stays on the machine that wrote
  it.
