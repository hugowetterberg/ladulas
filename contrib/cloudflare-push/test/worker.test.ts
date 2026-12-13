// The Worker from the outside: a Connect client in binary protobuf, which is
// how pkg/relay's Go client calls, against the deployed entry point, with
// this file answering for Apple.

import { env, exports } from "cloudflare:workers";
import { createClient, Code, ConnectError } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { RelayService, WakeOutcome } from "../src/gen/ladulas/v1/wakeup_pb.js";
import { issuedAt, vector } from "./vectors.js";

function unbase64(text: string): Uint8Array<ArrayBuffer> {
  const padded = text + "=".repeat((4 - (text.length % 4)) % 4);

  return Uint8Array.from(atob(padded), (c) => c.charCodeAt(0));
}

interface Seen {
  url: string;
  headers: Record<string, string>;
  body: string;
}

describe("the Worker", () => {
  let seen: Seen[];
  let answer: () => Response;

  beforeEach(() => {
    seen = [];
    answer = () => new Response(null, { status: 200 });

    vi.useFakeTimers({ now: issuedAt, toFake: ["Date"] });

    const real = globalThis.fetch;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const req = new Request(input, init);

      if (new URL(req.url).host !== "apns.test") {
        return real(input, init);
      }

      seen.push({
        url: req.url,
        headers: Object.fromEntries(req.headers),
        body: await req.text(),
      });

      return answer();
    });
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  const client = createClient(RelayService, createConnectTransport({
    baseUrl: "https://relay.test",
    useBinaryFormat: true,
    // connect-web asks for redirect: "error", which workerd only takes
    // behind a compatibility flag; nothing here redirects.
    fetch: (input, init) => exports.default.fetch(new Request(input, { ...init, redirect: "manual" })),
  }));

  it("registers, wakes and pushes the fixed sentence", async () => {
    await client.register({ signed: vector("phone-register") });

    const resp = await client.wake({ signed: vector("desktop-wake-phone") });

    expect(resp.outcome).toBe(WakeOutcome.DELIVERED);
    expect(seen).toHaveLength(1);

    const push = seen[0]!;

    expect(push.url).toBe("https://apns.test/3/device/token-1");
    expect(push.headers["apns-topic"]).toBe("nu.wetterberg.ladulas");
    expect(push.headers["apns-push-type"]).toBe("alert");
    expect(push.headers["apns-priority"]).toBe("10");
    expect(push.body).toBe(
      `{"aps":{"alert":{"body":"A request is awaiting your approval","title":"Ladulås"},` +
      `"category":"LADULAS_PENDING","sound":"default"}}`);

    const [header, claims, signature] = push.headers.authorization!.replace(/^bearer /, "").split(".");

    expect(JSON.parse(atob(header!))).toEqual({ alg: "ES256", kid: "KEYID12345" });
    expect(JSON.parse(atob(claims!))).toEqual({ iss: "TEAMID1234", iat: issuedAt / 1000 });

    // ES256 as JWS has it: r || s, 64 bytes, verifying under the key's
    // public half. Apple would only say InvalidProviderToken.
    const publicKey = await crypto.subtle.importKey(
      "spki", unbase64(env.TEST_APNS_PUBLIC_KEY),
      { name: "ECDSA", namedCurve: "P-256" }, false, ["verify"]);
    const sig = unbase64(signature!.replace(/-/g, "+").replace(/_/g, "/"));

    expect(sig.length).toBe(64);
    expect(await crypto.subtle.verify({ name: "ECDSA", hash: "SHA-256" }, publicKey, sig,
      new TextEncoder().encode(`${header}.${claims}`))).toBe(true);
  });

  it("reuses the provider token across pushes", async () => {
    await client.register({ signed: vector("phone-register") });
    await client.wake({ signed: vector("desktop-wake-phone") });
    await client.wake({ signed: vector("desktop-wake-phone-silent") });

    expect(seen).toHaveLength(2);
    expect(seen[1]!.headers.authorization).toBe(seen[0]!.headers.authorization);
    expect(seen[1]!.headers["apns-push-type"]).toBe("background");
    expect(seen[1]!.body).toBe(`{"aps":{"content-available":1}}`);
  });

  it("forgets a device Apple says is unregistered", async () => {
    await client.register({ signed: vector("phone-register") });

    answer = () => Response.json({ reason: "Unregistered" }, { status: 410 });

    expect((await client.wake({ signed: vector("desktop-wake-phone") })).outcome)
      .toBe(WakeOutcome.UNREGISTERED);
    expect((await client.wake({ signed: vector("desktop-wake-phone-silent") })).outcome)
      .toBe(WakeOutcome.UNKNOWN);
  });

  it("answers a bad signature with Unauthenticated", async () => {
    const err = await client.wake({ signed: vector("tampered-call") }).catch((e: unknown) => e);

    expect(ConnectError.from(err).code).toBe(Code.Unauthenticated);
  });
});
