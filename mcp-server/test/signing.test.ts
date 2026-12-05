import assert from "node:assert/strict";
import { createPublicKey, verify } from "node:crypto";
import { test } from "node:test";
import { keyFromSeed, newNonce, publicKeyB64, signRequest, stringToSign } from "../src/signing.js";

// The same vector is pinned in gateway/internal/auth (TestSigningVectorMatchesTheMCPServer).
const SEED = Buffer.from(Array.from({ length: 32 }, (_, i) => i)).toString("base64");
const PUB = "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg=";
const SIG = "cAp7TVMhnfnEKc7YB4LXtRkGVEuKP9etr77E/olQsDR5FtIRUGMCuwz5iNYpTpCjweryklXRYA6v0vG9EOZ4AA==";

test("signs the spec's example exactly as the gateway expects", () => {
  const key = keyFromSeed(SEED);
  assert.equal(publicKeyB64(key), PUB);
  const body = Buffer.from('{"amount_paise":45000}');
  assert.equal(
    stringToSign("post", "/v1/intents", "agt_01", 1764756000, "n0nce-1234567890ab", body),
    [
      "PIEGEN-ED25519-V1",
      "POST",
      "/v1/intents",
      "agt_01",
      "1764756000",
      "n0nce-1234567890ab",
      "822caf6d761342ec7ffb9b75d92dfb44fc82341475e1227db0fa225a914ba5cb",
    ].join("\n"),
  );
  const h = signRequest({ method: "POST", requestURI: "/v1/intents", keyId: "agt_01", key, body, timestamp: 1764756000, nonce: "n0nce-1234567890ab" });
  assert.deepEqual(h, {
    "Piegen-Key-Id": "agt_01",
    "Piegen-Timestamp": "1764756000",
    "Piegen-Nonce": "n0nce-1234567890ab",
    "Piegen-Signature": SIG,
  });
});

test("an empty body hashes as zero bytes", () => {
  assert.ok(stringToSign("GET", "/v1/agents/me/mandates", "agt_01", 1, "n", new Uint8Array()).endsWith(
    "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
  ));
});

test("fresh headers verify and nonces are well formed and unique", () => {
  const key = keyFromSeed(SEED);
  const h = signRequest({ method: "GET", requestURI: "/v1/intents/int_1", keyId: "agt_01", key });
  assert.match(h["Piegen-Nonce"], /^[A-Za-z0-9_-]{16,64}$/);
  assert.ok(Math.abs(Number(h["Piegen-Timestamp"]) - Date.now() / 1000) < 5);
  const msg = stringToSign("GET", "/v1/intents/int_1", "agt_01", Number(h["Piegen-Timestamp"]), h["Piegen-Nonce"], new Uint8Array());
  assert.ok(verify(null, Buffer.from(msg), createPublicKey(key), Buffer.from(h["Piegen-Signature"], "base64")));
  const nonces = new Set(Array.from({ length: 1000 }, newNonce));
  assert.equal(nonces.size, 1000);
});

test("refuses a key that is not a 32-byte seed", () => {
  assert.throws(() => keyFromSeed(Buffer.alloc(31).toString("base64")), /32-byte/);
  assert.throws(() => keyFromSeed(Buffer.alloc(64).toString("base64")), /32-byte/);
});
