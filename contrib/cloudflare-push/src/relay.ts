// RelayService, as pkg/relay serves it: the same two calls, the same checks
// in the same order, the same codes and the same outcomes. A requester or a
// phone cannot tell this relay from `ladulas-relay`, and that is the test of
// it. pkg/relay/relay.go is the reference, and has the reasoning; what is
// written here is only where the two differ.

import { Code, ConnectError } from "@connectrpc/connect";
import type { ServiceImpl } from "@connectrpc/connect";
import { create, fromBinary } from "@bufbuild/protobuf";
import { timestampDate, timestampFromMs } from "@bufbuild/protobuf/wkt";

import {
  PushPlatform,
  RelayCallSchema,
  RelayService,
  WakeOutcome,
  WakeResponseSchema,
  WakeStyle,
  type RelayCall,
  type SignedRelayCall,
  type WakeResponse,
  type WakeSubject,
} from "./gen/ladulas/v1/wakeup_pb.js";
import { UnregisteredError } from "./apns.js";
import { fingerprint, relayInput, verifySSH } from "./sshsig.js";
import type { Store } from "./store.js";

/** identity.RelayClockSkew: the replay window. */
export const clockSkewMs = 5 * 60 * 1000;

/** relay.DefaultThrottle. */
export const throttle = { alertMs: 5_000, silentMs: 60_000 };

export interface Pusher {
  push(token: string, silent: boolean, subject: WakeSubject): Promise<void>;
}

export interface Deps {
  store: Store;
  pushers: Partial<Record<PushPlatform, Pusher>>;
  now?: () => number;
  log?: (msg: string, fields: Record<string, unknown>) => void;
}

/** The enum's names as the Go relay writes them, which is what is stored. */
const platformNames: Record<PushPlatform, string> = {
  [PushPlatform.UNSPECIFIED]: "PUSH_PLATFORM_UNSPECIFIED",
  [PushPlatform.APNS]: "PUSH_PLATFORM_APNS",
  [PushPlatform.FCM]: "PUSH_PLATFORM_FCM",
};

function platformOf(name: string): PushPlatform {
  for (const [value, n] of Object.entries(platformNames)) {
    if (n === name) {
      return Number(value) as PushPlatform;
    }
  }

  return PushPlatform.UNSPECIFIED;
}

function logLine(msg: string, fields: Record<string, unknown>): void {
  console.log(JSON.stringify({ msg, ...fields }));
}

export function relayService(deps: Deps): ServiceImpl<typeof RelayService> {
  const now = deps.now ?? Date.now;
  const log = deps.log ?? logLine;

  async function verify(signed: SignedRelayCall | undefined): Promise<{ call: RelayCall; key: Uint8Array }> {
    if (!signed) {
      throw new ConnectError("nil relay call", Code.Unauthenticated);
    }

    let key: Uint8Array;

    try {
      ({ blob: key } = await verifySSH(signed.publicKey, signed.signature, relayInput(signed.call)));
    } catch (err) {
      throw new ConnectError((err as Error).message, Code.Unauthenticated);
    }

    let call: RelayCall;

    try {
      call = fromBinary(RelayCallSchema, signed.call);
    } catch (err) {
      throw new ConnectError(`unmarshal relay call: ${(err as Error).message}`, Code.Unauthenticated);
    }

    if (call.instanceId === "") {
      throw new ConnectError("the call names no instance", Code.InvalidArgument);
    }

    const issued = call.issuedAt ? timestampDate(call.issuedAt).getTime() : 0;
    const drift = now() - issued;

    if (drift < -clockSkewMs || drift > clockSkewMs) {
      throw new ConnectError("that call was issued too far from now; check the clock", Code.Unauthenticated);
    }

    return { call, key };
  }

  function outcome(kind: WakeOutcome, retryMs?: number): WakeResponse {
    return create(WakeResponseSchema, {
      outcome: kind,
      retryAfter: retryMs === undefined ? undefined : timestampFromMs(retryMs),
    });
  }

  return {
    async register(req) {
      const { call, key } = await verify(req.signed);

      if (call.operation.case !== "register") {
        throw new ConnectError("that call is not a registration", Code.InvalidArgument);
      }

      const registration = call.operation.value;

      if (registration.deviceToken === "") {
        throw new ConnectError("the registration carries no device token", Code.InvalidArgument);
      }

      if (!deps.pushers[registration.platform]) {
        throw new ConnectError(
          `this relay does not send ${platformNames[registration.platform] ?? registration.platform} pushes`,
          Code.Unimplemented);
      }

      const claimed = await deps.store.claim({
        instanceID: call.instanceId,
        platform: platformNames[registration.platform],
        token: registration.deviceToken,
        publicKey: key,
        registeredMs: now(),
      });

      if (!claimed) {
        throw new ConnectError("that instance id belongs to another identity", Code.PermissionDenied);
      }

      log("a device registered", {
        platform: platformNames[registration.platform],
        identity: await fingerprint(key),
      });

      return {};
    },

    async wake(req) {
      const { call } = await verify(req.signed);

      if (call.operation.case !== "wake") {
        throw new ConnectError("that call is not a wake-up", Code.InvalidArgument);
      }

      const wake = call.operation.value;
      const silent = wake.style === WakeStyle.SILENT;
      const instance = call.instanceId;

      const device = await deps.store.device(instance);

      if (!device) {
        return outcome(WakeOutcome.UNKNOWN);
      }

      const retry = await deps.store.spend(
        silent ? `${instance}\0silent` : instance, now(),
        silent ? throttle.silentMs : throttle.alertMs);

      if (retry !== null) {
        log("a wake-up was throttled", {
          instance, silent, retry_after_ms: retry - now(),
        });

        return outcome(WakeOutcome.THROTTLED, retry);
      }

      const pusher = deps.pushers[platformOf(device.platform)];

      if (!pusher) {
        throw new ConnectError(`this relay no longer sends ${device.platform} pushes`, Code.Unimplemented);
      }

      try {
        await pusher.push(device.token, silent, wake.subject);
      } catch (err) {
        if (!(err instanceof UnregisteredError)) {
          log("a wake-up could not be sent", { instance, silent, error: (err as Error).message });

          throw new ConnectError((err as Error).message, Code.Unavailable);
        }

        log("a wake-up found a dead token, and the registration is forgotten", { instance });

        try {
          await deps.store.drop(instance);
        } catch (dropErr) {
          log("could not forget a dead registration", { error: (dropErr as Error).message });
        }

        return outcome(WakeOutcome.UNREGISTERED);
      }

      log("a wake-up went out", { instance, silent });

      return outcome(WakeOutcome.DELIVERED);
    },
  };
}
