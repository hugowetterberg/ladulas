import { applyD1Migrations } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { beforeEach } from "vitest";

declare global {
  namespace Cloudflare {
    interface Env {
      TEST_MIGRATIONS: import("cloudflare:test").D1Migration[];
      /** The APNs key's public half, SPKI DER in base64. */
      TEST_APNS_PUBLIC_KEY: string;
    }
  }
}

await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);

// Every test starts from an empty relay: the D1 a test file gets lives as
// long as the file does, and a throttle row left by one test throttles the
// next.
beforeEach(async () => {
  await env.DB.batch([
    env.DB.prepare("DELETE FROM devices"),
    env.DB.prepare("DELETE FROM throttle"),
    env.DB.prepare("DELETE FROM apns_token"),
  ]);
});
