# Verify a SatGate connection receipt offline

Save the MCP success result (or its `structuredContent`, or the full JSON-RPC response) to a local file. Obtain the receipt issuer’s JWKS separately from a source you trust; do not use an untrusted key set provided alongside the result.

```sh
python3 demo/verify_evidence_pack.py receipt.json --agent-receipt --jwks-file issuer-jwks.json
# Equivalent:
python3 tools/verify_agent_receipt.py receipt.json --jwks-file issuer-jwks.json
```

Use `--require-order` if you expect both the private order receipt and the link; without it the verifier checks all disclosed artifacts but can also succeed for a pack-only result. The verification uses local files (or `-` for the result on stdin), and never discovers a key or downloads the linked decision. Keep the private response local: it can contain confidential order details. The verifier prints a verdict, not the order details.

## What each signature covers

- **Public Evidence Pack:** The existing v1 verifier checks the embedded public receipt’s issuer Ed25519 signature over its RFC 8785 canonical JSON, excluding `signature` and `receipt_hash`. The SHA-256 receipt digest names that payload, and the pack’s mirror and archive integrity checks are unchanged. The public receipt is a gateway decision/spend proof; it does not sign the order symbol, side, amount, or broker order number.
- **Private order receipt:** Each envelope’s `canonical` (standard base64) decodes to the closed `satgate.order_receipt.v1` record in RFC 8785 JSON. Ed25519 signs `satgate.order_receipt.v1` + NUL + `previous_hash` (empty for the first envelope) + NUL + those bytes. `hash` is the SHA-256 digest of that message followed by the raw signature bytes, expressed as `sha256:` and unpadded base64url. The signed record binds the public pack ID, receipt ID and receipt hash. Fields such as `instrument`, `side`, `amount_usd`, `amount_basis`, `state` and `broker_order_id`, when recorded, describe what SatGate observed; a requested amount or acknowledged order is not a fill. An internally valid chain does not prove that the supplied tail is the latest kept revision.
- **Order link:** The issuer’s Ed25519 signature and SHA-256 digest cover the RFC 8785 link object excluding `signature` and `receipt_hash`. It names the v1 receipt ID and hash and commits to a v2 admission receipt ID, its receipt hash, and the hash of the v2 object bytes. This check proves that the issuer made that link to the same public receipt. It does not verify the undisclosed admission, an opening, a fill, or the broker’s books. The private receipt and the link are independently bound to the public receipt, not to one another.
