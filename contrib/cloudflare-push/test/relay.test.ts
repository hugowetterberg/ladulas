// The relay against calls signed by pkg/identity (test/vectors.json, written
// by testdata/vectors), on the real D1 the Workers runtime gives a test.

import { env } from "cloudflare:workers";
import { create } from "@bufbuild/protobuf";
import { timestampMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { beforeEach, describe, expect, it } from "vitest";

import { UnregisteredError } from "../src/apns.js";
import {
  PushPlatform,
  RegisterRequestSchema,
  WakeOutcome,
  WakeRequestSchema,
  WakeResponseSchema,
  type WakeSubject,
} from "../src/gen/ladulas/v1/wakeup_pb.js";
import { clockSkewMs, relayService, throttle, type Pusher } from "../src/relay.js";
import { relayInput, verifySSH } from "../src/sshsig.js";
import { Store } from "../src/store.js";
import { file, issuedAt, vector } from "./vectors.js";

class FakePusher implements Pusher {
  pushed: { token: string; silent: boolean; subject: WakeSubject }[] = [];
  fail: Error | null = null;

  async push(token: string, silent: boolean, subject: WakeSubject): Promise<void> {
    if (this.fail) {
      throw this.fail;
    }

    this.pushed.push({ token, silent, subject });
  }
}

async function codeOf(p: Promise<unknown>): Promise<Code | "ok"> {
  try {
    await p;

    return "ok";
  } catch (err) {
    return ConnectError.from(err).code;
  }
}

describe("signatures", () => {
  for (const v of file.vectors) {
    it(`${v.name} ${v.valid ? "verifies" : "does not verify"}`, async () => {
      const signed = vector(v.name);
      const result = verifySSH(signed.publicKey, signed.signature, relayInput(signed.call));

      if (v.valid) {
        await expect(result).resolves.toBeDefined();
      } else {
        await expect(result).rejects.toThrow();
      }
    });
  }
});

describe("relay", () => {
  let now: number;
  let apns: FakePusher;
  let service: ReturnType<typeof relayService>;
  let store: Store;

  beforeEach(() => {
    now = issuedAt;
    apns = new FakePusher();
    store = new Store(env.DB);
    service = relayService({
      store,
      pushers: { [PushPlatform.APNS]: apns },
      now: () => now,
      log: () => {},
    });
  });

  const register = async (name: string) =>
    service.register(create(RegisterRequestSchema, { signed: vector(name) }), undefined as never);
  const wake = async (name: string) =>
    create(WakeResponseSchema,
      await service.wake(create(WakeRequestSchema, { signed: vector(name) }), undefined as never));

  it("binds an id to the key that claimed it first", async () => {
    await register("phone-register");
    await register("phone-register-new-token");

    expect((await store.device("phone-1"))?.token).toBe("token-2");
    expect(await codeOf(register("other-claims-phone"))).toBe(Code.PermissionDenied);
    expect((await store.device("phone-1"))?.token).toBe("token-2");
  });

  it("wakes, throttles, and keeps silent wakes apart", async () => {
    await register("phone-register");

    const first = await wake("desktop-wake-phone");

    expect(first.outcome).toBe(WakeOutcome.DELIVERED);
    expect(apns.pushed).toEqual([{ token: "token-1", silent: false, subject: 1 }]);

    now += 1000;

    const second = await wake("desktop-wake-phone");

    expect(second.outcome).toBe(WakeOutcome.THROTTLED);
    expect(second.retryAfter && timestampMs(second.retryAfter)).toBe(issuedAt + throttle.alertMs);

    const silent = await wake("desktop-wake-phone-silent");

    expect(silent.outcome).toBe(WakeOutcome.DELIVERED);

    now = issuedAt + throttle.alertMs;

    expect((await wake("desktop-wake-phone")).outcome).toBe(WakeOutcome.DELIVERED);
    expect((await wake("desktop-wake-phone-silent")).outcome).toBe(WakeOutcome.THROTTLED);
  });

  it("says an unknown id is unknown", async () => {
    expect((await wake("phone-wake-unknown")).outcome).toBe(WakeOutcome.UNKNOWN);
  });

  it("forgets a token the platform says is dead", async () => {
    await register("phone-register");
    apns.fail = new UnregisteredError("gone");

    expect((await wake("desktop-wake-phone")).outcome).toBe(WakeOutcome.UNREGISTERED);
    expect(await store.device("phone-1")).toBeNull();
  });

  it("answers Unavailable when the push fails otherwise", async () => {
    await register("phone-register");
    apns.fail = new Error("apns: the push service answered 500");

    expect(await codeOf(wake("desktop-wake-phone"))).toBe(Code.Unavailable);
  });

  it("refuses a call out of the clock window", async () => {
    now = issuedAt + clockSkewMs + 1;

    expect(await codeOf(register("phone-register"))).toBe(Code.Unauthenticated);

    now = issuedAt - clockSkewMs - 1;

    expect(await codeOf(register("phone-register"))).toBe(Code.Unauthenticated);
  });

  it("refuses what does not verify", async () => {
    expect(await codeOf(wake("tampered-call"))).toBe(Code.Unauthenticated);
    expect(await codeOf(register("tampered-signature-p256"))).toBe(Code.Unauthenticated);
    expect(await codeOf(wake("key-swapped"))).toBe(Code.Unauthenticated);
  });

  it("refuses a platform it does not send", async () => {
    expect(await codeOf(register("phone-register-fcm"))).toBe(Code.Unimplemented);
  });

  it("refuses the wrong operation on each call", async () => {
    expect(await codeOf(wake("phone-register"))).toBe(Code.InvalidArgument);
    expect(await codeOf(register("desktop-wake-phone"))).toBe(Code.InvalidArgument);
  });
});
