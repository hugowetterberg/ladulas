// A Ladulås wake-up relay on Cloudflare Workers. It serves the RelayService
// that `ladulas-relay` serves (proto/ladulas/v1/wakeup.proto), so a phone
// announces this Worker's URL exactly as it would announce that one.

import { createConnectRouter } from "@connectrpc/connect";
import {
  universalServerRequestFromFetch,
  universalServerResponseToFetch,
} from "@connectrpc/connect/protocol";

import { APNs, production } from "./apns.js";
import { PushPlatform, RelayService } from "./gen/ladulas/v1/wakeup_pb.js";
import { relayService, type Pusher } from "./relay.js";
import { Store } from "./store.js";

export interface Bindings {
  DB: D1Database;
  /** The .p8 from Apple, PEM. A secret: `wrangler secret put APNS_KEY`. */
  APNS_KEY?: string;
  APNS_KEY_ID?: string;
  APNS_TEAM_ID?: string;
  /** The app's bundle identifier. */
  APNS_TOPIC?: string;
  /** Defaults to production, where TestFlight and App Store tokens live. */
  APNS_HOST?: string;
}

/** pkg/relay's maxCallBytes. */
const maxCallBytes = 64 << 10;

function pushers(env: Bindings, store: Store): Partial<Record<PushPlatform, Pusher>> {
  const out: Partial<Record<PushPlatform, Pusher>> = {};

  if (env.APNS_KEY && env.APNS_KEY_ID && env.APNS_TEAM_ID && env.APNS_TOPIC) {
    out[PushPlatform.APNS] = new APNs({
      host: env.APNS_HOST || production,
      topic: env.APNS_TOPIC,
      keyID: env.APNS_KEY_ID,
      teamID: env.APNS_TEAM_ID,
      keyPEM: env.APNS_KEY,
    }, store);
  }

  return out;
}

export default {
  async fetch(request: Request, env: Bindings): Promise<Response> {
    const url = new URL(request.url);

    if (request.method === "GET" && url.pathname === "/") {
      return new Response("Ladulås wake-up relay\n", {
        headers: { "content-type": "text/plain; charset=utf-8" },
      });
    }

    const store = new Store(env.DB);
    const configured = pushers(env, store);

    // The Go relay refuses to start without a push service; a Worker has no
    // start, so it refuses every call instead, and says why.
    if (Object.keys(configured).length === 0) {
      return new Response("this relay has no push service configured\n", { status: 503 });
    }

    const router = createConnectRouter({ readMaxBytes: maxCallBytes });

    router.service(RelayService, relayService({ store, pushers: configured }));

    const handler = router.handlers.find((h) => h.requestPath === url.pathname);

    if (!handler) {
      return new Response("not found\n", { status: 404 });
    }

    const response = await handler(universalServerRequestFromFetch(request, {}));

    return universalServerResponseToFetch(response);
  },
} satisfies ExportedHandler<Bindings>;
