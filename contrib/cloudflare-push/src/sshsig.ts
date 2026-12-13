// The relay call's signature, checked the way pkg/identity.VerifyRelayCall
// checks it: an SSH public key in wire format, an SSH signature in wire
// format, over "ladulas-relay-v1\0" followed by the serialized call.
//
// Two key types reach a relay. A desktop identity is ssh-ed25519, and a
// phone's is ecdsa-sha2-nistp256 held in the Secure Enclave or the Android
// keystore. Those are the two this verifies. Anything else is refused,
// where the Go relay would accept whatever x/crypto/ssh can parse; no
// Ladulås instance produces another kind, so refusing it loses nothing.

const relaySigningPrefix = new TextEncoder().encode("ladulas-relay-v1\0");

/** The key a call was signed with, as the relay keeps it. */
export interface VerifiedKey {
  /** The SSH wire format, which is what the relay stores and compares. */
  blob: Uint8Array;
  type: string;
}

/** Reads SSH wire format: uint32 lengths in front of strings and mpints. */
class Reader {
  private offset = 0;

  constructor(private readonly buf: Uint8Array) {}

  string(): Uint8Array {
    if (this.offset + 4 > this.buf.length) {
      throw new Error("truncated length");
    }

    const view = new DataView(this.buf.buffer, this.buf.byteOffset + this.offset, 4);
    const length = view.getUint32(0);

    this.offset += 4;

    if (this.offset + length > this.buf.length) {
      throw new Error("truncated string");
    }

    const out = this.buf.subarray(this.offset, this.offset + length);

    this.offset += length;

    return out;
  }

  text(): string {
    return new TextDecoder().decode(this.string());
  }

  /** An mpint as an unsigned big-endian integer of exactly size bytes. */
  mpint(size: number): Uint8Array {
    let bytes = this.string();

    // A positive mpint whose top bit is set carries a leading zero.
    while (bytes.length > 0 && bytes[0] === 0) {
      bytes = bytes.subarray(1);
    }

    if (bytes.length > size) {
      throw new Error("integer too large");
    }

    const out = new Uint8Array(size);

    out.set(bytes, size - bytes.length);

    return out;
  }

  done(): boolean {
    return this.offset === this.buf.length;
  }
}

/**
 * A copy backed by a plain ArrayBuffer, which is what WebCrypto's types ask
 * for; protobuf-es hands out views typed over ArrayBufferLike.
 */
function own(bytes: Uint8Array): Uint8Array<ArrayBuffer> {
  return new Uint8Array(bytes);
}

/** The bytes a relay call's signature covers. */
export function relayInput(call: Uint8Array): Uint8Array {
  const out = new Uint8Array(relaySigningPrefix.length + call.length);

  out.set(relaySigningPrefix, 0);
  out.set(call, relaySigningPrefix.length);

  return out;
}

/**
 * Checks signature, in SSH wire format, over data by the key in publicKey,
 * also in SSH wire format. Throws when it does not verify, with a reason
 * that is safe to send back to the caller.
 */
export async function verifySSH(
  publicKey: Uint8Array, signature: Uint8Array, data: Uint8Array,
): Promise<VerifiedKey> {
  let key: CryptoKey;
  let type: string;

  try {
    ({ key, type } = await importSSHKey(publicKey));
  } catch (err) {
    throw new Error(`parse caller public key: ${(err as Error).message}`);
  }

  let format: string;
  let blob: Uint8Array;

  try {
    const sig = new Reader(signature);

    format = sig.text();
    blob = sig.string();
    // Anything after the blob is "rest", which only security-key
    // signatures use; x/crypto/ssh parses it, and neither key type here
    // has any, so it is simply not read.
  } catch (err) {
    throw new Error(`parse signature: ${(err as Error).message}`);
  }

  if (format !== type) {
    throw new Error(`verify relay call signature: signature type ${format} for key type ${type}`);
  }

  let ok: boolean;

  if (type === "ssh-ed25519") {
    if (blob.length !== 64) {
      throw new Error("verify relay call signature: bad ed25519 signature length");
    }

    ok = await crypto.subtle.verify("Ed25519", key, own(blob), own(data));
  } else {
    let raw: Uint8Array;

    try {
      const inner = new Reader(blob);

      raw = new Uint8Array(64);
      raw.set(inner.mpint(32), 0);
      raw.set(inner.mpint(32), 32);

      if (!inner.done()) {
        throw new Error("trailing data");
      }
    } catch (err) {
      throw new Error(`parse signature: ${(err as Error).message}`);
    }

    ok = await crypto.subtle.verify({ name: "ECDSA", hash: "SHA-256" }, key, raw, own(data));
  }

  if (!ok) {
    throw new Error("verify relay call signature: ssh: signature did not verify");
  }

  return { blob: publicKey, type };
}

async function importSSHKey(blob: Uint8Array): Promise<{ key: CryptoKey; type: string }> {
  const r = new Reader(blob);
  const type = r.text();

  switch (type) {
    case "ssh-ed25519": {
      const raw = r.string();

      if (raw.length !== 32 || !r.done()) {
        throw new Error("malformed ssh-ed25519 key");
      }

      const key = await crypto.subtle.importKey("raw", own(raw), "Ed25519", false, ["verify"]);

      return { key, type };
    }
    case "ecdsa-sha2-nistp256": {
      const curve = r.text();
      const point = r.string();

      if (curve !== "nistp256" || point.length !== 65 || point[0] !== 4 || !r.done()) {
        throw new Error("malformed ecdsa-sha2-nistp256 key");
      }

      const key = await crypto.subtle.importKey(
        "raw", own(point), { name: "ECDSA", namedCurve: "P-256" }, false, ["verify"]);

      return { key, type };
    }
    default:
      throw new Error(`unsupported key type ${JSON.stringify(type)}`);
  }
}

/** The key's SHA256 fingerprint as ssh-keygen prints it, for the log. */
export async function fingerprint(blob: Uint8Array): Promise<string> {
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", own(blob)));
  let binary = "";

  for (const b of digest) {
    binary += String.fromCharCode(b);
  }

  return "SHA256:" + btoa(binary).replace(/=+$/, "");
}
