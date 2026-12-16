# Ladulås

Ladulås replaces 1Password's SSH agent and git commit signing with a
distributed approval system. It takes over the agent socket and
`gpg.ssh.program` on a machine, and every signature it makes is approved —
by a prompt on that machine, by a policy or a time-boxed grant made
earlier, or by a paired instance somewhere else. The name is apt: Magnus
Ladulås put a lock on the barn.

The part that is not an ordinary agent is the "somewhere else". Instances
pair with each other over any IP path, and approval travels between them:
a headless box with no keys of its own lists the keys its paired phone
holds and asks the phone to sign; a desktop reached over SSH while its
screen is locked keeps working because the phone in your pocket is what
answers. Keys never move as a side effect of being used — the holder makes
the signature — and there is **no mandatory infrastructure**: peers connect
directly, and the optional push relay only ever says "something is
pending".

The rich prompt is the other half. `ladulas-sign` replaces `ssh-keygen` as
git's signing program, so what you approve is the commit message, the
repository, the branch and the diff rather than a hash; an SSH login shows
the destination host read out of the bytes being signed.

## Documentation

| Document | What it settles |
|---|---|
| **`README.md`** (this) | What the repository holds, how to build and run it, every configuration flag, and what is still missing. |
| [`docs/architecture.md`](docs/architecture.md) | How the service is built: roles, process model, subsystems, protocol, and the decisions behind them. The design authority. |
| [`docs/ops.md`](docs/ops.md) | Running it: dependencies, ports, bootstrap order, failure modes and what to do about each. |
| [`docs/observability.md`](docs/observability.md) | Every metric the daemon and the relay export, and what a change in one means. |

The architecture document's section numbers (`§10`) and decision letters
(`decision P`) are **stable identifiers cited from code comments** — over a
thousand citations across the tree. Sections are corrected and extended;
they are not renumbered.

The links between these documents are checked by `go test ./docs/`, which
runs as part of `make test`: a relative link that does not resolve, or an
`#anchor` that no heading produces, fails the build.

## Repository layout

```
cmd/
  ladulas/        desktop application and management CLI (one binary)
  ladulasd/       the headless daemon, and the sync process and the
                  broker as its children (decision BO)
  ladulas-sign/   git's signing program: rich commit prompts
  ladulas-relay/  the optional wake-up relay (APNs)
contrib/
  cloudflare-push/  the same relay as a Cloudflare Worker, in TypeScript,
                  on D1 (decision BU)
pkg/              what a mobile core binds against, and so what is
                  public: an import path anybody can name, with no
                  compatibility promise attached to it (§18, §21)
  agent/          SSH agent server, request classification, session-bind
  apns/           APNs client: ES256 JWTs from a .p8
  approval/       engine, policies, grants, prompts, audit log
  avatar/         the picture drawn beside a fingerprint (decoration)
  bridge/         the one http.Handler every GUI host serves
  changes/        the change hub: a version per Observe topic (CE)
  gitctx/         commit object parsing and diff collection
  hardware/       the seam to a platform's secure element
  identity/       instance keys, fingerprints, signed artifacts
  keystore/       the age-encrypted store, DEK wrapping, portable keys
  peer/           links, inbox, pairing, borrowed keys, wake-ups
  peercred/       the uid check, and the session a request came from
  protocol/       generated protobuf and connect-go services
  relay/          the wake-up relay service, and its client
  sshsig/         SSHSIG wrapping
  storepb/        the store document's protobuf types
  transport/      pinned-TLS listener and dialer, bind policy
  trust/          pairing PINs and codes, trust records, directions
internal/         the desktop's and the daemon's own halves, which no phone
                  reaches and nothing outside this repository may import
  app/            the assembly: store, engine, sockets, lock states
  auditdb/        the audit log in SQLite, hash-chained (decision BP)
  branding/       the app icon and the tray glyph, composed from source/
  command/        the shared command tree of ladulas and ladulasd
  cpace/          the PIN exchange (CPace on ristretto255)
  desktop/        every decision the desktop window makes, with no toolkit:
                  popup queue, card, grant picker, tray state, one instance
  desktopui/      the desktop application, drawn with Fyne: window, sidebar,
                  gate, every page, popups, sheets and the tray, drawing
                  what desktop/ decides (no GL driver, no tag)
  desktopui/kit/  Fyne widgets copied from psync: theme, splitter, layouts,
                  nav items, icons, list helpers, tabs, toast (no driver)
  discovery/      the pairing window on the LAN: DNS-SD announce and browse
  dnssd/          brutella/dnssd v1.2.14, patched to keep to named interfaces
  frontend/       the desktop's half: a bridge host that is a socket client
  integration/    cross-package tests: two instances, an agent, a signer
  localapi/       the control socket: SigningService and ControlService
  logind/         suspend and session-lock triggers over D-Bus
  observe/        metrics and pprof: the only package that links Prometheus
  signcli/        the ssh-keygen -Y CLI contract ladulas-sign implements
  sync/           the sync daemon (decision BI, from psync): file, git and
                  rule sync, its local API and its Fyne pages; it reaches
                  peers only through ladulasd and holds no key
  testutil/       instances a test can start
  tui/            the terminal shell: the same front end, drawn with keys
  tunnel/         the tunnel upgrade's tailcat server: the only importer of
                  tailcat (decision AX; tag notailcat leaves it out)
proto/            the schema those are generated from
viewer/           the phones' diff pane: a small HTML/JS bundle opened at
                  /?diff=<id>, embedded by pkg/bridge (§12)
contrib/          the systemd user units and the desktop entry
docs/             architecture, ops, observability
```

`pkg/` is the whole of the public surface. A mobile core built out of this
module binds those packages, which is why they are not `internal/` and why
nothing in them is promised — §21 is that seam, and what it means for a
change made on this side of it.

## Build and development

Go 1.27.1 or later — what the pinned tailcat requires, and since `go mod
tidy` ignores build tags, what the whole module and every `pkg/` consumer
requires with it (decision AX). `buf` is the only tool that has to be
installed separately; the protoc plugins are `go tool` entries in `go.mod`.

The daemon binaries carry the tunnel upgrade's tailcat stack, which is most
of their size. `-tags notailcat` builds them without it: such a build
offers no tunnel and tells its peers so. Nothing under `pkg/` links it
either way — `go list -deps ./pkg/...` names no `tailscale.com` package —
so a phone core never carries it.

| Command | What it does |
|---|---|
| `make` | `generate lint test` — what CI runs |
| `make tools` | Installs `buf` |
| `make build` | Builds every binary into a scratch directory, never the tree |
| `make gui` | Builds `ladulas` with the desktop application (`-tags gui`: Fyne, cgo and the GL headers) |
| `make install` | `go install`s the daemon, the signer and then the desktop binary, in that order |
| `make install-headless` | The same three with no desktop application in any of them, for a box with no display or no GL headers |
| `make install-dropin` | Points an already-installed `ladulas.service` at the `ladulasd` in `$GOPATH/bin`. `make uninstall-dropin` takes it back out |
| `make lint` | `golangci-lint run`, which must be clean. CI pins **v2.13.0**; a local copy that is older will pass things the release job fails |
| `make test` | `go test ./...` |
| `make generate` | `buf lint`, `buf generate`, `go mod tidy` — the only way protobuf is regenerated |
| `make viewer` | The checks that keep the viewer bundle (the phones' diff pane) self-contained and closed |

Two rules that are not obvious from the target list. **Protobuf is
regenerated only through `make generate`** — the toolchain runs in Docker
and `protoc` is never run by hand. And **`main` has to stay green**, which
is a heavier obligation here than it looks: a consumer builds against a
pseudo-version of this branch rather than against a release, so a commit
that does not compile is a commit nobody can build anything from.

The desktop's pages can be looked at without a display: with
`LADULAS_SCREENSHOTS` naming a directory, `go test -tags gui -run
TestScreenshots ./internal/desktopui/` draws the Tools pages, their editors
and the Rules page's problems with sample data at the window's size, in the
light theme, and writes each as a PNG there. Without it the test is
skipped.

There is no phone target here. What a phone needs from `pkg/` — that it
compiles for android and ios, and links nothing desktop-only unless it
asks, as it does for `pkg/tunnel` — is checked by `internal/phonebuild` in
`make test`. `gomobile`'s type rules apply to the apps' own bind surface,
not to `pkg/` (§21). §21 has the rest of what nothing here checks.

## Running a local instance

The daemon comes up **sealed**, or **uninitialised** if there is no store,
and serves either way — that is what makes a box reached over SSH able to
say what is wrong with it.

```
make install
cp contrib/ladulas.service ~/.config/systemd/user/
systemctl --user enable --now ladulas.service

ladulas status          # says uninitialised, and what to do about it
ladulas init            # creates the store; asks for a passphrase twice
ladulas keys generate work
ladulas keys list
```

Then point ssh and git at it:

```
make install-env        # SSH_AUTH_SOCK, from the next login onwards
git config --global gpg.format ssh
git config --global gpg.ssh.program ladulas-sign
git config --global user.signingkey "key::$(ladulas keys public work)"

ladulas doctor          # says whether any of that did not take
```

`make install-env` puts `contrib/50-ladulas-agent.conf` in
`~/.config/environment.d/`, which the systemd user manager reads at
startup — so the GUI, every user unit and every terminal opened from the
desktop get the variable without a line in anybody's shell rc. It takes
effect at the **next login**; for this one, and for sessions systemd did
not start (an `ssh` into the box, a bare TTY), add it to your shell rc:

```
export SSH_AUTH_SOCK=$XDG_RUNTIME_DIR/ladulas/agent.sock
```

**`SSH_AUTH_SOCK` is contended**, and the interesting failure is not that
it is unset but that it is set to somebody else's agent: GnuPG's
`gpg-agent-ssh.socket`, 1Password and Secretive all want it, whichever
writes last wins, and the symptom is a key list from the wrong agent rather
than an error. `ladulas doctor` names which agent has it.

The desktop application is Fyne (decision BB), and building it needs cgo
and the GL, X11 and Wayland headers: on Arch `mesa`, `libx11`,
`libxcursor`, `libxrandr`, `libxinerama`, `libxi`, `libxxf86vm`, `wayland`
and `libxkbcommon`; on Debian and Ubuntu `gcc pkg-config libgl1-mesa-dev
xorg-dev libwayland-dev libxkbcommon-dev`. Nothing else needs them — the
window's own code in `internal/desktop` and `internal/desktopui` carries no
tag and tests on Fyne's test driver with no display, so `make test` covers
it anywhere. `make install` installs `ladulasd` and `ladulas-sign` before
`ladulas`, so a machine missing the headers still gets the daemon and the
signer. On a box with no display, use **`make install-headless`** instead:
it installs the same three commands and only `ladulas gui` refuses to run.

The one unit is the whole of it: `ladulasd` starts the sync process and
the broker itself, as its children (decision BO), and `ladulas child`
lists them. A machine that ran `ladulas-sync.service` or
`ladulas-broker.service` before is upgraded once, by
[ops.md's runbook](docs/ops.md#upgrading-to-one-unit); until it is,
`ladulasd` refuses to start a child beside its old unit and says what to
run.

Without the unit, `ladulasd run` in a terminal does the same thing and
approves at the terminal. With a piece missing: no `ladulas-sign` and git
still signs through the agent with a poorer prompt; no logind and the
automatic locks are off and say so; no peer paired and everything still
works locally, which is the single-machine 1Password replacement.

### Answering in a terminal

```
ladulas tui
```

`ladulas tui` attaches to the running daemon as an approver and draws the
card the desktop window draws — the commit, who is asking, which key, and
the diff a file at a time — with the same answers under it, including
"approve for a while". It is a client of the daemon like `ladulas gui`
(decision AK), so it opens no store and holds no key, and quitting takes
only this approver away: anything still waiting goes on waiting for the
window, the phone or whoever else can answer. It hears of a seal or an
unlock elsewhere as it happens, on the same stream the window draws from
(decision CE).

`enter` and `a` approve once, `w` opens the promise, `d` denies, and `?` lists
the rest. It needs a terminal to draw on and says so if it is given a pipe.
On a tool or secrets request `A` shows the rule that would allow requests
like it, and a second `A` saves the rule and approves this one (see
[tool rules](#tools-and-secrets-the-rules-a-screen-writes)).

**`e` opens the tool rules**, docat's rule editor: the list, `enter` to edit
one, `n` for a new one (over a tool card it starts from the rule `A` would
save), `c` to copy, `d` to delete, `o` to turn read-only auto-approval on or
off. In the form `enter` types into a row or adds to a list, `a` and `x` add
and remove elements, `J`/`K` move them, `←`/`→` change a choice, and
`ctrl+s` saves. Opened over a tool card, the list marks the rules that match
that request and the form says, as you write, whether the rule does.

**`t` opens the Tools pages**, the window's MCP servers, Commands and
Secrets as three tabs (`tab` between them): each server's and command's
status, rules and the secrets it hands over, the strict ones marked; the
secrets a folder at a time (`enter` in, `esc` out, `/` to find one at any
depth) with where each is used and when it was last handed out; and the
Vault paths resolutions here have read. `s` marks a secret, a Vault path or
a folder strict at once, or asks for its mark to be lifted — a request a
person decides, which comes up on this screen when it is this terminal that
asked. `t` again goes back to the card.

The pages edit what they list, as the window's do. `enter` on a server, a
command or a profile opens its form, which takes the rule editor's keys —
`enter` types into a row or adds to a list, `a` and `x` add and remove,
`←`/`→` change a choice, `ctrl+s` saves, `D` removes the entry, and `e`
opens the rule editor. A variable or header is one row, typed as
`NAME=value`; `s` on it picks a secret, starts a Vault reference, or writes
a new secret through a field that draws dots. On Secrets, `n` writes a new
secret in the folder on screen, `v` replaces a secret's value and `D`
deletes it; the resolver's Vault address, cache and api:// template, and
the profiles, are rows at the top. `m` moves a server's plain
`Authorization` header into a secret, and `p` on where a command may run
picks one of the projects this machine syncs.

**`T` takes over**, as it did in docat: the agent machines that ask this
one run their commands, resolutions and MCP sessions here from now on,
whichever trusted machine somebody is at, until `ladulas holders release`.
The desktop window has the same pair of buttons at the foot of its Rules
page.

**The change is three screens.** The card is the facts and the list of files;
`f` opens that list, where typing narrows it to the file you are looking for;
and `enter` there reads one file's change on a screen of its own. `n` and `p`
step straight from one file to the next without the list, and `r` asks the
requesting machine for the rest of a diff that was cut short.

`enter` is the answer **only on the card** — in a change it closes the change,
because a signature is not something to approve by reflex while scrolling
through code. The letters still answer from anywhere, being deliberate.

With nothing waiting it says how long the next request will wait for an
answer, and — on a sealed or locked store — that nothing is going to be asked
of it at all, which is the state where an empty screen would otherwise be
reassuring and wrong.

It is not the same thing as `ladulasd run`'s terminal prompt: that one is
inside the daemon, on the daemon's own stdin, and offers a yes, a no and four
fixed lengths. Both may be attached at once, and the log tells them apart as
`console` and `terminal`.

**It picks up what is already waiting**, so starting it because something is
stuck is the point rather than too late (decision AL): a `git commit` that has
been hanging for twenty minutes comes up on the first screen, with its own
clock rather than one that starts when you look at it.

**And it can open the store.** `u` on a sealed or locked instance gives a
passphrase field, which matters because a terminal is often the only surface in
front of you: an `ssh` session on a box whose window you cannot see. On an
instance that enrolled "unlock at login", `enter` with nothing typed uses the
keychain. `q` does not quit while the field is up — a passphrase may contain a
q — so `esc` first.

### Running the tree on a box that has the package installed

Where a package owns the unit, `ExecStart` is `/usr/bin/ladulasd`, so
installing into `$GOPATH/bin` and restarting changes nothing that is
running. **`make install-dropin`** writes a systemd drop-in that overrides
`ExecStart` to the installed `ladulasd` and reloads the daemon:

```
make install-headless install-dropin
systemctl --user restart ladulas.service
```

`make uninstall-dropin` removes it and hands the service back to whatever
its unit names. Neither target restarts anything — that stays a separate
step, because restarting seals the store (§10, §14) and somebody has to
unlock it again. `systemctl --user show ladulas.service -p ExecStart
--value` is how to check which binary is actually in force.

### Pairing a second instance

```
ladulas pair --listen --tier trusted        # displays a PIN, waits
ladulas pair --join                          # on the other instance: pick it
                                             # from the LAN list, type the PIN
ladulas pair --address host:7373 --pin 123456   # or with its address
ladulas pair --code ladulas-pair-v1.…        # or the full code: no address
ladulas pairings list                        # if the confirmation outlived
                                             # the command that raised it
ladulas peers allow <peer> --approve --key work
ladulas mesh                                 # introduce this machine's
                                             # machines to each other
ladulas mesh --again <a> --again <b>         # ask a pair that said no again
ladulas peers revoke <peer>                  # and on every other machine
```

**One PIN pairing per machine is enough** (decision BV). By default a
pairing brings in the two machines' other machines: once it completes,
each side introduces the other to the machines it is trusted for. Trusted
machines are introduced to each other, and agent machines to every trusted
machine. Each trusted machine shows a card naming the machine that made the
introduction. There is no code to compare, and agreeing is one tap. An agent
machine accepts the trusted machines its own approvers introduce, and a
machine just paired with bring-in accepts the other side's introductions
for an hour. `--no-mesh` on the side displaying the code pairs the two
machines alone. `ladulas mesh` introduces every pair of the machines this
one is trusted for, for machines that were paired before the mesh existed;
pairs already paired are left as they are, except a pairing made before
the tiers, which the introduction replaces with a tiered one once both
sides confirm. Each pair keeps one introduction however often it is run
(decision CF): the introducer relays each side's answer to the other, so
two machines that cannot reach each other still pair, and sends a lost
half again. A pair either side said no to is not asked again by a plain
run, from any machine, for thirty days; `--again` with both machines asks
on purpose. `ladulas peers revoke` tells
every machine this one is trusted for to forget the revoked one as well.
`--local-only` keeps it on this machine, and `--cascade` revokes the
machines it introduced too.
In the window, **Add a machine** has "Bring in my other machines", ticked;
the home page has **Introduce them to each other** under the paired
machines once there are two; a machine's page says who introduced it; and
revoking a machine that introduced others offers to revoke them too.

**The side displaying the code says which tier the pairing is**, and that
settles both records (decision BF, keeping AD's one answer on one
screen): `--tier trusted` for two machines you sit at or a phone, which
approve for each other, lend each other every key and may administer
each other; `--tier agent` when the joining machine is an agent machine
that holds nothing and asks this one; `--tier this-agent` when this one
is. `--intent` and its words (approver, requester, mutual) are still
read, as this-agent, agent and trusted. The other side declares nothing
and is shown the sentence on its confirmation. It is required, because the
alternative was two independent guesses that routinely disagreed; changing
it later means removing the peer and pairing again. On a desktop the same
question, the PIN beside a QR and the full code under them are the **Add a
machine** screen in the window, and the bottom of that screen is the other
end: the machines on this network showing a PIN right now, to pick from and
type the PIN for, and under it a box that takes a PIN with the address
beside it, or the full code pasted from another window. Either then says to
look for the confirmation card.

**On a LAN nobody types an address** (decision AW). While a PIN is on
screen the instance announces it over mDNS/DNS-SD as `_ladulas-pair._tcp`,
under its instance name, on the local-network interfaces its listener bound
— never on container bridges or the tailnet, and never at any other time.
A joining desktop's list and `ladulas pair --join` show what answers; two
entries with one name are both flagged, because anything on the network can
announce any name, and the fingerprints on both cards are still what
decide. Discovery needs inbound UDP 5353 (firewalld's `mdns` service, or
`ufw allow 5353/udp`) and does not cross Wi-Fi client isolation, a router or
most VPNs; `avahi-browse -r _ladulas-pair._tcp` on the joining machine says
whether the announcement is reaching it. Phones never use the list: they
scan the QR.

**The PIN is six digits, good once, for five minutes and five attempts**
(decision AV). It is proved with a CPace exchange, never sent and never
hashed, so each try is one guess the displaying side counts; a typo costs an
attempt, and the displaying side lists every failed one with where it came
from. A joiner is told, in so many words, when the code was already used by
another machine (reject the pairing on the other screen), when the PIN was
refused, and when what answered does not behave like a Ladulås showing a PIN
at all. For one release the displaying side also shows a ten-character code,
labelled for older versions, so an instance that predates the PIN can still
join with `ladulas pair <host:port> --code <that code>`; an older phone scans
the same QR as a new one.

Pairing grants **directions**, never keys; `peers allow` is the separate
decision that lends one, and its flags describe the state wanted rather
than a change to make — anything left out is withdrawn. A pairing that
skipped it is correct and useless.

### Where the peer channel listens

```
ladulas listen                          # what is bound, what peers dial,
                                        # and what was passed over
ladulas listen set 192.168.1.5 auto     # this address as well as the policy's
ladulas listen set off                  # stop listening; still dials out
ladulas listen clear                    # forget the setting
```

With nobody having said, the automatic policy binds the machine's tailnet
addresses **and** its other private ones, tailnet first, and loopback only
when it has neither — having skipped every interface that is up but not
running, and every interface whose name belongs to a container runtime or a
virtual machine (decisions AH and AR). On a desktop with Docker and libvirt
on it that is the difference between three listeners and fourteen, eleven
of which no peer could reach. The tailnet used to take the local network
out; it no longer does, because a tailnet that is down is what a machine
being set up most often has, and the LAN address was the one that worked.

What peers are told to dial is a second list, printed as **Peers dial**. A
tailnet address is advertised under its node name first —
`horatio.tailnet.ts.net:7373` before `100.74.235.31:7373` — which is what
the other machine records and shows; loopback is advertised only by an
instance that has nothing else. **A trust record starts with the addresses a
peer advertised when it paired, and is rewritten with what the peer says the
next time the two speak** — on every presence heartbeat, on every stream a
requester opens, and on every poll a phone makes — so pruning or extending
the list here reaches every paired peer without re-pairing. The one address
a peer is actually reaching this machine on stays on its list whether or not
it is advertised.

`ladulas listen set` remembers the change in the store and rebinds at once;
if the new addresses cannot be bound the previous ones come back and it says
so. It cannot lock you out of the CLI, which reaches the daemon over a unix
socket, only out of peering. The desktop window's Settings screen shows the
same three lists and changes the setting the same way, alongside unlocking
at login (decision AS); a key's cog on its Keys
screen copies the public key, toggles what the agent offers, hands the key
to a paired machine and removes it.

### The tunnel upgrade

```
ladulas tunnel                          # on or off, the server, the region,
                                        # and what turning it on exposes
ladulas tunnel on                       # generate keys once, start the server
ladulas tunnel off                      # close it; every peer drops it
ladulas tunnel derp-map <url|default> [--repick]
```

Two paired machines that both turn it on exchange tailcat keys over the
pinned channel, so that either can reach the other through a NAT with no
tailnet and no port forward (decisions AX and AY). Whatever crosses the
tunnel is the same pinned TLS as a direct connection, and the direct
addresses stay the fallback. It is **off until turned on**, because turning
it on makes this machine's peer listener reachable from anywhere through a
DERP relay — Tailscale's public fleet unless a self-hosted DERP map is set —
for every client key a paired machine offered, and that relay's operator
sees who pairs with whom and when. `ladulas tunnel` and the switch in the
desktop's Settings both say that in so many words.

Once both sides have it on, each raises a client to the other's tunnel in
the background, and **which path carries traffic is decided per peer**: a
tunnel that has punched a direct UDP path, then direct TCP, then a tunnel
relayed through DERP. Nothing waits for a tunnel to come up — a call with no
established path races the tunnel against the direct addresses — and moving
between the two never drops the peer, so the agent's key list stays put. A
tunnel that breaks in use falls back to the direct addresses and is not
trusted again until it has held for three minutes. `ladulas peers` and
`ladulas status` show each peer's path and its tunnel's state in the TUNNEL
column, and `ladulas status` lists the peers whose tunnels reach this machine
under "Inbound tunnels". The DERP region is picked once and kept, because a
tunnel address embeds it; `--repick` picks again, and strands any pair that
can reach this machine only through the tunnel.

**With the tunnel on, the full code pairs across networks** (decision AZ).
While a code is on screen and the tunnel's server is up, the machine runs a
second, short-lived tailcat server for that code alone — fresh keys, any
client admitted up to eight, nothing behind it but the PIN exchange — and
the full code (the QR, the string to paste) carries its address. A joiner
tries the code's direct addresses first and goes through the pairing server
only when none answers; that needs the tunnel on at the joining machine too,
and says "turn on the tunnel to pair across networks" otherwise. The two
then settle through each other's long-lived tunnels. When the code carries
no pairing server, the screen and `ladulas pair` say *off-network pairing
unavailable:* and why. The pairing server closes a few seconds after the
code is used, or with the screen, the five minutes, `ladulas tunnel off` or
a seal; its address is never written down anywhere. Declining or
withdrawing such a pairing while the other machine is asleep still reaches
it when it wakes: the refusal is held, in memory, until the other side has
heard it.

### Asking for permission before the login needs it

```
ladulas ssh-grant git@github.com          # blocks until somebody answers
ladulas ssh-grant bastion --for 2h        # a length to suggest to the approver
```

An SSH login runs on the far server's clock: sshd closes the connection
after `LoginGraceTime`, typically two minutes, so an approval that has to
reach a phone has about ninety seconds to be noticed and answered. That is
fine at a keyboard and hopeless in a pocket, and it is not a number this
side can raise.

`ssh-grant` asks the same question with nothing waiting on it, so the
answer gets the signing budget — an hour by default — and what it produces
is an ordinary grant that the logins afterwards fall under. Use it before
a `git push` or a batch of logins that would otherwise each ask.

It connects to the destination first, and prints what it found:

```
Asking git@github.com what a login would look like…
  Server    github.com:22
  User      git
  Key       SHA256:bgle/IWUw6RDTxbiZ9Zik+ApYrxUMqk+I7ubmJOCqsU
  Host key  SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s
```

Nothing is signed by that: it offers each key the agent holds without a
signature, which is what ssh does to find out the same thing, and the
server says which one it would accept. The connection is necessary because
a promise is matched on strict equality against what the login derives — a
scope built from a guess covers nothing, and looks like it should have.

The destination is written the way ssh takes it, and **ssh's own
configuration decides what it means**: `Host`/`Match` blocks, `User`,
`Port` and `IdentityFile` are all resolved by `ssh -G`.

Two things to know:

* **Run it in the shell that will do the work.** The promise is scoped to
  the session it was asked from, so a grant taken in one terminal does not
  cover a `git push` in another. Approve with the Machine reach on the card
  if that is what you want.
* **The host must be in `known_hosts`.** An unknown host is refused rather
  than guessed at — the fingerprint learned here becomes the scope of the
  promise. Log in with `ssh` once, which is the moment designed for looking
  at a fingerprint, and run it again.

The card has no plain Approve on it: there is nothing to sign, so the
answer is a length or a denial. The exit status is the answer — 0 granted
or already covered, 1 refused or unanswered — so a script can use it.

### The standing permissions, from both ends

```
ladulas grants list             # promises this instance made, and to whom
ladulas grants extend <id> 2h   # give one more time, counted from now
ladulas grants revoke <id>      # take one back
ladulas delegations list        # promises made about this instance, by whom
ladulas endorsements list       # promises about a key that other holders made
ladulas endorsements retract <id>          # take one back, tell every holder
ladulas endorsements retract --key <fp>    # take back everything about a key
```

A third list because there is a third thing (decision AG). A **portable key
can be held by several machines** (decision S), and a promise one holder
makes about a requester is honoured by all of them: the requester carries
the signed statement and presents it wherever it borrows, so the promise
works with the machine that made it asleep. `endorsements list` is what this
instance is signing under, and it shows the copies it merely carries and the
ones it will not act on too, with the reason — because a promise nobody can
see is a promise nobody can take back.

**Any holder of the key may retract**, including one that did not make the
promise, and retracting says which holders were told and which were not.
The ones that were not are still honouring it: a retraction is a delivery,
it gossips between holders, and the promise runs out on its own whether or
not anybody gets through.

Two lists rather than one for the first two, because they are two things
(decision P): a
grant is this instance's own promise and can be taken back here, and a
delegation is somebody else's promise about this instance, which it
applies itself and can only let run out. Ending one of those early is the
approver's `grants revoke`, and the listing names who to ask.

`extend` counts from now rather than adding to what is left, and is
bounded by the longest promise this instance makes — so it tops one back
up and never reaches past what "approve for a while" could have. A promise
that was handed to another machine is re-signed and delivered before the
record here moves; if that machine cannot be reached, nothing is extended
and the command says so.

### Tools and secrets: the rules a screen writes

A program on the machine — docat's holder today — can ask the daemon about
something that is not a signature: a tool an agent wants run, or an env
file's secrets an agent wants resolved (`RequestDecision` on the control
socket, architecture §9, decision BC). The card goes to every screen a
signing request goes to, the paired phone included, and every fact on it is
marked as the asking program's word.

Those requests have rules of their own in `~/.local/share/ladulas/rules.db`,
each row signed with a key derived from the store's data key so that
nothing but the daemon can write one (decision BP), and which — unlike
`policy.json` — the screens write: the desktop application's **Rules**
page, which lists the commands and MCP servers the rules cover and opens each
one's rules drawn as chips, and its rule sheet, which over a waiting request
draws the request's command line for ← and → to pin fewer or more of its
arguments and checks the rule against the request as it changes; `A` and `e`
in `ladulas tui`; and `ladulas rules` (docat's `hpc rules`). A phone answers a request once and writes no rule. Deny wins over
allow; a rule whose glob does not compile denies until it is fixed.

```
ladulas rules ls
ladulas rules set gh-pr-view --allow --for 8h \
    --match '{"kind":"run","argv":["gh","pr","view","**"]}'
ladulas rules set no-repo-delete --deny --match '{"argv":["gh","repo","delete","**"]}'
ladulas rules show gh-pr-view
ladulas rules rm gh-pr-view
ladulas rules read-only on
ladulas rules export > rules.json      # docat's rules.json, with the setting
ladulas rules import rules.json        # in place of every rule; --merge to add
```

`--match` is the rule's match object as `rules export` spells it, and the daemon
checks it as it does a rule written from a screen. `set` replaces a rule with
the same id. Editing the rules by hand is `export`, an edit and `import`: the
database is not a file to edit, and a row changed outside the daemon is not
believed — while one is there, no rule allows anything, and `ladulas rules ls`,
`ladulas doctor`, the desktop's Rules page and the terminal's rule editor say
what it is (the desktop with Remove on each row and *Sign the rules as they
stand* for a rule removed outside the daemon). The rules are loaded only while the store
is unsealed. The first unlock imports a `~/.config/ladulas/tools.json` from an
earlier build and renames it `tools.json.imported`. With `--on` only `ls` and
`show` work: rules are not written over the peer channel.

**Away.** While no desktop application or `ladulas tui` is attached, or the
desk is soft-locked, rules that allow and read-only auto-approval stop
answering and every tool request goes to a person — in practice the phone.
`ladulas status` and the tray say so.

### Env files and secrets: `ladulas run` and `ladulas secrets`

ttrun lives here now (decision BD). `ladulas run -- go run ./cmd/thing`
reads `ttrun.env` (or `--env`), asks the daemon to resolve it, and runs the
command with the values in its environment; `--profile` picks a profile and
`--debug` prints the variables' names and references instead. The daemon
asks first — a tool rule or a person — and reads nothing until it is
approved, so the first run of a command in a project shows a card, and a
rule saved from it (`A` in `ladulas tui`, the rule sheet on the desktop)
answers the next.

```
ladulas secrets set db/password       # read from the terminal, or one line of stdin
ladulas secrets ls [prefix]
ladulas secrets get db/password       # decided like a resolution; trusted machines only
ladulas secrets rm db/password
ladulas secrets strict prod/              # a person decides every resolution under prod/
ladulas secrets strict db/root            # or of one secret; no argument lists the marks
ladulas secrets strict --off prod/        # asks a person to lift it, and waits
ladulas secrets strict vault://secret/prod/   # a Vault folder, at the configured address
ladulas secrets strict --vault-addr https://vault.example vault://secret/ci/token
ladulas secrets strict --seen             # the Vault paths resolutions here have read
ladulas secrets strict --forget vault://secret/old/   # drop them from that list; marks stay
ladulas secrets configure default-vault-addr https://vault.example
ladulas secrets configure --profile stage cache true
ladulas secrets profile set stage vault_prefix stage
ladulas secrets profile api-endpoint stage repository http://localhost:1080
ladulas secrets direnv [envfile]      # export lines; `direnv hook` prints use_ttrun
```

The secrets are in the store, so a sealed instance resolves nothing. A
**strict** secret, or every secret under a strict folder at any depth, is one
no allow rule hands over: a resolution that names it goes to a person every
time, the card says "Strict: a rule cannot answer this", and deny rules still
answer. Marking is immediate; lifting a mark is a request a person approves
— on the desktop, in `ladulas tui` or on the phone — so that a process
running as you cannot clear the mark and then use a rule (decision BP).
A `vault://` path or folder can be strict as well, at one Vault address
(`--vault-addr`, or the configured `default-vault-addr`); a resolution is
matched at the address it uses, and at every address when that address is
one only the caller's `VAULT_ADDR` names. Nothing here may list Vault, so
`--seen` lists the paths resolutions have read, which is what the Secrets
page offers to mark too; `--forget` drops a path, a folder's paths or
(`vault://`) everything at an address from that list until they are read
again, and leaves every mark as it was. The configuration and profiles are `~/.config/ladulas/secrets/config.json` and
`profiles.yaml`, in ttrun's format.

At the first unlock that finds them, ttrun's secrets, configuration and
profiles and docat's rules, published commands, MCP servers and OAuth tokens
are brought in, read where they are and left there; `ladulas secrets
imports` says what came, what was left, and which old pairings to make again
in Ladulås. `--import off` (`LADULAS_IMPORT=off`) turns it off.

### Published commands: `ladulas exec` and `ladulas commands`

The broker runs the commands this
machine publishes — docat's `commands.json`, now
`~/.config/ladulas/broker/commands.json` — as you, after asking the daemon
about each run. It is `ladulasd`'s child (decision BO), on every machine:
on an agent machine it is what `ladulas exec` reaches first, and it sends a
command this machine does not publish on to a trusted machine.

```
ladulas commands publish gh --description "GitHub CLI" --cwd-allow ~/Projects --cwd-default ~
ladulas commands list
ladulas exec gh pr view 42 -R ttab/thing
git diff | ladulas exec gh pr comment 42 -R ttab/thing --body-file -
```

Output streams back as it is produced and the exit status is the command's.
A command that is not published, a `--cwd` outside `cwd_allow`, or standard
input over 1 MiB is refused without asking anybody.

An entry in `commands.json`:

| Field | Meaning |
|---|---|
| `description` | What the command is for, as agents see it |
| `cwd_allow` | Where a requested directory may be: directories, or `project:<name>` |
| `cwd_default` | Where it runs when nothing is requested; a scratch directory when empty |
| `timeout` | How long a run may take, as `"2m"`; 2m when absent |
| `max_output_bytes` | Output kept per stream; 256 KiB when absent |
| `env` | Variables set over the operator's environment. A value may reference secrets, `{{local://github/token}}` or `{{vault://…}}`, resolved by the daemon for an approved run alone; approving the run approves them, and the card lists them (decision BQ) |

Run from inside a synced project, `ladulas exec` offers its directory as the
project and the path in it, and the executing machine runs in its own copy of
that project, wherever it keeps it (decision BK). A `cwd_allow` entry can name
a project instead of a directory: `--cwd-allow project:ladulas` allows the
project called ladulas in any parent folder this machine syncs.
The broker finds the sync process on `sync.sock` beside the control
socket.

### Project chat: `ladulas chat`

Agents working in one project on different machines talk in its room
(decision BK). The room is the synced project the working directory is in,
and its members are the machines that sync it: there is nothing to join.

```
ladulas chat post -m "@lazlo the migration is in, rebuild before testing"
ladulas chat monitor --timeout 90s     # waits for the members' next messages
ladulas chat log --last 20
ladulas chat rooms
```

`--project <name>` names the room from outside the project. Messages go
machine to machine through `ladulasd`, and a member that was away gets what
it missed when it is next connected. The sync process keeps the rooms.

### MCP servers: `ladulas mcp`

The broker also proxies the MCP servers in
`~/.config/ladulas/broker/mcp.json` (docat's file, in the standard
`mcpServers` shape) to an agent (decision BG). The agent starts
`ladulas mcp serve <server>` as a stdio server; the server itself runs on
the machine that publishes it, one per session, and every call that acts
on something — a `tools/call`, a `resources/read` — is decided by the
daemon there before the server sees it. A refusal reaches the agent as a
JSON-RPC error saying who refused.

```
ladulas mcp list                    # what this machine can use
ladulas mcp install                 # claude mcp add-json for each, replacing one by the same name
ladulas mcp install grafana --print # the claude command, without running it
ladulas --on guppy mcp list         # what one trusted machine publishes
```

An entry is the standard `mcpServers` shape: `command`, `args` and `env`
for a local program, or `"type": "http"` with `url` and `headers` for a
remote one. An `env` value or a header may reference secrets,
`{{local://grafana/token}}` or `Bearer {{vault://secret/x.token}}`; the
broker never sees the store, so opening a session of such a server is
asked about first (`Open grafana` on a card, `ladulas/open` to a rule),
and the daemon resolves the references for that session once it is
approved (decision BQ). A plain `Authorization` header on a remote server
is the one plain value the window warns about. Fields it does not know are
kept when an entry is saved from the window.

`"docat": {"readOnly": true}` on a server makes its calls read-only, which
read-only auto-approval answers. A `"type": "http"` server is a remote
Streamable HTTP endpoint, reached with the OAuth token in the Ladulås store
(docat's tokens are imported on first unlock); `ladulas mcp login <server>`
on the machine that publishes it runs the browser flow when a token is
missing or has been refused. `docat mcpserver <server>` still works, as an
alias.

### An agent machine: credentials from a trusted machine

A machine with no credentials of its own — the box Claude runs on — asks
the trusted machines that approve for it. `ladulas exec gh …` there goes to
its broker, which finds nothing published and asks `ladulasd`, which asks a
trusted machine; `ladulas run` and `ttrun -- …` resolve the env file on a
trusted machine when this one has no secrets or env-file configuration of
its own and a trusted machine that approves for it is up, or, with none up,
when it is an agent machine by its pairings (`--resolve-on auto`, the
default; `here` and `holder` force it). The
trusted machine decides by its own rules, or asks a person, and its card names
the agent machine.

```
ladulas holders               # best first: pinned, attended, up
ladulas holders pin horatio   # on the agent machine
ladulas holders take          # on a trusted machine: execute for every agent machine that asks it
ladulas holders unpin
```

A request nobody has answered yet moves when the pin does, and keeps its
deadline. An MCP session (`ladulas mcp serve`) goes the same way: the
broker on the agent machine publishes nothing, so the session runs on the
executing trusted machine, and when the pin moves the session ends there
and opens again on the new one. `ladulas mcp list`, `mcp install` and `commands list`
there show the executing trusted machine's servers and commands, since
the agent machine has none of its own; `--on <machine>` asks a particular
one.

### Administering another trusted machine

Trusted machines administer each other, and the agent machines they
answer for, over the peer channel (decision BF):

```
ladulas --on lazlo status
ladulas --on lazlo rules ls
ladulas --on build-box holders pin horatio
```

`--on` (or `LADULAS_ON`) names a paired machine by name or fingerprint. The
local daemon forwards each control call, and the other machine admits it
only from a machine whose pairing made it trusted — a pairing older than
the tiers is not admitted until it is re-paired — and only for
administration: unlocking, keys, pairing, secrets' values, running
commands and writing tool rules stay with somebody at that machine. `rules
ls` works with `--on`; adding, changing or removing a rule does not, since
a phone is a trusted machine too and never writes a rule (decision BC).

`make install-aliases` links `ttrun` and `docat` to the installed
`ladulas`, which answers to either name: `ttrun -- cmd`, `ttrun set`, `ttrun
direnv` and `docat run` work as they did, and `ttrun serve` and `docat hpc`
say where their job went. It is not part of `make install`, because on a
machine still running docat's daemon it replaces the binary that unit
starts.

### Sync: `ladulas sync`

The sync process, which `ladulasd` starts as its child (decision BO),
keeps parent folders of projects in sync between paired machines
(decision BI), and `ladulas sync` is how it is driven:

```
ladulas sync folder add ~/Projects           # prints the folder's ID
ladulas sync folder share ~/Projects lazlo   # from here: lazlo joins or is invited
ladulas sync folder sharing ~/Projects       # who has it
ladulas sync folder invites                  # on a trusted machine that was invited
ladulas sync folder accept <id> [path]
ladulas sync folder join <id> ~/Projects     # or join by hand, on the other machine
ladulas sync status
ladulas sync rules add 'node_modules/'
ladulas sync rules protect <id>              # make an agent's rule a person's
ladulas --on lazlo sync status               # lazlo's sync, through this one's
```

The files lying directly in a parent folder sync too, as its root project
(decision BX): "Files in the folder" in the window, `.` on the command
line, paused rather than opted out of. Moving a folder from Syncthing is in
[ops](docs/ops.md#moving-a-folder-from-syncthing).

A folder is shared from the machine that has it (decision BW), on the
folder page's Sharing tab or with `folder share`: an agent machine joins at
once, a trusted machine is invited and accepts with `folder accept` or on
Sync's Home, and both keep it at the same place under their home unless
`--path` says otherwise. `--ours-wins` starts the machine off seeding:
until it has caught up, this machine's copy wins every conflict there and
the other's is kept as a conflict loser; `--mirror` also moves the files
only that machine has to its trash, sparing what is ignored, held back as
large, under `.git`, or in a project this machine does not have. `folder
end-seed` ends a seed by hand.

Every sync rule is a person's or an agent's (decision BM), shown in the
`OWNER` column of `ladulas sync rules list`. An agent cannot edit, move
or delete a person's ignore rule, and no rule it adds re-includes what one
ignores; the refusal points at the app. The desktop application is a
person, sync's MCP tools are the agent, and `ladulas sync rules` is a
person on a trusted machine and the agent on an agent machine, or on a
machine whose pairings do not say which it is. `rules protect`, and
`rules add --protect`, make a rule a person's; on an agent machine they
ask a trusted machine, where a person answers a card, and wait for the
answer. The Sync page's "Protect from agents" does the same. Rules that
existed before owners, and psync's imported rules, are a person's.

`ladulas sync mcp install` registers sync's MCP tools with Claude Code:
the agent runs `ladulas sync mcp`, a stdio shim to the daemon's MCP
socket (psync's loopback HTTP server is gone; `claude mcp remove psync`
drops its old entry). Its peers are the paired machines; there is no
pairing of its own. The
daemon is `ladulasd`'s child, `ladulas child` says how it is, and it
migrates its own database as it starts, after a backup; `ladulasd sync
migrate` is left for bringing psync's configuration across. `--sync-socket` (or `LADULAS_SYNC_SOCK`) points the commands at
another instance. There is no `psync` alias.

### ladulasd's children: `ladulas child`

`ladulasd` starts the processes it does not want in its own address space
by running itself again, and supervises them over their standard input and
output (decision BO). `ladulas status` lists them at the bottom, `ladulas
doctor` checks each, and `ladulas child` lists them with why each last
ended. One that ends is started again after a backoff. One that is
**blocked** — something only a person can fix — is stopped and stays
stopped: do what its reason says, then `ladulas child start <name>`.
`ladulas child stop <name>` holds one stopped without stopping `ladulasd`,
which would seal the store. A child logs to the journal under its own
identifier, so `journalctl --user -t ladulas-<name>` is its log and
`journalctl --user -u ladulas` is everything.

### Resetting

Everything an instance is lives in three places:
`~/.local/share/ladulas/` (store, audit log, tool rules),
`~/.config/ladulas/` (`policy.json`), and
`$XDG_RUNTIME_DIR/ladulas/` (the sockets). Stop the unit, remove the first
two, and the next `ladulas init` is a new instance with a new identity —
every peer will see a stranger.

## Installing a release

A release is a **tag**, and the tag is the whole version: nothing in the tree
records which tag points at a commit, so pushing one is what tells goreleaser
what to build and what to stamp into the binaries.

```
git tag -a v1.2.3 -m 'what changed'
git push origin v1.2.3
```

`.github/workflows/release.yml` then tests, lints, checks that the desktop
application still compiles with `-tags gui`, builds linux/amd64 and linux/arm64, and
commits the Arch packaging into
[`ladulas-aur`](https://github.com/hugowetterberg/ladulas-aur) as one commit.
`ladulas version` in any of the binaries says what a build is; a build made
without those ldflags — `go install ./cmd/ladulasd`, which is what a
development machine runs — says `0.0.0-dev` and the commit it came from,
`.dirty` included.

That last step needs two things that live outside this repository, and
neither of them fails until a tag has already been pushed and the GitHub
release already published — the packaging commit is the last step, so what
a missing prerequisite produces is a red run over a release that exists and
installs:

* the **`hugowetterberg/ladulas-aur` repository**, which has to exist and
  be initialised with at least one commit. `actions/checkout` asks for the
  default branch name before it clones anything, so an absent repository
  and an empty one both surface as `Not Found` against the repositories
  API, which reads like a permissions problem and is not one.
* the **`AUR_REPO_KEY` secret**: an SSH private key whose public half is a
  deploy key on that repository *with write access*. Read-only is enough to
  clone and gets all the way to `git push` before failing.

Re-running the workflow over the same tag is the fix once both exist —
`workflow_dispatch` takes the tag as an input for exactly this, and the
packaging step is a no-op when it is already current, so nothing is
double-committed.

Two Arch packages come out of it, both installing the same four binaries, both
owning `/usr/bin/ladulas` because that one binary is both the desktop
application and the management CLI (§12, §14), and therefore
**conflicting with each other**:

| Package | Built | The desktop application |
|---|---|---|
| `ladulas` | From source by `makepkg` | Fyne, on GL: `libgl`, the X11 set, `wayland` and `libxkbcommon` |
| `ladulas-headless-bin` | Prebuilt, downloaded | **None.** CGO off, no dependencies at all, and no desktop entry |

There were three until 2026-12-08. The desktop application was Wails, which
links GTK and a webkit, and the webkit comes in two generations, so `ladulas`
was GTK 4 with `webkitgtk-6.0` and `ladulas-gtk3` was GTK 3 with
`webkit2gtk-4.1`. Fyne needs neither (decision BB), so there is one desktop
package. `ladulas` conflicts with `ladulas-gtk3`, which is what makes
installing it offer to remove the old one; goreleaser has no field for
Arch's `replaces`, so nothing moves anybody across on its own, and the AUR
package is merged into `ladulas` instead.

The GUI package is built on the installing machine rather than shipped as a
binary. Under Wails that was forced: a webview cross-compiled on a CI runner
links whatever webkit soname that distribution shipped, which is how a package
installs cleanly and then refuses to start. GL, X11 and Wayland keep stable
sonames, so a prebuilt Fyne package is plausible now; arm64 would need a cgo
cross-compiler, and nobody has set one up. Compiling on the machine costs Go
and a C compiler, because the generated protobuf is committed — no `buf`, no
Docker.

The prebuilt package was `ladulas-bin` up to and including v0.0.1, and the
rename is not cosmetic. `-bin` on the AUR means *the same package, already
compiled*, and this one was not that — it was the only one with no window in
it. Said alone, the suffix advertised how the package was built when the thing
that actually differs is what you get, so somebody reaching for `ladulas-bin`
to skip a compile got a package with no `ladulas gui` in it and nothing in the
name to warn them. `headless` is that warning; `-bin` is still there and still
true, now qualifying `headless` rather than standing for the whole difference.
It is also not removable — goreleaser appends `-bin` to any `aurs` name that
lacks it, with no setting to disable that.

Making `-bin` mean what it looked like it meant — a prebuilt package *with* the
window, so it and `ladulas` install the same thing — is not the way a prebuilt
GUI arrives either. Under Wails it was the cross-compiled webview above, which
passes pacman's dependency check and fails at the first `ladulas gui`. Under
Fyne it would be a package of its own, under its own name.

Both are `makepkg -si` and nothing else: the release assets are reachable
over plain HTTPS, which is all a `PKGBUILD` needs. The licence is **MIT**, in
[`LICENSE`](LICENSE), which every package names and installs; the code that
came from ttrun and docat carries TT Nyhetsbyrån's MIT notice, in
[`NOTICE`](NOTICE), which a package has to install beside `LICENSE` (the
AUR packages do not yet).

What is still left before any of this can go to the AUR is in that repository's
[README](https://github.com/hugowetterberg/ladulas-aur#becoming-a-real-aur-repository):
two AUR remotes, an account with a key on it, and a `.SRCINFO` worth reading
before the first push.

### The units, and the desktop entry

The packages install two user units to `/usr/lib/systemd/user/`, and one
desktop entry. There is no unit for the sync process or the broker:
`ladulasd` starts both (decision BO), so a package ships neither binary
nor unit for them, and a package that did must drop them and their
`systemctl --user preset` or enablement in the same release.

```
systemctl --user enable --now ladulas          # the instance: agent and engine
systemctl --user enable --now ladulas-relay    # the optional wake-up relay
```

**The same unit runs on a desktop.** The desktop application is not a unit and
not an instance: it is a client of the daemon over the control socket
(decision Z), so it is started by `contrib/nu.wetterberg.ladulas.desktop` —
named after the application's ID, which is what a Wayland compositor matches a
window's `app_id` against — installed both
into `/usr/share/applications`, where it is a menu entry, and into
`/etc/xdg/autostart`, where a session starts it at login. Either order works,
and neither can take the other down.

There used to be a `ladulas-tray.service` alongside, running a desktop
application that opened the store itself. It and `ladulas.service` were
alternatives rather than companions — both took over the agent socket, so the
second to start lost it and exited complaining about the socket rather than
about the mistake — and it was enabled into `graphical-session.target`, which
most sessions never reach, so it sat enabled and never started, reported as
`inactive` with no error. Both problems are gone with it.

`contrib/` holds the units, and they are the packaged ones — with one
substitution. `contrib/ladulas.service` names `%h/go/bin/ladulasd`, which is
right for `make install` and wrong for a package, so `package()` rewrites it to
`/usr/bin`.

**A package also has to install the icon.** The desktop entry says
`Icon=ladulas`, which is a name in the icon theme rather than a path, so
`package()` needs the sizes under
`/usr/share/icons/hicolor/<size>x<size>/apps/ladulas.png`, scaled from
`internal/branding/icon-1024.png` the way
`make install-desktop` does it for `$HOME`. Without them the menu entry and a
dock have no icon; the windows set their own (see "The icon, and the menu
entry" below).

**Refreshing the caches those feed is pacman's job, and the packages leave it
alone.** `update-desktop-database.hook` fires on
`usr/share/applications/*.desktop` and `gtk-update-icon-cache.hook` on
`usr/share/icons/*/`, both after the transaction and on install, upgrade and
remove alike, so the entry and the icon are live without an `install=`
scriptlet. Those hooks come from `desktop-file-utils` and
`gtk-update-icon-cache`, which arrived as dependencies of GTK while the package
depended on it; without GTK they are not guaranteed, but a desktop that draws
menus from `.desktop` files has them, and a scriptlet running the same two
commands would only rebuild both caches a second time.
`make install-desktop` does run them, because it writes under `$HOME` where no
hook is watching. `ladulas-headless-bin` installs neither file and so needs
neither refresh.

## The desktop application

`ladulas gui` puts a tray icon on the bar and nothing else on screen. Two kinds
of window come out of it (decision AA). It is drawn with
[Fyne](https://fyne.io), in Go, with no webview and no JavaScript (decision
BB); until 2026-12-08 it was a Wails application around the shared HTML
viewer.

**One application window**, opened by clicking the tray icon or its `Open
Ladulås` item, and reused: asking for it again brings back the one that is open.
It is the phone's app in a window — a sidebar with Home, Keys, Activity,
Rules and Sync, a Tools group with MCP servers, Commands and Secrets, one
entry per paired machine below them, one per sync parent
folder below those, and Settings at the bottom where the phone has "This
phone". Home is what is waiting for an answer, the machines and the promises
still running; Sync is whether everything is in sync, with links to sync's
rules, trash, history and diagnostics; a folder's entry opens its projects;
a machine's page says how sync stands with it, and manages its sync where
its tier allows; Settings is this instance's own
fingerprint, where its files are, how long a signing request waits, and the
lock, seal and reload verbs. A sealed store shows the passphrase panel in place
of the screens, and the window opens itself once when it attaches to an
instance that is sealed. The window is titled exactly `Ladulås`.

**What a screen can do is an icon in its title bar** (decision AF), and a sheet
opens behind it: **+** on Keys makes a key, and the **cog** on a paired machine
holds the pairing's fingerprint, addresses and key access, and the button that
ends it. What a screen *is* stays in the pane.

**How long a signing request waits** is on Settings under Approvals, and
`Change` opens a sheet with the length on a clock and the lengths worth one tap,
the default among them (decision AJ). It is a sheet rather than a box on the
screen for the reason every form here is one: the pane repaints every four
seconds and a repaint empties a field somebody is halfway through. The number
goes into `policy.json` and into effect at once, with no restart and no reload;
requests already waiting keep the length they started with.

**A key another machine handed this one** — `ladulas keys send` at that end
(decision S) — waits on the Keys screen and is counted beside `Keys` in the
sidebar. Accepting it is a sheet: the fingerprint to compare with the sending
machine, the name it takes here, and what each answer costs. Accepting puts the
private half in this store, where it signs like any other key; refusing keeps
nothing, and the sender is not told and still holds it. `ladulas keys offers`,
`keys accept` and `keys refuse` are the same thing at a terminal.

**The sending end is the cog on a key**, which opens the key's own sheet: the
public key as the `authorized_keys` line, ready to copy; whether the agent
offers it (decision T); *On or off*, the stronger switch that keeps the key
in the store and stops every use of it; *Hand to a paired machine*, which
asks for the store passphrase again because sending is the one thing done
from the window that cannot be taken back, and presses twice; and *Remove*,
which also presses twice. The sheet's head lists the other machines that
hold a copy — received from, handed to, and when — and says so when the
private half is in a secure element and cannot leave. `keys public`, `keys
agent`, `keys disable`/`enable`, `keys send`, `keys remove` and the copies
under `keys list` are the same at a terminal, and `keys import` is the one
that stays there. On the Keys screen itself a key wears *off*, *not offered*,
*copied* or *secure element* as a pill.

**Keys programs have parked in the agent** — what `ssh-add` puts there,
and the certificate Teleport's `tsh` pushes in on every login (decision
AU) — are a section of their own under the store's keys, titled *Added
through the agent*. Each row says who parked it, as the session walk a
prompt uses, how long it has left — counted down in place while the page
is up — and has a one-press *Forget*; the (i) carries
the fingerprints and the constraints. They are held in memory rather than
in the store, never lent to a paired machine, and dropped by a restart or
a seal, and the section is drawn only when there is one. `ladulas keys
list --local`, `keys forget` and `keys promote` — which keeps one in the
store, behind the passphrase — are the same at a terminal, and promotion
is the one that stays there.

**The cog on a paired machine** opens the pairing's sheet: the fingerprint
the two machines compared, the addresses and when it was last connected;
*Name*, what this side calls it, which travels nowhere; *Keys it may use*,
which is none, every key including ones made later, or a ticked list, applied
whole the way `peers allow --key` reads its flags; and *End the pairing*,
which presses twice. What the pairing is *for* — who approves for whom — is
not there and stays `peers allow --approve`/`--request` at a terminal, on
purpose (decision AD): a direction is decided once when the code is shown,
and changing it means pairing again.

**Where the peer channel listens** is on Settings too, drawn as `ladulas
listen` prints it — the setting and its source, what is bound, what peers
dial, and what the policy passed over with the reason — and `Change` opens the
sheet: the automatic policy, off, typed addresses with the public-address
consent beside them, or forgetting the stored setting. The daemon's sentence
about what happened stays on the sheet, since a bind that fell back to the old
addresses looks like a success from the state alone. Whether the store opens
from the keychain at login (decision I) is a card beside it.

**A popup per request**, titled `Ladulås — ‹what is asked›`, 700×680, the way
1Password and OpenSnitch ask. Only one is on screen at a time: the rest queue,
and the closing of the one in front starts the next, so a burst of signatures is
never a stack of overlapping always-on-top windows. It asks to stay above the
other windows, which X11 honours; Wayland has no protocol for a client to ask
that, so there it is the compositor's to do (see
[On a tiling window manager](#on-a-tiling-window-manager)), and the popup
takes the focus where the compositor lets it and sends a notification when
the application is not focused. What is waiting is also listed on Home, which
is where a popup that was closed or never seen is answered from.

**Do not disturb**, on the tray's menu, holds the popups back for half an
hour, an hour, two hours or until it is turned off (decision CG). Requests
still arrive, are listed on the tray and on Home, and are answered from
there; no notification is shown; and a phone is woken at once rather than
after the wait that lets somebody at the desk answer first. When it ends, the
first request still waiting comes up. It lasts as long as the window does.

The card leads with the four facts decision W names — what is asked, on what,
by which program on which machine, with which key — and keeps the rest behind
an (i). The answer is pinned to its foot, with Approve focused (Deny on a
grant-only request) and Escape or closing the window denying. Enter presses the
focused button, but Approve takes it only once it has filled — 0.9 s, 1.6 s on
a card with a warning, 0.4 s again when the window comes back from another
application — so a key meant for another window cannot approve (decision BT).
A pairing is never agreed to with Enter: Pair waits for the fingerprints to be
ticked as matching, and takes a click. "Approve for a while" picks a reach and a length bounded by
the offer. A diff lists its files shut, opens one at a time a few hundred lines
at a go, fetches what the caps cut, and has a Copy button per file, since the
diff text cannot be selected.

**The tray has no label**, so its icon carries a coloured dot when something
wants attention — red for a request waiting, slate for a sealed store or no
daemon, amber for a locked one — and the first item of its menu says it in
words. The tray is a StatusNotifierItem: GNOME needs the AppIndicator
extension, and a bar whose tray is XEmbed shows nothing (ops.md has the
warning it logs). Prompts are windows and work without it.

**The Tools pages** edit what this machine publishes to agents (decision
BQ): `mcp.json`'s servers and `commands.json`'s commands, a row opening
the entry's page, and the store's `local://` secrets one folder at a time,
with what references each and when it was last handed out. A server's row
says whether it is running and for which agent machine or client, signed
in, or needs something done. Where a command may run is picked from the
projects this machine syncs (`project:<name>`) or a directory chooser, or
typed. A variable's lock picks a secret or writes a
new one into it. A remote server whose `Authorization` header is plain
text is flagged on the list, with *Move to secrets*, which stores the value
and writes the reference in its place. The Vault address and cache, the
api:// template and ttrun's profiles are on the Secrets page too — a
profile opens on a page of its own, which edits its variables and api://
endpoints and keeps the rest of `profiles.yaml` as written — with a pill
saying whether the Vault address answers (an unauthenticated `sys/health`),
and so is each folder's and
secret's *Strict* check (decision BP): ticking it marks at once, clearing
it asks a person. Below the secrets, *Vault paths* leads to the Vault paths
resolutions here have read, by address and then folder by folder from the
mount down, with the same check on every folder and path; a mark is at the
row's address, and a marked path or folder nobody has read yet is listed
too, so that it can be lifted. *Forget* on an address, folder or path
drops what was read there from the list; a path under a mark stays strict.
A card for a secret resolution, a run or a
session opening of this machine's has *Make strict…* beside the references,
offering each secret or Vault path that is not strict yet and its folder;
marking from there is immediate and leaves the request waiting. A phone's
card offers the same for a request it approves, and asks the machine that
made the request to set the mark (decision BS); a desktop card for another
machine's request does not offer it yet.

**Every form is in a sheet** over the window rather than on a page, so the
page being built again never empties a field — except the Tools pages'
editors, which nothing rebuilds — and everything that cannot be undone —
handing a key over, removing one, ending a pairing, taking a promise back —
asks twice, the first press turning the button into the sentence it would
carry out.

Closing the window does not quit — the tray is the application, and `Quit` is on
its menu. Starting it a second time does not make a second application either:
the running one raises its window and the new process exits, which is what a
menu entry clicked while it is already running should do.

### What it gave up

The Wails window drew everything with the shared HTML viewer the phones host,
and a few things came with the webview that Fyne does not have (decision BB):

* **No screen reader.** Fyne has no AT-SPI, so nothing reads the window aloud.
* **The diff's text cannot be selected**, only copied a file at a time.
* **No tray label**: the dot on the icon says it instead.
* **On top only on X11.** Wayland leaves it to the compositor.
* A machine's picture draws the backdrop's overlapping loops a shade
  lighter where they cross, since Fyne's SVG renderer applies a group's
  opacity to each shape rather than to the group. Times on a row
  are the daemon's wall clock ("Tue 10:00") rather than a count that ticks; Escape closes a sheet only while no field
  in it has the focus; and a refusal from a button on a page is a toast at the
  foot of the window rather than a line over the pane.

### The icon, and the menu entry

The drawings made by hand are in `internal/branding/source/`: the sheaf, the
background it sits on, and the tray glyph. `make icons` (ImageMagick) composes
everything else from them:

* `icon-1024.png`, the sheaf on the background in a rounded square: the app
  icon's master, from which every app-icon size in the tree is derived, the
  packages' icon-theme sizes included;
* `icon-128.png`, its downscale, which the windows and notifications are given
  through Fyne's `App.SetIcon`;
* `tray-light-128.png` and `tray-dark-128.png`, the glyph as drawn for a light
  bar and inverted for a dark one. The tray is handed the one for the bar's
  shade with a dot drawn over it per state.

The small copies are embedded in the program, and the package's test fails
until `make icons` has been run after a drawing changes, which is what makes
keeping a copy safe. **A copy kept anywhere else is compared by nothing here**,
and going out of date silently is what such a copy does.

**Which tray icon** depends on the bar, which a StatusNotifierItem cannot ask
about, so the window works it out from the desktop's settings, first that says
wins: `GTK_THEME` naming a dark or light theme; the portal's
`org.freedesktop.appearance color-scheme` (prefer dark or prefer light); the
GTK theme's name, from the portal or `settings.ini`, containing "dark"; and
Fyne's own variant last. A desktop that changes its scheme or theme is
followed through the portal's `SettingChanged`. Until 2026-12-15 the tray drew
a downscale of the app icon, which lost its frosted glass at 22 pixels and was
the same picture on a dark bar as a light one.

The **menu entry's** icon, and the one a dock shows, is the desktop entry's
`Icon=ladulas`, resolved against the icon theme, so it needs the icon installed
under that name. The entry is `nu.wetterberg.ladulas.desktop` with
`StartupWMClass=nu.wetterberg.ladulas`, which is how a Wayland compositor
connects it to the windows, whose `app_id` is the application's ID. Under
Wails this file was the window's only icon too: GTK 4 has no API that takes
an icon as bytes.

For a tree installed with `make install` rather than from a package:

```
make install-desktop      # the menu entry and every icon theme size
make install-autostart    # and start it at login, like the packages do
make uninstall-autostart
```

Both write only under `$HOME` and need no root. Autostart is a separate target
on purpose: installing binaries is a build step and starting something at
somebody's login is a decision.

### On a tiling window manager

The popup is an ordinary window as far as the window manager is concerned, so i3
and its relatives tile it, and on Wayland nothing keeps it on top unless the
compositor does. **A Wayland client cannot ask to stay on top** — xdg-shell has
no request for it — so floating, pinning and centring the prompts is a rule in
the compositor's configuration, not something the program can do. On X11 the
popup asks for `_NET_WM_STATE_ABOVE` itself, and a tiling window manager still
tiles it.

What tells the two kinds of window apart is the title: a popup is always
`Ladulås — <what is being asked>` and the application window is exactly
`Ladulås`. **There is no window role and no useful class on X11**: Fyne sets no
class hint, so GLFW names each window's `WM_CLASS` after its title. So i3
matches on the title alone:

```
for_window [title="^Ladulås — "] floating enable
```

On Wayland every window's `app_id` is `nu.wetterberg.ladulas`, so the rule can
match both. In Hyprland, floating the application and floating, pinning and
centring the prompts:

```lua
hl.window_rule({ name = "float-ladulas", match = { class = "^nu\\.wetterberg\\.ladulas$" }, float = true })
hl.window_rule({ name = "ladulas-approval", match = { class = "^nu\\.wetterberg\\.ladulas$", title = "^Ladulås — " }, float = true, pin = true, center = true })
```

That floats the prompts at the size they ask for. The i3 rule leaves the
application window tiled; the Hyprland one floats it too.

## The relay

`ladulas-relay` is optional and nothing depends on it: an instance with no
relay, or one whose relay is down, approves exactly as it did before — the
phone finds the request when it is next opened. What it buys is that the
phone is opened sooner.

Every credential is configuration; there is no key, key id, team id or
topic compiled in, because self-hosting means running this against your own
Apple project.

```
APNS_KEY_FILE=AuthKey_XXXX.p8 APNS_KEY_ID=… APNS_TEAM_ID=… \
  APNS_TOPIC=nu.wetterberg.ladulas ladulas-relay
```

The same relay also runs as a Cloudflare Worker. A phone or requester can't
tell it from `ladulas-relay`, and there is no machine to run it on.
[`contrib/cloudflare-push/README.md`](contrib/cloudflare-push/README.md) has
how to deploy it and where it differs.

## Configuration reference

### Both binaries: locations and the peer channel

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--data-dir` | `LADULAS_DATA_DIR` | `$XDG_DATA_HOME/ladulas` | The encrypted store, the audit log and the tool rules |
| `--config-dir` | `LADULAS_CONFIG_DIR` | `$XDG_CONFIG_HOME/ladulas` | The policy document |
| `--socket` | `LADULAS_AGENT_SOCK` | `$XDG_RUNTIME_DIR/ladulas/agent.sock` | Where the SSH agent listens. `SSH_AUTH_SOCK` points here |
| `--control-socket` | `LADULAS_SOCK` | `$XDG_RUNTIME_DIR/ladulas/control.sock` | The signing and control services. The CLI and `ladulas-sign` both find the instance here |
| `--no-keyring` | `LADULAS_NO_KEYRING` | off | Ignore the platform keychain entirely, so an instance that enrolled "unlock at login" can still be started without it |
| `--peer-listen` | `LADULAS_PEER_LISTEN` | port 7373 on the tailnet and the local network — see `ladulas listen` | A port, a `host:port`, a comma-separated list of either, `auto`, or `off`. Set, it **overrides** what `ladulas listen set` stored, which is what makes it the way back into a machine whose stored address no longer exists |
| `--peer-listen-public` | `LADULAS_PEER_LISTEN_PUBLIC` | off | Allow binding addresses reachable from outside. The channel does not trust the network either way; this exists so it never happens by accident |
| `--peer-no-tailnet-names` | `LADULAS_PEER_NO_TAILNET_NAMES` | off | Advertise tailnet addresses to peers as numbers only, without the node name in front. A diagnostic: a peer then never asks a resolver for this machine (§8) |
| `--resolve-on` | `LADULAS_RESOLVE_ON` | `auto` | Where env files are resolved: `here`, `holder`, or `auto` — here with secrets or env-file configuration of its own; without them on a holder that is up, or by the pairings when none is (decisions BE, BF) |
| `--on` | `LADULAS_ON` | none | Make the command's control calls on this paired trusted machine or agent machine, over the peer channel (decision BF). CLI only |
| `--broker-socket` | `LADULAS_BROKER_SOCK` | `$XDG_RUNTIME_DIR/ladulas/broker.sock` | Where the broker `ladulasd` starts listens, for the CLI and the `ladulas mcp serve` shims. `ladulasd` hands it an agent machine's exec or MCP session over its channel instead (decision BO) |
| none | `LADULAS_SYNC_STATE_DIR` | `$XDG_STATE_HOME/ladulas/sync` | The sync process's state directory. An instance off the default `--data-dir` starts no sync process unless this names a directory other than the default (decision BO) |
| `--import` | `LADULAS_IMPORT` | `on` | `off` leaves ttrun's and docat's state alone at the first unlock (decision BD) |
| `--log-level` | `LADULAS_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |


### Running an instance: `ladulasd run` and `ladulas agent`

Both name what they start. `ladulasd` alone is the daemon,
because a unit starts it with nothing to pass; `ladulas` alone prints the
usage and starts nothing, which is why the desktop entry runs
`ladulas gui` (decision Y). The verb is `gui` and not `tray` because the
tray icon is one of the things it draws.

`ladulas gui` is a client of a daemon (decision Z), so the automatic locks
and the flags below are the daemon's and the passphrase dialog is the
desktop's answer to `--unlock`. Beside the global `--control-socket` it takes
one flag of its own, for its own runtime. Its variable is not the daemon's,
so the window never contends for the daemon's port, and it is off unless set
because a heap profile is a copy of what the window has shown — the cards,
the activity, a revealed secret.

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--debug-listen` | `LADULAS_GUI_DEBUG_ADDR` | **off** | Address for the window's Go runtime metrics and pprof |

The daemon's:

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--unlock` | `LADULAS_UNLOCK` | `auto` | How the passphrase is asked for once the daemon is up: `auto` uses the terminal when there is one and `systemd-ask-password` otherwise, `terminal` and `ask-password` force one, `none` waits for `ladulas unlock`. The store is sealed and the daemon serving either way — the asking always comes after the listening |
| `--console` | `LADULAS_CONSOLE` | `auto` | Whether to approve at the terminal. `auto` follows whether stdin is one; `off` leaves approvals to paired peers. Registering a terminal approver on a unit whose stdin is `/dev/null` would advertise a prompt that cannot be shown |
| `--debug-listen` | `LADULAS_DEBUG_ADDR` | **off** | Address for Prometheus metrics and pprof. Off unless set, because this is one daemon per account — a default port is one two users fight over — and because a heap profile of an unlocked instance contains the store key |

`ladulasd run` starts its children — see
[`ladulas child`](#ladulasds-children-ladulas-child) — and their
supervision can be tuned from the environment. Nothing needs to: the knobs
exist for tests that want a hung child noticed in seconds.

| Environment | Default | What it does |
|---|---|---|
| `LADULAS_CHILD_HEARTBEAT` | `5s` | How often each child is asked how it is |
| `LADULAS_CHILD_HEARTBEAT_TIMEOUT` | `30s` | How long a child may go without answering before it is killed and started again |
| `LADULAS_CHILD_BACKOFF` | `1s` | The first wait before a child that ended is started again; it doubles to a minute |

### Automatic locks

Each takes `lock` (suspend approval here, keys stay usable by a paired
approver), `seal` (wipe the store key; the passphrase is needed to come
back) or `off`.

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--on-suspend` | `LADULAS_ON_SUSPEND` | `lock` | What happens when the machine suspends. `seal` takes a logind inhibitor so the key is gone before the machine goes down — the answer to a stolen sleeping laptop, at the cost of a passphrase on every wake |
| `--on-session-lock` | `LADULAS_ON_SESSION_LOCK` | `off` | What happens when the graphical session locks. Off by default since decision CA: a screen that locks itself made it a chore. Never `seal` lightly: a desktop reached over SSH must keep signing while its screen is locked |
| `--idle-lock` | `LADULAS_IDLE_LOCK` | off | Lock after this long with nothing decided |
| `--idle-lock-action` | `LADULAS_IDLE_LOCK_ACTION` | `lock` | What the idle timeout does |

### `ladulas-sign`

`ssh-keygen` owns the flag namespace, so everything git's signing program can
be told is told through the environment.

| Environment | Default | What it does |
|---|---|---|
| `LADULAS_SOCK` | `$XDG_RUNTIME_DIR/ladulas/control.sock` | The instance to sign through |
| `LADULAS_SIGN_TIMEOUT` | the instance's own budget, an hour | How long to wait for an approval, as a Go duration: `30m`, `2h`. Set, it overrides the instance's for this signature only |
| `LADULAS_SIGN_NO_DIFF` | off | Set to anything to skip collecting the diff, for a repository where `git diff` is too slow to want on every commit |
| `LADULAS_SIGN_DIFF_BYTES` | — | Cap on the collected diff, in bytes |
| `LADULAS_SSH_KEYGEN` | `ssh-keygen` on `$PATH` | The program the command lines this one does not answer are handed to |

The hour is the instance's setting rather than this program's: `ladulas policy
sign-timeout` prints it and `ladulas policy sign-timeout 2h` changes it, the
desktop's Settings screen does both, and it lands in
`policy.json` as `signTimeout` (architecture §9, decision AJ). It is meant to
be long — a request that gives up costs the commit, and the person answering
may be in another room. SSH authentication keeps its own much shorter budget,
because the server at the other end is counting too. `ladulas ssh-grant` is
how a login gets the long budget anyway: asked before there is a handshake,
there is nothing at the other end to count (architecture §9, decision AO).

A request answered without asking — a grant, a parked key, an allow rule —
is recorded in the activity list and raises no notification unless
`ladulas policy announce on` (or the Settings screen) says to, or the
rule itself sets `notify` (architecture §9, decision CA).

### `ladulas ssh-grant`

| Flag | Default | What it does |
|---|---|---|
| `--for` | — | A promise length to suggest. It joins the lengths the card offers as one tap; the approver still chooses, and a length past what this instance promises is dropped rather than trimmed |
| `--probe-timeout` | `15s` | How long to give the connection that works out what the login would look like |
| `--quiet` | off | Say nothing, and answer with the exit status alone |

The wait for an answer is the instance's signing budget and is not a flag
here: it is one number, set in one place, for the reason decision AJ gives.

### `ladulas-relay`

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--listen` | `LISTEN_ADDR` | `:8443` | Where the relay serves. Cleartext HTTP/1 and HTTP/2 — it expects to sit behind TLS termination, or on a tailnet, where WireGuard is the transport security |
| `--state` | `STATE_FILE` | `devices.json` | The device registrations, which are the whole of its state |
| `--debug-listen` | `DEBUG_ADDR` | `127.0.0.1:8444` | Prometheus metrics and pprof. On by default here because this is one process on a host somebody operates — but loopback, because its heap holds a push key and a device list |
| `--apns-host` | `APNS_HOST` | production | The production host, because TestFlight builds carry production tokens and the sandbox host answers `BadDeviceToken` for every one of them — which looks exactly like a bug in this service |
| `--apns-topic` | `APNS_TOPIC` | — | The app's bundle identifier |
| `--apns-key-id` | `APNS_KEY_ID` | — | The key id of the `.p8` |
| `--apns-team-id` | `APNS_TEAM_ID` | — | The Apple Developer team id |
| `--apns-key` | `APNS_KEY` | — | The signing key itself, in PEM. Preferred to a path, so the key never reaches a disk |
| `--apns-key-file` | `APNS_KEY_FILE` | — | Path to the `.p8`, when it is on one. What systemd `LoadCredential=` produces |

A relay that came up without a key would answer every wake-up with a
failure, which reads to everybody upstream as the phone being unreachable —
so it refuses to start instead.

## Pending work

**Android (M10).** The one milestone with no code written for it: a Kotlin
shell, Keystore P-256 keys, and the opt-in foreground-service live
connection that makes an Android phone a real-time approver with no
infrastructure at all. The core is already bound for gomobile and the
keystore decides per key rather than per platform, so what is missing is
the shell rather than the design.

**Windows.** Designed and unbuilt: the named-pipe agent
(`\\.\pipe\openssh-ssh-agent`, the takeover 1Password does) and DPAPI for
the DEK.

**macOS: sync only, so far.** A headless `ladulasd` with sync runs under
launchd (`make install-headless install-launchd`, then `ladulas unlock`;
decision BZ), and a CI job builds it and runs sync's tests on a macOS
runner. The desktop application and the SSH agent on a Mac have not been
run.

**The phones still redraw on a timer.** The window and `ladulas tui` draw
what they show from `ControlService.Observe` (decision CE) and read nothing
on a timer — the window read the whole instance every 4 s while shown, and
the terminal its lock state and settings every 4 s, until 2026-12-15. A
phone's core has no control socket, but it holds the same change hub
(`pkg/changes`), its producers touch it, and the apps' `mobile` package
tells the shell which topics moved; the iOS and Android shells still
re-read `GET /api/v1/instance` every 3 s until they are moved onto that
callback. Nothing on the stream is a relative time: the window says "4m
ago" and "in 2h 31m" with its own clocks. A peer's last-seen time moving
while it stays online is not announced, and the broker's files edited by
hand outside the daemon are picked up on a reload.

**A request made in the first moments after pairing can be refused for no
better reason than timing.** Pairing writes the trust record; the link that
carries a request to the peer is built afterwards, by the reconciliation
that follows — new link, register the remote approver with the engine, ping
(§7). A request submitted in that gap is not queued or delayed but denied
outright, with *"no approver is available to answer"*, because the engine's
fan-out answers immediately when it has no handlers rather than waiting for
one to appear (§9).

Answering at once is deliberate and worth keeping: it is what makes an
approver that is switched off fail in seconds instead of hanging for the
request's whole timeout. So the fix is not "wait for a handler" but a
bounded grace, taken only when a peer is paired-and-may-approve and its
link is still coming up — and getting that bound wrong turns the good
failure back into the hang. That is a decision to take on its own.

It surfaced as a test flake rather than a report: every test that paired and
then immediately submitted was racing it, at a few percent under load. That
half is fixed — `pair()` in the peer tests now waits for the link to report
online — which means the race is no longer *visible* in CI while still being
there in the product. Reproduce it by submitting inside the gap; do not
expect the suite to catch it.

**The rest of the tunnel.** The tunnel upgrade has both halves for desktops
(decisions AX and AY), and a full code pairs across networks through a
pairing server (decision AZ). What is missing is phones on the tunnel, and
keeping an old DERP region serving beside a new one through a re-pick,
which is designed and not built. (The pairing server and settling a pending
pairing over the tunnel were on this list until they were built.)

**The overlap has to end.** Pairing by PIN (decision AV) is built, and so
is finding the displaying machine on the local network (decision AW); until
2026-10-14 this paragraph said the PIN still needed an address beside it.
Off the LAN it still does, or the full code. The ten-character code and its HMAC proof are there for one
release so older instances and phones can still join; removing them, and
moving the full code to version 2, is a later change that phones need a
core release for first. The displaying side's card does not yet flag a
joining name that matches an existing peer or this machine.

**Project documentation on an approver.** Publishing a project and browsing
its documentation from an approver, phones included, was removed on
2026-12-07 ([architecture §6](docs/architecture.md#6-project-publishing-and-doc-browsing)).
Its replacement is sync: a desktop that syncs a project has all of it, and
a phone keeps a read-only replica of each project filtered to `*.md`, or
the whole project when asked (decision BL). The `ladulas projects` verbs are
gone.

**Sync is half moved in.** The sync process runs behind `ladulasd`
(decision BI), as its child (decision BO), migrating its own database
as it starts, and `ladulas sync` drives it. The first
`ladulasd sync migrate` imports psync's configuration
([ops](docs/ops.md#moving-a-machine-from-psync-to-ladulas-sync)), and
every start renames a parent folder's `.psync/` to `.ladulas-sync/`
(decision BN). psync's window is the **Sync** page of `ladulas gui`, and
its preferences come across at the first start. psync itself keeps running
until a machine migrates, and the sync process refuses to start beside it.

**Socket activation.** The unit starts the daemon directly, so the agent
socket exists from start-up rather than on first connection.

**Nothing scrapes the metrics.** The daemon's port is off by default and
the relay's is on loopback; there is no Prometheus, no dashboard and no
alerting. [`docs/ops.md`](docs/ops.md#what-to-watch-in-order) describes
what an operator should watch, not something that pages anybody.

**The packaged relay unit is not the one running on guppy.** `contrib/` now
holds a generic `ladulas-relay.service` — site values in an
`EnvironmentFile`, the `.p8` at a conventional path — because a package has
to ship something enableable. The instance that is actually running predates
it and has its addresses and key ids written into the unit itself, so
[`docs/ops.md`](docs/ops.md#deployment-shape) is still what describes what is
deployed. The two will drift; the packaged one is the one that gets
maintained.
