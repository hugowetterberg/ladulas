// The relay's state in D1. Each operation that the Go relay does under its
// mutex is one statement here, so that two isolates handling calls for the
// same instance at once cannot both get through where one should have.

import type { TokenCache } from "./apns.js";

export interface Device {
  instanceID: string;
  platform: string;
  token: string;
  publicKey: Uint8Array;
  registeredMs: number;
}

export class Store implements TokenCache {
  constructor(private readonly db: D1Database) {}

  async device(instanceID: string): Promise<Device | null> {
    const row = await this.db
      .prepare("SELECT platform, token, public_key, registered_ms FROM devices WHERE instance_id = ?1")
      .bind(instanceID)
      .first<{ platform: string; token: string; public_key: ArrayBuffer | number[]; registered_ms: number }>();

    if (!row) {
      return null;
    }

    return {
      instanceID,
      platform: row.platform,
      token: row.token,
      publicKey: new Uint8Array(row.public_key),
      registeredMs: row.registered_ms,
    };
  }

  /**
   * Puts a registration, trust on first use: an id nobody holds is taken,
   * and one already held is updated only when the key is the one holding
   * it. False means another key holds it.
   */
  async claim(device: Device): Promise<boolean> {
    const result = await this.db
      .prepare(
        `INSERT INTO devices (instance_id, platform, token, public_key, registered_ms)
         VALUES (?1, ?2, ?3, ?4, ?5)
         ON CONFLICT (instance_id) DO UPDATE SET
           platform = excluded.platform,
           token = excluded.token,
           registered_ms = excluded.registered_ms
         WHERE devices.public_key = excluded.public_key`)
      .bind(device.instanceID, device.platform, device.token, device.publicKey, device.registeredMs)
      .run();

    return result.meta.changes > 0;
  }

  /** Forgets a registration, and the throttle rows that went with it. */
  async drop(instanceID: string): Promise<void> {
    await this.db.batch([
      this.db.prepare("DELETE FROM devices WHERE instance_id = ?1").bind(instanceID),
      this.db.prepare("DELETE FROM throttle WHERE key = ?1 OR key = ?2")
        .bind(instanceID, `${instanceID}\0silent`),
    ]);
  }

  /**
   * Spends a wake-up for key at nowMs if the last one is at least gapMs ago.
   * Returns null when it was spent, or when the next one may go.
   */
  async spend(key: string, nowMs: number, gapMs: number): Promise<number | null> {
    const spent = await this.db
      .prepare(
        `INSERT INTO throttle (key, last_ms) VALUES (?1, ?2)
         ON CONFLICT (key) DO UPDATE SET last_ms = excluded.last_ms
         WHERE excluded.last_ms - throttle.last_ms >= ?3 OR excluded.last_ms < throttle.last_ms
         RETURNING last_ms`)
      .bind(key, nowMs, gapMs)
      .first<{ last_ms: number }>();

    if (spent) {
      return null;
    }

    const last = await this.db
      .prepare("SELECT last_ms FROM throttle WHERE key = ?1")
      .bind(key)
      .first<{ last_ms: number }>();

    return (last?.last_ms ?? nowMs) + gapMs;
  }

  async token(): Promise<{ token: string; mintedMs: number } | null> {
    const row = await this.db
      .prepare("SELECT token, minted_ms FROM apns_token WHERE id = 1")
      .first<{ token: string; minted_ms: number }>();

    return row ? { token: row.token, mintedMs: row.minted_ms } : null;
  }

  async setToken(token: string, mintedMs: number): Promise<void> {
    await this.db
      .prepare(
        `INSERT INTO apns_token (id, token, minted_ms) VALUES (1, ?1, ?2)
         ON CONFLICT (id) DO UPDATE SET token = excluded.token, minted_ms = excluded.minted_ms`)
      .bind(token, mintedMs)
      .run();
  }
}
