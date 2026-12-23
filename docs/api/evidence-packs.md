# Evidence Pack API

Evidence Packs are SatGate's Policy-to-Proof exports. They are designed for auditors, CISOs, FinOps, incident review, and buyer demos.

## Export latest Evidence Pack

```http
GET /api/governance/evidence-pack
X-Admin-Token: <admin token>
```

Response: `application/json`

```json
{
  "budget_state": {},
  "capability_hash": "sha256:1ce9a3d3ca2cace157a308b582e9f555e96a4ba454baa2335b8d30a6e5e4394a",
  "decision": "allowed",
  "decision_reason": "policy_allowed",
  "environment": "runtime",
  "evidence_pack_id": "ep_8747e1e647f0c5dc",
  "issuer": "https://issuer.example",
  "provider_price_status": "UNKNOWN",
  "receipt_hash": "sha256:hEETluv0EfLLAFKJB-UuqGLcCM5aQndWMSdzzfl3ipw",
  "receipt_id": "rcpt_c96fbc856dc925b3",
  "receipts": [
    {
      "canonicalization": "jcs-rfc8785",
      "capability_hash": "sha256:1ce9a3d3ca2cace157a308b582e9f555e96a4ba454baa2335b8d30a6e5e4394a",
      "decision": "allowed",
      "decision_reason": "policy_allowed",
      "evidence_pack_id": "ep_8747e1e647f0c5dc",
      "hash_algorithm": "sha256",
      "issued_at": "2026-12-23T03:41:48Z",
      "issuer": "https://issuer.example",
      "issuer_kid": "ed25519-6832ce1b660a37b3",
      "metadata": {
        "public_key_ed25519_b64": "9t_mhNRFVk_G2d67kI_IA8P6g7e8VEPV5fWSxzDiLRI"
      },
      "policy_version": "pol_b844c4c6aab45a3b",
      "provider_price_status": "UNKNOWN",
      "receipt_hash": "sha256:hEETluv0EfLLAFKJB-UuqGLcCM5aQndWMSdzzfl3ipw",
      "receipt_id": "rcpt_c96fbc856dc925b3",
      "route_or_tool": "/orders",
      "schema_url": "https://satgate.io/.well-known/satgate-receipt.schema.json",
      "schema_version": "satgate.receipt.v1",
      "settlement": false,
      "signature": "ed25519:3uswqvWZmfaYM1o2Xk279SiU7GDAFuAURXoxsyK1-PewtOizU8cV6sZLJgQaWGW2w-ybfWUS5US8lyn1g_TXBA",
      "signature_algorithm": "ed25519",
      "timestamp": "2026-12-23T03:41:48Z",
      "upstream_contacted": true,
      "upstream_status": 200
    }
  ],
  "route_or_tool": "/orders",
  "schema_version": "satgate.evidence_pack.v1",
  "settlement": false,
  "upstream_contacted": true,
  "upstream_status": 200
}
```

This is the signed pack of the newest live call through a promoted agent policy, as `GET /api/agent/pack/<id>` returns it. With no such pack the answer is `404` with `{"error":"pack_not_found"}`. After a restart the gateway returns the pack only when the saved file is still exactly the one it signed; otherwise the answer is the same `404`.

## Go API removed

The Go package `pkg/governance` no longer has `EvidencePack`, `PolicyDecision` or `(*Service).ExportEvidencePack`. They filled a pack from counters, and no receipt in it was signed. Use `GET /api/governance/evidence-pack` with the admin token instead. It returns the signed pack of one live call, the newest, not a summary for a tenant, and `404` when there is none.

## Authentication

- `X-Admin-Token` is required; without it the answer is `401`.
- `X-Tenant-ID` does not change the answer.

Do not expose raw macaroons, bearer tokens, prompts, customer payloads, or unredacted settlement secrets in exported packs.
