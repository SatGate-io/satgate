# Verify a SatGate connection receipt offline

Save the MCP success result (or its `structuredContent`, or the full JSON-RPC response) to a local file. Obtain the receipt issuer’s JWKS separately from a source you trust; do not use an untrusted key set provided alongside the result.

```sh
python3 demo/verify_evidence_pack.py receipt.json --agent-receipt --jwks-file issuer-jwks.json
# Equivalent:
python3 tools/verify_agent_receipt.py receipt.json --jwks-file issuer-jwks.json
```

Use `--require-order` if you expect both the private order receipt and the link, or a recorded Kalshi order proof and the link; without it the verifier checks all disclosed artifacts but can also succeed for a pack-only result. The verification uses local files (or `-` for the result on stdin), and never discovers a key or downloads the linked decision. Keep the private response local: it can contain confidential order details. The verifier prints a verdict, not the order details, except for the order terms of a Kalshi order proof (see below).

## What each signature covers

- **Public Evidence Pack:** The existing v1 verifier checks the embedded public receipt’s issuer Ed25519 signature over its RFC 8785 canonical JSON, excluding `signature` and `receipt_hash`. The SHA-256 receipt digest names that payload, and the pack’s mirror and archive integrity checks are unchanged. The public receipt is a gateway decision/spend proof; it does not sign the order symbol, side, amount, or broker order number.
- **Private order receipt:** Each envelope’s `canonical` (standard base64) decodes to the closed `satgate.order_receipt.v1` record in RFC 8785 JSON. Ed25519 signs `satgate.order_receipt.v1` + NUL + `previous_hash` (empty for the first envelope) + NUL + those bytes. `hash` is the SHA-256 digest of that message followed by the raw signature bytes, expressed as `sha256:` and unpadded base64url. The signed record binds the public pack ID, receipt ID and receipt hash. Fields such as `instrument`, `side`, `amount_usd`, `amount_basis`, `state` and `broker_order_id`, when recorded, describe what SatGate observed; a requested amount or acknowledged order is not a fill. An internally valid chain does not prove that the supplied tail is the latest kept revision.
- **Order link:** The issuer’s Ed25519 signature and SHA-256 digest cover the RFC 8785 link object excluding `signature` and `receipt_hash`. It names the v1 receipt ID and hash and commits to a v2 admission receipt ID, its receipt hash, and the hash of the v2 object bytes. This check proves that the issuer made that link to the same public receipt. It does not verify the undisclosed admission, an opening, a fill, or the broker’s books. The private receipt and the link are independently bound to the public receipt, not to one another.

## Check the order proof of a Kalshi receipt

The result for a Kalshi order can hold a member named `kalshi_order_proof`. It is either `{"state": "no_proof_held"}` or `{"state": "recorded", "note": {...}, "opening": {...}}`. The checker refuses any other state, any other member of that object and any other shape. It refuses a repeated name at any depth, including inside the venue's reply bytes. An answer that holds both `kalshi_order_proof` and `private_order_receipts` is refused, with any state.

For `"state": "recorded"` the checker runs these checks, all with local data and the keys you gave it:

- The note and the opening are read again as RFC 8785 canonical JSON. `record_hash` must equal the SHA-256 digest of the canonical note without `record_hash` and `signature`.
- The Ed25519 signature of the note must verify with the key named by `issuer_kid`, taken from the JWKS file and not from the answer. The note must name the issuer and key id of the public receipt.
- The note's parents must equal the public receipt (id and hash) and the signed `order_link` (link id and hash, decision id, decision hash, decision object hash). `order_link` must be present and is checked as described above. The public receipt must be an allowed MCP receipt of the `create_order_v2` call.
- Neither the note nor the link may be dated more than five minutes after the time of the check, and the link may not be older than the receipt.
- `opening_commitment` must equal the SHA-256 digest of the canonical opening, and `facts_sha256` must equal the digest of the opening's salt and facts.
- The facts the venue reported are read again from the venue's reply bytes (`result_b64`) with a closed parser and must equal the reported facts in the opening. The requested terms must fit the closed grammar and the reply.
  - Opening layout selection: exact (`schema_version`, `parser_version`) pair only
    - `satgate.kalshi_placement_opening.v1` / `kalshi-create-v2-mcp.v1`: required scope exchange index; no averages
    - `satgate.kalshi_placement_opening.v2` / `kalshi-create-v2-mcp.v2`: scope `exchange_index` and `facts.requested.requested_exchange_index` either both absent (no exchange named, not `0`) or both equal integers in `0..1000`
  - Layout 2 reply members: `average_fill_price` and `average_fee_paid`, both or neither, only with positive `fill_count`, each a string matching `0\.[0-9]{1,6}|1\.0{1,6}`; no other new reply members
  - Layout 2 reported facts: `average_fill_price_usd` and `average_fee_paid_usd`, exact reply strings in USD per contract
  - Agent receipt answer size: at most 4 MiB, including on stdin

For `"state": "no_proof_held"` the checker checks nothing more about the order and says that this answer includes no order proof. The state is not signed: it is what the answer says, and the checker cannot verify it. It does not show whether an order was placed. An order can be placed and its reply lost, so an agent must not place an order again because of this state. With `--require-order`, a recorded proof and the signed link are accepted in place of `private_order_receipts`, and `no_proof_held` is refused. Answers without this member get the same result and the same output as before.

When the proof is recorded, the output names the order and what the venue reported: `kalshi_order` (venue order id, market, side, price in USD, count, and `requested_exchange_index` when present in layout 2) and `kalshi_reported_at_placement` (filled count, remaining count, the venue's timestamp at the time of placement, and `average_fill_price_usd` and `average_fee_paid_usd` when present in layout 2). It also says `"kalshi_requested_terms_rest_on": "issuer_signature"` and `"kalshi_placement_is_fill": false`.

What this does not show:

- The market, side, price and count are the issuer's signed record of the request. `params_sha256` commits to the request bytes, but the answer does not carry them, so the checker cannot compare the terms with the request itself.
- A placement is not a fill. The counts are the issuer's record of the venue's reply when it accepted the order, and they rest on the issuer's signature too. The proof does not show a later fill, a cancel, the order's status or the venue's books.
- `no_proof_held` means that this answer includes no order proof. It is not signed, and it does not show whether an order was placed.
- The opening also carries identifiers of the issuer's own records, such as the connection row and the submitting token's id. Keep the answer private if those should not be shared.
- The undisclosed decision named by the link is not verified, as for any order link.

## Check all three signatures of a receipt

A signatures file (`satgate.pq_signatures.v1`) holds three signatures over the same canonical bytes of one v1 receipt: Ed25519, ML-DSA-65 and SLH-DSA-SHA2-128s. The Python checkers verify Ed25519 only. This command verifies all three and needs Go 1.27.5 or later:

```sh
go -C tools/pq-receipt-check build -o "$PWD/pq-receipt-check" .
./pq-receipt-check --issuer https://mcp.satgate.io --receipt pack.json --signatures signatures.json
```

Use `--issuer https://api.satgate.io` for a receipt of the HTTP gateway. The command reads the keys from that issuer's `/.well-known/jwks.json`; `--jwks-file` takes a local copy instead and uses no network. It prints `valid`, `invalid` or `absent` for each signature and exits with 0 only if all three are valid, 1 if any is not, 2 for wrong use and 3 if the keys could not be fetched. `--json` prints one object.

These signatures cover the receipt, not the pack around it, and they do not prove the date in the receipt. Check the pack itself with `tools/verify_evidence_pack.py`.
