// Request signing, as specified in docs/request-signing.md: Ed25519 over
// the method, URI, key id, timestamp, nonce and body hash.
import { createHash, createPrivateKey, createPublicKey, randomBytes, sign, type KeyObject } from "node:crypto";

export const VERSION_TAG = "PIEGEN-ED25519-V1";

// An Ed25519 seed is wrapped in this fixed PKCS#8 prefix to load it.
const PKCS8_PREFIX = Buffer.from("302e020100300506032b657004220420", "hex");

/** Loads a private key from its 32-byte seed, base64 encoded (piegen-keygen's private_seed). */
export function keyFromSeed(seedB64: string): KeyObject {
  const seed = Buffer.from(seedB64.trim(), "base64");
  if (seed.length !== 32) {
    throw new Error(`an agent key is a 32-byte Ed25519 seed in base64; this one is ${seed.length} bytes`);
  }
  return createPrivateKey({ key: Buffer.concat([PKCS8_PREFIX, seed]), format: "der", type: "pkcs8" });
}

/** The public key of a private key, base64 encoded, as the gateway stores it. */
export function publicKeyB64(key: KeyObject): string {
  const der = createPublicKey(key).export({ format: "der", type: "spki" });
  return der.subarray(der.length - 32).toString("base64");
}

/** The exact bytes that are signed. */
export function stringToSign(method: string, requestURI: string, keyId: string, timestamp: number, nonce: string, body: Uint8Array): string {
  const bodyHash = createHash("sha256").update(body).digest("hex");
  return [VERSION_TAG, method.toUpperCase(), requestURI, keyId, String(timestamp), nonce, bodyHash].join("\n");
}

/** A fresh nonce: 22 characters from the allowed set (base64url of 16 random bytes). */
export function newNonce(): string {
  return randomBytes(16).toString("base64url");
}

export interface SignedHeaders {
  "Piegen-Key-Id": string;
  "Piegen-Timestamp": string;
  "Piegen-Nonce": string;
  "Piegen-Signature": string;
}

/** Signs one request and returns the four headers to send with it. */
export function signRequest(opts: {
  method: string;
  requestURI: string;
  keyId: string;
  key: KeyObject;
  body?: Uint8Array;
  timestamp?: number;
  nonce?: string;
}): SignedHeaders {
  const timestamp = opts.timestamp ?? Math.floor(Date.now() / 1000);
  const nonce = opts.nonce ?? newNonce();
  const msg = stringToSign(opts.method, opts.requestURI, opts.keyId, timestamp, nonce, opts.body ?? new Uint8Array());
  const sig = sign(null, Buffer.from(msg, "utf8"), opts.key);
  return {
    "Piegen-Key-Id": opts.keyId,
    "Piegen-Timestamp": String(timestamp),
    "Piegen-Nonce": nonce,
    "Piegen-Signature": sig.toString("base64"),
  };
}
