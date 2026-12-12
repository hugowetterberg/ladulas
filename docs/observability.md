# Observability

Every metric the daemon and the relay export, and what a change in one
means. The definition of most of them is in the name; what is worth
writing down is which direction is bad, what is routinely non-zero, and
what the number should be read against.

| Document | What it settles |
|---|---|
| [`README.md`](../README.md) | What the repository holds, how to build and run it, every configuration flag, and what is still missing. |
| [`docs/architecture.md`](architecture.md) | How the service is built: roles, process model, subsystems, protocol, and the decisions behind them. |
| [`docs/ops.md`](ops.md) | Running it: dependencies, ports, bootstrap order, failure modes and what to do about each. |
| **`docs/observability.md`** (this) | Every metric the daemon and the relay export, and what a change in one means. |

What this document does **not** cover: what to do when a number has moved,
which is [ops.md](ops.md)'s failure-mode catalogue — every failure mode
there names its signal, and this is where that signal is defined.

**Both ports are unauthenticated and neither carries an identifier.** No
fingerprint, no request id, no instance id, no key label, no payload. The
metrics surface is the least protected one an instance has and the one
whose output is written down and kept, so everything that could name a
person, a machine or a request stays in the audit log
([architecture §14](architecture.md#14-management-surface-the-control-socket-and-cli)).
That is a constraint on what can ever be added here, not just a
description of what is here now: a label whose values come from the store
is a label that does not get added.

## Where the numbers come from

All collectors are declared in one place, `internal/observe`, and
registered through a registry the debug server owns — never a package-level
variable, never the default registry. The two server binaries are the only
things in the tree that link a Prometheus client at all; `approval`, `peer`
and `relay` expose a function field or a small interface and know nothing
about metrics, which is what keeps the library out of the phone's gomobile
build ([architecture §18](architecture.md#18-the-library-boundary)).

Three sets are the library's rather than this repository's, registered on
both binaries and documented by upstream: `go_*` (the Go runtime
collector), `process_*` (open file descriptors, resident memory, CPU, and
`process_start_time_seconds`), and `go_build_info`. They are worth having
here for one reason beyond the usual: `process_start_time_seconds` is how
a counter reset is told apart from a quiet period, and the daemon restarts
more often than a server does — it is a user unit, so it goes down with the
session.

**The daemon's port is off unless an address is named for it, and the
relay's is on loopback by default.** Neither is a default an operator
should leave alone without reading
[ops.md](ops.md#endpoints-and-ports) — the reasoning is in
[architecture §14](architecture.md#14-management-surface-the-control-socket-and-cli).

## Approval — the daemon

The pair to watch is `ladulas_approval_requests_total` against
`ladulas_approval_decisions_total{decision="approve"}`. Requests that
arrive and are never approved are the shape of every interesting failure
here: an approver that is not there, a policy that is denying more than
its author meant, a phone that nobody is picking up.

* **`ladulas_approval_requests_total{origin,kind}`** — requests that
  reached the engine. `origin` is `local` for something on this machine
  (ssh, `ladulas-sign`) and `peer` for a paired instance asking this one to
  decide or to sign; `kind` is the request kind — `ssh_auth`, `git_sign`,
  `sshsig`, `key_list`, `pairing`, `opaque_sign`, `tool_use`,
  `secret_resolution`, `git_hold`, `rule_protect`, and `strict_lift` for a
  request to lift a strict mark from a secret (decision BP). A rise in
  `{origin="peer"}` is somebody else's machine using a key that lives here,
  which is either the point of the pairing or the first sign that a
  requester has been taken.
* **`ladulas_approval_decisions_total{origin,decision,source}`** — the
  answers. `source` is what decided, and it is the label that carries the
  information: `user` is a person who answered a prompt, `policy` and
  `grant` are answers given in advance, `hard_rule` is something no policy
  can override
  ([architecture §9](architecture.md#9-approval-engine-and-policies)), and
  `timeout`, `no_approver` and `cancelled` are requests that reached nobody.
  Every request produces exactly one decision, so decisions lagging
  requests over a window means requests are still open, not that they were
  lost.
* **`{source="no_approver"}` rising is the one that needs an operator.**
  It means the engine had a request and nowhere to send it: a headless box
  whose only approver has been revoked or is unreachable, or a desktop that
  is soft-locked with no peer paired. Nothing retries it into working.
* **`{source="hard_rule"}` is never routine.** It is an unclassifiable
  payload, a forwarded-agent request, or a git context that does not
  describe the commit it would sign — the last of which is the compromised
  requester of
  [architecture §16](architecture.md#16-security-considerations). One is
  worth reading the audit log over; a stream of them is worth acting on.
* **`ladulas_approval_wait_seconds{origin}`** — from a request arriving to
  it being decided, computed from the timestamps on the audit entry rather
  than from a stopwatch, so it is the same number the log shows. The long
  tail is a person walking back to their desk and is not a fault. What it
  is useful for is the other end: a p50 in milliseconds means grants and
  policy are doing the work, and a p50 in tens of seconds means somebody is
  answering nearly every signature by hand, which is how approval fatigue
  starts ([architecture §16](architecture.md#16-security-considerations)).
  The buckets run to 3600s because that is the signing budget
  ([architecture §9](architecture.md#9-approval-engine-and-policies),
  decision AJ), so a request that ran the clock out lands in the top bucket
  rather than past every bucket there is. They stopped at 300s while the
  budget was five minutes, and had to move with it. `ssh_auth` has about two
  minutes before sshd gives up on the login regardless, so its p99 living
  anywhere near the top of this histogram is a different fault from a
  signature's.
* **`ladulas_signatures_total`** — signatures actually produced with a key
  held here. It trails approvals, and the gap is real rather than an error:
  a request can be approved and then never signed, which is what a
  requester that gave up looks like. Approvals with no signatures following
  them is the interesting direction.
* **`ladulas_audit_entries_total{event}`** — every line written to the
  audit log, by event: `request`, `decision`, `signature`, `grant`,
  `lifecycle`, `key_transfer`, `error`. The counters above are derived from
  the same stream, so this is both a superset and the way to see the events
  that have no counter of their own. **`{event="key_transfer"}` is the one
  to alert on** — a portable key left or arrived at this machine
  ([decision S](architecture.md#10-keys-and-key-storage)), which is rare,
  deliberate, and the thing somebody wants to know about immediately if it
  was not them. `lifecycle` covers unlocking, sealing, key imports and the
  daemon starting.

## Pairing discovery — the daemon

* **`ladulas_pairing_announcements_total{outcome}`** — pairing windows put
  on the local network over DNS-SD while their PIN was on screen
  ([decision AW](architecture.md#7-identity-pairing-and-trust)).
  `announced` is one whose probe finished and that went out — or whose
  probe was still renaming past "desk (2)" after three seconds, which
  goes out once it settles; `not_announced` is a PIN shown with the
  listener bound nowhere on a local network — off, loopback, or a tailnet
  only — the multicast socket refusing to open, the probe failing, or the
  screen closing before the probe finished, so no joining machine could
  have listed it. A `not_announced` is not a failed pairing:
  the PIN with an address and the full code both still work. What this
  cannot show is whether anybody *heard* an announcement — a firewall
  dropping UDP 5353 looks exactly like `announced` from here
  ([ops](ops.md#the-other-machine-does-not-show-up-in-the-list)).

## The tunnel upgrade — the daemon

* **`ladulas_tunnel_events_total{event}`** — what happened to the tunnel
  upgrade ([decision AX](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)), one
  event at a time. `server_started` and `server_failed` are the long-lived
  tailcat server coming up or not: one `server_started` per unseal and per
  switch turned on is normal. A climbing `server_failed`, on the links'
  backoff, is the first region pick failing — the DERP map unreachable —
  since a start with a persisted region does not contact DERP and fails
  only for local reasons; it costs the tunnel and nothing else
  ([ops](ops.md#the-tunnel-is-on-and-its-server-never-comes-up)).
  `offer_received` and `offer_withdrawn` are peers' offers changing a trust
  record — written on change only, so these count changes, not beats.
  `admitted` and `revoked` are client keys going on and off the allowlist
  outside a server start (the rebuild at start is not counted, since it is
  the same keys again). `refused` is a connection the tunnel listener's
  gate turned away: an identity that is not paired, or a paired one with a
  client key it never offered. `region_refused` is a peer's tunnel address
  whose DERP region failed the region rule, so its server address was not
  kept. The dialling half ([decision AY](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09))
  adds six. `raised` and `raise_failed` are clients raised to peers' servers
  in the background, or not: a few `raised` per link per unseal is normal,
  and so is one per burst of calls from the dialer after its reaper
  closed the last; a steady `raise_failed` is one of the causes in
  [ops](ops.md#the-tunnel-does-not-raise). `failed` is a tunnel that broke
  while in use, which sends traffic back to the direct path and holds the
  tunnel back for its dwell; a call that ran out its own deadline through
  the tunnel is not one, and does not count. `switched` is a link moving between paths
  make-before-break and `fallback` one moving because its path broke;
  neither is a presence change, so neither shows anywhere else — a
  `switched` rate that keeps pace with beats is a tunnel flapping between
  punched and relayed. `reoffered` is this instance saying its offer again
  over a direct contact after a failure. The pairing server
  ([decision AZ](architecture.md#7-identity-pairing-and-trust)) adds two:
  `pairing_server_started` and `pairing_server_failed` are a displayed
  code's pairing server coming up, or not inside the eight seconds the code
  waits for it — one `pairing_server_started` per code shown with the
  tunnel up is normal, and a `pairing_server_failed` is a code that went on
  screen saying *off-network pairing unavailable*
  ([ops](ops.md#the-full-code-does-not-pair-across-networks)). A code shown
  with the tunnel off or its server not up counts neither. `other` is a
  word this build does not know.
* **`ladulas_tunnel_server{state}`** — the long-lived server, 1 for the
  state it is in: `off` (the upgrade switched off, or a build without
  tailcat), `starting` (built and not up yet — for long, the first region
  pick cannot fetch the DERP map), `up` (built and offering its address to
  peers). `up` does not say the server holds a DERP connection: with a
  persisted region the server starts without contacting DERP, so a region
  that is unreachable or withdrawn reads `up` here and nothing reports it
  yet ([ops](ops.md#the-tunnel-says-up-and-nobody-can-reach-it)). Every state is emitted
  so that off and absent read differently, and like the other peer-node
  gauges it is absent while sealed. Which path each peer is on is the
  `path` label on `ladulas_peers`, below. Until 2026-10-14's second step
  this said nothing dialled over the tunnel yet, and the label was promised
  with the dialling.

## State gauges — the daemon

These are read off the running instance at scrape time rather than kept in
step with it, so they answer for the moment they were asked and there is no
mirror to go stale. Reading them takes the instance's read lock and
touches no disk; they are as cheap as the scrape interval makes them.

* **`ladulas_lock_state{state}`** — 1 for the current state and 0 for the
  other three (`sealed`, `unlocked`, `locked`, `uninitialized`). Every
  state is emitted rather than only the current one, so that "sealed"
  cannot be confused with "the daemon stopped answering" — the second is
  the metric disappearing, and it is a different problem.
  [Architecture §10](architecture.md#10-keys-and-key-storage) is what the
  four mean; `sealed` after a restart is the design rather than an
  incident, and `sealed` an hour later means nobody has unlocked it and
  nothing on that machine can sign.
* **`ladulas_lock_state_since_timestamp_seconds`** — when it entered that
  state. The useful reading is `time() - ` this while sealed, which is how
  long the box has been unable to sign.
* **`ladulas_keys`, `ladulas_grants`, `ladulas_key_offers`** — this
  instance's own keys, live TTL grants, and keys a peer has handed over
  that are waiting for somebody to accept or refuse
  ([decision S](architecture.md#10-keys-and-key-storage)). A non-zero
  `key_offers` needs a person: nothing else will ever mention it on a box
  nobody is sitting at, and it stays until it is answered.
* **`ladulas_parked_keys`** — keys programs have put in the agent with
  `ssh-add` or its equivalent, Teleport's `tsh` being the usual one
  ([decision AU](architecture.md#10-keys-and-key-storage)). They are held
  in memory rather than in the store, so unlike `ladulas_keys` this is
  emitted while sealed, as zero: the seal dropped them, and zero is the
  answer rather than an inability to give one. A working developer
  machine reads one or two here for the working day. A count that climbs
  towards the daemon's limit of sixty-four is a program adding keys in a
  loop, and `ladulas keys list --local` says which session it is.
* **`ladulas_endorsements{state}`** — promises other holders of a key have
  made about a machine
  ([decision AG](architecture.md#9-approval-engine-and-policies)), by what
  this instance does with them. `live` is the one to watch: it is this
  instance signing for a paired machine **without asking anybody**, which is
  the number that answers "is this box auto-signing, and under whose
  promise" on a machine nobody is sitting at. `carried` is a copy it
  presents when it borrows and never acts on, and is the ordinary state on a
  keyless requester. `inert` is one it holds and will not apply, which is
  usually a pairing revoked since the promise was made. A `live` count that
  is not zero and that nobody expected is what `ladulas endorsements list`
  is for.
* **`ladulas_borrowed_keys{state}`** — keys that live on a paired peer, by
  whether they can be used right now: `usable`, `unreachable`, or
  `held_here` for one this instance also holds its own copy of.
  **`unreachable` is the ordinary state of a key on a phone in a pocket and
  is not a fault** ([decision N](architecture.md#10-keys-and-key-storage));
  what is worth watching is `usable` falling to zero on a machine that has
  no keys of its own, because that box can no longer sign anything.
* **`ladulas_peers{state,path}`** — paired peers by whether a link is up
  (`online`/`offline`) and which path it is on
  ([decision AY](architecture.md#19-decisions-resolved-2026-08-08-extended-2026-08-09)):
  `direct` (a pinned TLS connection to an address), `tunnel_direct` (the
  tunnel over a punched UDP path), `tunnel_relayed` (the tunnel through a
  DERP relay — free, throttled, and where large transfers slow first;
  [ops](ops.md#a-pair-is-on-a-relayed-tunnel-and-large-transfers-are-slow)), and
  `none` for every offline peer. All four combinations are emitted, zeroes
  included. The relay's region is deliberately not a label: it is a value
  from a peer's address and would make a series per region. The `path`
  label is new on 2026-10-14; a query on `state` alone still sums
  correctly. A desktop peer that is `offline` for long is a fault; a phone
  is `offline` nearly always by construction, since it never listens and
  dials only when somebody opens the app
  ([architecture §3](architecture.md#3-system-overview)). The gauge cannot
  tell you which kind a peer is — it has no identifying label and will not
  get one — so read it against how many of the pairings are phones.
* **`ladulas_pending_pairings`** — pairings waiting for somebody to answer.
  **Every non-zero value needs a person, and nothing will time it out**: a
  pairing does not expire, and the command that raised it is usually long
  gone ([decision M](architecture.md#7-identity-pairing-and-trust)).
* **`ladulas_peer_listeners`** — how many addresses the peer channel is
  bound to. Zero means no peer can reach this instance at all, which is
  either peering switched off deliberately or a sealed store — the identity
  key that authenticates the channel lives inside the store, so a sealed
  instance cannot listen.
* **`ladulas_child_state{child,state}`** — the processes `ladulasd` starts
  (decision BO), `sync` and `broker`, 1 for the state each is in and 0 for
  the rest. **`blocked` needs a person**: the child waits for somebody to do
  what `ladulas child` says and run `ladulas child start`, and nothing
  starts it again before that. `waiting` on `sync` is the store sealed.
  Absent on an instance that starts no children (`ladulas agent`).
* **`ladulas_child_restarts_total{child}`** — times each child was started
  again since the daemon started, after it ended, missed its heartbeat or
  was restarted by hand. A climb is a child that keeps crashing or hanging;
  `ladulas child` says how the last one ended, and `journalctl --user -t
  ladulas-<child>` has its log
  ([architecture §3](architecture.md#3-system-overview)).

**The store gauges are absent rather than zero while the store is sealed.**
`keys`, `grants`, `key_offers`, and everything from the peer node, are only
emitted when there is a store open to read them from. "No keys" and "cannot
say" are different answers, and a dashboard that read the second as the
first would show every machine losing all its keys every time it was
sealed. Alert on `ladulas_lock_state{state="sealed"}` instead, and treat
absent gauges as its consequence.

## Wake-ups — the relay

The pair to watch is `ladulas_relay_wakeups_total{outcome="delivered"}`
against everything else that outcome label can be. Only `delivered` means a
notification went out; the rest are all reasons one did not, and each of
them is a different problem.

* **`ladulas_relay_wakeups_total{style,outcome}`** — `style` is `alert` (a
  banner asking for a person) or `silent` (a background wake for something
  a grant will answer). The outcomes:
  * `delivered` — a push was accepted by the platform. This is the number
    the service exists to produce.
  * `throttled` — paced against the per-instance limit, five seconds for
    alerts and sixty for silent wakes. Occasional throttling is the
    mechanism working during a burst of commits. Sustained throttling on
    one instance is the leaked-instance-id case
    ([architecture §11](architecture.md#11-wake-ups-and-push-all-optional)):
    the harm is bounded to a banner, and the relay cannot tell you which
    instance without a label it will not have.
  * `unknown` — no device has ever registered that instance id, or the
    registration has been dropped. A requester that keeps producing this is
    knocking at a door that was never there.
  * `unregistered` — the platform says the token is dead; the registration
    is dropped as this is counted, and the requester drops the route when
    it reads the answer. **A spike here is a phone that was reinstalled or
    restored**, and it should be followed by a registration within minutes
    of somebody next opening the app. If it is not, the phone is not coming
    back on its own.
* **`ladulas_relay_registrations_total{platform}`** — registrations
  accepted. It rises on installs, reinstalls and token rotations, and not
  on use, so on a relay serving one person it is close to flat: on guppy it
  has one device registered and the counter moves a handful of times a
  year. A registration that is refused because the instance id belongs to
  another identity does not appear here — it is a `permission_denied` in
  the RPC counter below, which is where the abuse case shows up.
* **`ladulas_relay_pushes_total{platform,outcome}`** — the call to APNs
  itself, by what it answered: `sent`, `unregistered`, or `failed`. `failed`
  is the one that is nobody's fault but yours to fix — a signing key Apple
  no longer accepts, the wrong host for the token's environment, or APNs
  being down. Wake-ups with `outcome="delivered"` and pushes with
  `outcome="sent"` should track each other exactly; they are two counts of
  the same event kept apart because one is the answer given to the
  requester and the other is what the platform said.
* **`ladulas_relay_push_duration_seconds{platform}`** — time waiting for
  APNs, which is the only thing this service waits for. It answers the
  question a slow relay always raises: whether the slowness is Apple's. A
  p99 in the tens of milliseconds is ordinary; seconds mean APNs is
  struggling or the host's egress is.
* **`ladulas_relay_devices`** — registrations held, read from the store at
  scrape time. It is the whole of this service's state, so **a drop to zero
  that nobody caused is a state file that went missing**, and every phone
  will re-register only when its app is next opened.

## RPC — the relay

* **`ladulas_relay_rpc_requests_total{procedure,code}`** — every call
  served, by procedure (`ladulas.v1.RelayService/Register`, `/Wake`) and
  connect status code. This is where calls that never reached a wake-up
  outcome are counted, which makes it the companion to every counter above:
  `unauthenticated` is a signature that did not verify or a clock too far
  from the relay's, `permission_denied` is an instance id claimed by a
  second identity, `unavailable` is a push that failed, and
  `invalid_argument` is a malformed call.
* **`unauthenticated` on an open port is background noise, not an
  incident.** The relay is reachable by anything on the tailnet and the
  signature check is the gate; what is worth reading is the ratio, since
  the requesters that matter never produce one except when a clock has
  drifted.
* **`ladulas_relay_rpc_duration_seconds{procedure}`** — time in the
  handler. `Wake` includes the push, so it should sit just above
  `push_duration_seconds`; a gap between them is time spent in the store or
  the throttle rather than at Apple.

## Conventions

* **A labelled counter does not exist until it has counted something.**
  `ladulas_relay_wakeups_total{outcome="unregistered"}` is absent on a relay
  where no token has ever died, which is not the same as zero and will
  break an alert written as `== 0`. Use `absent()` deliberately, or compare
  rates.
* **Counters reset when the process restarts**, and the daemon is a user
  unit that goes down with the session. Read them as rates, and use
  `process_start_time_seconds` to tell a restart from a quiet week.
* **A gauge that is absent is a statement.** The daemon emits nothing it
  would have to guess at: the store gauges disappear while sealed and the
  peer gauges disappear when peering is off, in both cases because there is
  no honest number to report.
* **Unbounded values never become labels.** Fingerprints, instance ids,
  request ids, key labels, peer names and file paths are all things this
  process knows and none of them appear here — partly for cardinality and
  mostly because of what the port is
  ([architecture §14](architecture.md#14-management-surface-the-control-socket-and-cli)).
  Enum-derived labels fall back to `other` for a value this build has no
  name for, so a peer running a newer schema cannot invent a time series.
* **Nothing here is a leader-only metric**, because nothing in Ladulås
  elects a leader. Every number is about the one process that produced it.
