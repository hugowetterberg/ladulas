# Ladulås wake-up relay on Cloudflare Workers

This Worker serves the same `RelayService` that `ladulas-relay` serves
(`proto/ladulas/v1/wakeup.proto`). A phone announces this Worker's URL just as
it would announce the Go relay's, and a requester cannot tell the two apart.
It exists so that the relay can run with no machine to look after
([decision BU](../../docs/architecture.md#11-wake-ups-and-push-all-optional)).
The Go relay stays the reference implementation, and it is still the way to
self-host on your own box.

It holds the same three things about a device that the Go relay holds, and
keeps them in D1:

* the opaque instance id;
* the platform token;
* the public half of the key that first claimed the id.

It also keeps the throttle and the APNs provider token in D1, because a
Worker's memory is not shared between the isolates it runs in.

It sends APNs only. FCM is refused with `Unimplemented`, as it is by the Go
relay.

## Where it differs from `ladulas-relay`

Everything a caller can observe is the same: the checks, their order, the
codes and the outcomes. `src/relay.ts` mirrors `pkg/relay/relay.go`, and the
reasoning lives there. These are the differences:

* **Key types:** it verifies `ssh-ed25519` and `ecdsa-sha2-nistp256`, the
  two a Ladulås identity can be. It refuses any other key type.
  `x/crypto/ssh` would accept any type it can parse.
* **Metrics:** there are none. Each call and push is logged as a JSON line,
  which Workers Logs keeps.
* **Missing APNs configuration:** the Go relay refuses to start. This Worker
  has no start step, so it answers 503 to every call until it is configured.
* **Local development:** APNs only accepts HTTP/2. A deployed Worker reaches
  Apple through Cloudflare's network, which speaks HTTP/2. Local `workerd`
  under `wrangler dev` cannot, so a push from `wrangler dev` to Apple fails
  with "Network connection lost". Point `APNS_HOST` at a fake APNs to try it
  locally. The first real push is the test against Apple.

## Deploying

Run these from this directory. A first deploy of your own needs these steps
once:

```
npm install
npx wrangler d1 create ladulas-push       # put the printed id in wrangler.jsonc
npx wrangler secret put APNS_KEY          # paste the .p8, PEM and all
npx wrangler secret put APNS_KEY_ID
npx wrangler secret put APNS_TEAM_ID
npm run deploy                            # applies migrations/, then deploys
```

For `ladulas-push.wetterberg.nu`, the database already exists with
`0001_relay.sql` applied, and `wrangler.jsonc` names it. The other steps
still apply.

`wrangler.jsonc` sets these:

* the custom domain, `ladulas-push.wetterberg.nu`;
* `APNS_TOPIC`, the app's bundle identifier;
* `APNS_HOST`, which is production. TestFlight and App Store tokens live
  there, and the sandbox host answers `BadDeviceToken` for them.

Change these for a different Apple project or domain.

To move registrations off a running Go relay, you don't need to copy
anything. A device registers again when its token changes, and whenever it
launches and finds itself unregistered.

## Developing

```
npm test           # vitest inside workerd, on a local D1
npm run check      # wrangler types, then tsc
npm run generate   # src/gen from proto/ladulas/v1/wakeup.proto, with buf
```

The tests verify calls that `pkg/identity` signed. They are in
`test/vectors.json`, which `testdata/vectors` writes:

```
go run ./contrib/cloudflare-push/testdata/vectors > contrib/cloudflare-push/test/vectors.json
```

Run that from the repository root, and again whenever the relay call or its
signing changes. It lives under `testdata/` so that `go test ./...` and the
linter leave it alone.
