// APNs with token authentication, the same request pkg/apns sends: an ES256
// provider token, an alert or a background push, and a payload that is one
// of two fixed sentences or nothing at all (§11).
//
// APNs speaks only HTTP/2. A deployed Worker's fetch goes out through
// Cloudflare's network, which speaks HTTP/2 to Apple; local workerd under
// `wrangler dev` does not, and a push from it fails with "Network connection
// lost". Point APNS_HOST at a fake to exercise the relay locally.

import { WakeSubject } from "./gen/ladulas/v1/wakeup_pb.js";

export const production = "https://api.push.apple.com";
export const sandbox = "https://api.sandbox.push.apple.com";

const alertTitle = "Ladulås";
const approvalBody = "A request is awaiting your approval";
const keyOfferBody = "A key is waiting for you — tap to review";
const category = "LADULAS_PENDING";

/** How long Apple keeps trying an undelivered push: a wake-up is stale fast. */
const expirySeconds = 5 * 60;

/**
 * How long a provider token is used for. Apple accepts one for an hour and
 * refuses a new one more often than every twenty minutes
 * (TooManyProviderTokenUpdates), which is why the token is kept in the
 * database rather than in one isolate's memory: every isolate a Worker runs
 * in would otherwise mint its own.
 */
export const tokenLifetimeMs = 45 * 60 * 1000;

/** What a push answers for a token Apple says is dead. */
export class UnregisteredError extends Error {}

export interface APNsConfig {
  host: string;
  topic: string;
  keyID: string;
  teamID: string;
  /** The .p8, PEM. */
  keyPEM: string;
}

/** Keeps the provider token somewhere every isolate can see it. */
export interface TokenCache {
  token(): Promise<{ token: string; mintedMs: number } | null>;
  setToken(token: string, mintedMs: number): Promise<void>;
}

export class APNs {
  private key: Promise<CryptoKey> | undefined;

  constructor(
    private readonly config: APNsConfig,
    private readonly cache: TokenCache,
    private readonly now: () => number = Date.now,
    // Called through a closure: workerd refuses a fetch whose `this` is not
    // the global scope, which a method call on this object would make it.
    private readonly fetcher: typeof fetch = (input, init) => fetch(input, init),
  ) {}

  async push(deviceToken: string, silent: boolean, subject: WakeSubject): Promise<void> {
    if (deviceToken === "") {
      throw new Error("apns: no device token");
    }

    const jwt = await this.providerToken();
    const headers: Record<string, string> = {
      authorization: `bearer ${jwt}`,
      "apns-topic": this.config.topic,
      "apns-expiration": String(Math.floor(this.now() / 1000) + expirySeconds),
      "content-type": "application/json",
      "apns-push-type": silent ? "background" : "alert",
      "apns-priority": silent ? "5" : "10",
    };

    let resp: Response;

    try {
      resp = await this.fetcher(`${this.config.host}/3/device/${deviceToken}`, {
        method: "POST",
        headers,
        body: payload(silent, subject),
        signal: AbortSignal.timeout(20_000),
      });
    } catch (err) {
      throw new Error(`apns: reach the push service: ${(err as Error).message}`);
    }

    if (resp.status === 200) {
      return;
    }

    let reason = "";

    try {
      reason = ((await resp.json()) as { reason?: string }).reason ?? "";
    } catch {
      // The status is enough to say something.
    }

    switch (reason) {
      case "Unregistered":
      case "BadDeviceToken":
        throw new UnregisteredError(`apns: the device token is no longer registered (${reason})`);
      case "":
        throw new Error(`apns: the push service answered ${resp.status}`);
      default:
        throw new Error(`apns: the push service refused it: ${reason}`);
    }
  }

  private async providerToken(): Promise<string> {
    const now = this.now();
    const cached = await this.cache.token();

    if (cached && now - cached.mintedMs < tokenLifetimeMs && cached.mintedMs <= now) {
      return cached.token;
    }

    const token = await this.mint(now);

    await this.cache.setToken(token, now);

    return token;
  }

  private async mint(now: number): Promise<string> {
    const header = segment({ alg: "ES256", kid: this.config.keyID });
    const claims = segment({ iss: this.config.teamID, iat: Math.floor(now / 1000) });
    const signing = `${header}.${claims}`;

    // WebCrypto's ECDSA signature is r || s already, which is what JWS wants;
    // the Go sender has to re-encode crypto/ecdsa's ASN.1 to get there.
    const sig = await crypto.subtle.sign(
      { name: "ECDSA", hash: "SHA-256" }, await this.signingKey(),
      new TextEncoder().encode(signing));

    return `${signing}.${base64url(new Uint8Array(sig))}`;
  }

  private signingKey(): Promise<CryptoKey> {
    this.key ??= importP8(this.config.keyPEM);

    return this.key;
  }
}

/** The JSON Apple is sent, byte for byte what pkg/apns sends. */
export function payload(silent: boolean, subject: WakeSubject): string {
  if (silent) {
    return `{"aps":{"content-available":1}}`;
  }

  const body = subject === WakeSubject.KEY_OFFER ? keyOfferBody : approvalBody;

  return JSON.stringify({
    aps: {
      alert: { body, title: alertTitle },
      category,
      sound: "default",
    },
  });
}

async function importP8(pem: string): Promise<CryptoKey> {
  const match = /-----BEGIN PRIVATE KEY-----([\s\S]+?)-----END PRIVATE KEY-----/.exec(pem);

  if (!match) {
    throw new Error("apns: the key is not a PKCS #8 PEM block");
  }

  const der = Uint8Array.from(atob(match[1]!.replace(/\s+/g, "")), (c) => c.charCodeAt(0));

  return crypto.subtle.importKey(
    "pkcs8", der, { name: "ECDSA", namedCurve: "P-256" }, false, ["sign"]);
}

function segment(value: unknown): string {
  return base64url(new TextEncoder().encode(JSON.stringify(value)));
}

function base64url(bytes: Uint8Array): string {
  let binary = "";

  for (const b of bytes) {
    binary += String.fromCharCode(b);
  }

  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}
