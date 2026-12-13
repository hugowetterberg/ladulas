import { generateKeyPairSync } from "node:crypto";
import path from "node:path";

import { cloudflareTest, readD1Migrations } from "@cloudflare/vitest-plugin";
import { defineConfig } from "vitest/config";

export default defineConfig(async () => {
  const migrations = await readD1Migrations(path.join(__dirname, "migrations"));

  // A throwaway APNs key, so that the tests run the Worker with a push
  // service configured; test/worker.test.ts answers for Apple
  // and checks the provider token against the public half.
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const apnsKey = privateKey.export({ type: "pkcs8", format: "pem" }).toString();
  const apnsPublic = publicKey.export({ type: "spki", format: "der" }).toString("base64");

  return {
    plugins: [
      cloudflareTest({
        wrangler: { configPath: "./wrangler.jsonc" },
        miniflare: {
          bindings: {
            TEST_MIGRATIONS: migrations,
            APNS_KEY: apnsKey,
            APNS_KEY_ID: "KEYID12345",
            APNS_TEAM_ID: "TEAMID1234",
            APNS_HOST: "https://apns.test",
            TEST_APNS_PUBLIC_KEY: apnsPublic,
          },
        },
      }),
    ],
    test: {
      setupFiles: ["./test/setup.ts"],
    },
  };
});
