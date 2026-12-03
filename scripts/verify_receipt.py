#!/usr/bin/env python3
"""Check a Piegen payment receipt offline, with only the gateway's public key.

    pip install cryptography
    python scripts/verify_receipt.py receipt.json <public key, base64>

The public key is served at GET /v1/receipts/key. The script checks that the
receipt names this key, that the Ed25519 signature covers the canonical form
of "receipt" (sorted keys, no whitespace), and that every ledger row's hash
matches its fields:

    hash = SHA-256(prev_hash || seq (8 bytes, big-endian)
                   || len(intent_id) (4 bytes) || intent_id
                   || len(event) (4 bytes) || event || payload_hash)

Exit status 0 means valid; 1 means not.
"""

import base64
import hashlib
import json
import struct
import sys

from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey


def canonical(value) -> bytes:
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()


def key_id(public_key: bytes) -> str:
    return "gw_" + hashlib.sha256(public_key).hexdigest()[:16]


def row_hash(intent_id: str, row: dict) -> str:
    h = hashlib.sha256()
    h.update(bytes.fromhex(row["prev_hash"]))
    h.update(struct.pack(">Q", row["seq"]))
    for field in (intent_id, row["event"]):
        raw = field.encode()
        h.update(struct.pack(">I", len(raw)))
        h.update(raw)
    h.update(bytes.fromhex(row["payload_hash"]))
    return h.hexdigest()


def verify(doc: dict, public_key: bytes) -> list[str]:
    """Return a list of problems; empty means the receipt is valid."""
    if doc.get("key_id") != key_id(public_key):
        return [f"signed with key {doc.get('key_id')}, not {key_id(public_key)}"]
    receipt = doc["receipt"]
    try:
        Ed25519PublicKey.from_public_bytes(public_key).verify(
            base64.b64decode(doc["signature"]), canonical(receipt))
    except InvalidSignature:
        return ["signature does not match: the receipt was changed or not issued with this key"]

    problems = []
    rows = receipt["ledger"]
    for i, row in enumerate(rows):
        if row_hash(receipt["intent_id"], row) != row["hash"]:
            problems.append(f"ledger seq {row['seq']}: hash does not match its fields")
        if i and row["seq"] == rows[i - 1]["seq"] + 1 and row["prev_hash"] != rows[i - 1]["hash"]:
            problems.append(f"ledger seq {row['seq']}: does not follow seq {rows[i - 1]['seq']}")
    return problems


def main() -> int:
    if len(sys.argv) != 3:
        print(__doc__.strip().splitlines()[0])
        print("usage: verify_receipt.py RECEIPT.json PUBLIC_KEY_BASE64")
        return 2
    with open(sys.argv[1], encoding="utf-8") as f:
        doc = json.load(f)
    problems = verify(doc, base64.b64decode(sys.argv[2]))
    if problems:
        for p in problems:
            print("INVALID:", p)
        return 1
    r = doc["receipt"]
    verdict = (r.get("decision") or {}).get("verdict", "undecided")
    print(f"VALID: {r['intent_id']} paid {r['amount_paise'] / 100:.2f} INR to {r['payee_vpa']}, "
          f"state {r['state']}, decision {verdict}, {len(r['ledger'])} ledger row(s), issued {r['issued_at']}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
