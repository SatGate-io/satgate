#!/usr/bin/env python3
"""Offline verification of a SatGate Cloud MCP receipt read."""
import argparse
import base64
import json
from pathlib import Path
import sys

import verify_evidence_pack as evidence
import receipt_decision_v2 as decision

ORDER_PROFILE = dict(schema_version="satgate.order_receipt.v1", canonicalization="jcs-rfc8785",
                     hash_algorithm="sha256", signature_algorithm="ed25519")
ORDER_REQUIRED = set(ORDER_PROFILE) | set("""evidence_pack_id receipt_id receipt_hash issued_at
    issuer issuer_kid venue instrument_kind operation amount_basis broker_number_state state""".split())
ORDER_OPTIONAL = set("observed_at instrument side source_side amount_usd target_order_id broker_order_id".split())
LINK_PROFILE = dict(ORDER_PROFILE, schema_version="satgate.receipt_link.v1", record_type="receipt_link")
LINK_FIELDS = set(LINK_PROFILE) | set("""issuer issuer_kid issued_at receipt_id receipt_hash signature
    v1_receipt_id v1_receipt_hash decision_receipt_id decision_receipt_hash decision_object_hash""".split())


class InvalidReceipt(ValueError):
    pass


def require(ok, reason):
    if not ok:
        raise InvalidReceipt(reason)


def std_b64(value, length=None):
    require(isinstance(value, str), "invalid_order_envelope")
    raw = base64.b64decode(value, validate=True)
    require(base64.b64encode(raw).decode() == value and (length is None or len(raw) == length),
            "invalid_order_envelope")
    return raw


def key_for(record, parent, jwks):
    require(record["issuer"] == parent["issuer"], "issuer_mismatch")
    reasons = []
    key = evidence.jwks_key_for_receipt(record, jwks, reasons)
    require(key is not None, "untrusted_issuer_key")
    return evidence.Ed25519PublicKey.from_public_bytes(decision.decode(key, 32))


def signature(key, sig, message):
    try:
        key.verify(sig, message)
    except evidence.InvalidSignature:
        raise InvalidReceipt("invalid_signature") from None


def verify_order(envelope, previous, pack, parent, jwks):
    fields = {"canonical", "hash", "signature"} | ({"previous_hash"} if previous else set())
    require(isinstance(envelope, dict) and set(envelope) == fields and
            envelope.get("previous_hash", "") == previous, "invalid_order_chain")
    payload = std_b64(envelope["canonical"])
    record = decision.strict_loads(payload.decode("utf-8"))
    require(isinstance(record, dict) and ORDER_REQUIRED <= record.keys() <= ORDER_REQUIRED | ORDER_OPTIONAL
            and all(isinstance(v, str) and v for v in record.values()) and
            all(record[k] == v for k, v in ORDER_PROFILE.items()) and
            evidence.rfc8785.dumps(record) == payload, "invalid_order_payload")
    require(record["evidence_pack_id"] == pack["evidence_pack_id"] and
            all(record[k] == parent[k] for k in ("receipt_id", "receipt_hash")), "order_parent_mismatch")
    sig = std_b64(envelope["signature"], 64)
    message = b"satgate.order_receipt.v1\x00" + previous.encode("ascii") + b"\x00" + payload
    require(decision.digest(message + sig) == envelope["hash"], "order_hash_mismatch")
    signature(key_for(record, parent, jwks), sig, message)
    return envelope["hash"]


def verify_link(link, parent, jwks):
    require(isinstance(link, dict) and set(link) == LINK_FIELDS and
            all(decision.text(v) for v in link.values()) and
            all(link[k] == v for k, v in LINK_PROFILE.items()), "invalid_link_payload")
    require(link["v1_receipt_id"] == parent["receipt_id"] and link["v1_receipt_hash"] == parent["receipt_hash"],
            "link_parent_mismatch")
    for key in ("decision_receipt_hash", "decision_object_hash"):
        decision.prefixed(link[key], "sha256:", 32)
    payload = evidence.rfc8785.dumps({k: v for k, v in link.items() if k not in {"receipt_hash", "signature"}})
    require(decision.digest(payload) == link["receipt_hash"], "link_hash_mismatch")
    signature(key_for(link, parent, jwks), decision.prefixed(link["signature"], "ed25519:", 64), payload)


def verify(value, jwks, *, now=None, allow_mock=False, require_order=False, verify_pack=evidence.verify_pack):
    """Authenticate the disclosed artifacts, never the undisclosed v2 object or a fill."""
    try:
        require(isinstance(value, dict) and isinstance(jwks, dict), "invalid_input")
        if value.get("jsonrpc") == "2.0":
            value = value.get("result")
        if isinstance(value, dict) and "structuredContent" in value:
            require(not value.get("isError"), "invalid_input")
            value = value["structuredContent"]
        require(isinstance(value, dict) and "evidence_pack" in value and
                value.keys() <= {"evidence_pack", "private_order_receipts", "order_link"}, "invalid_input")
        pack = value["evidence_pack"]
        result = verify_pack(pack, jwks=jwks, require_trusted_issuer=True, now=now, allow_mock=allow_mock)
        require(result.get("valid") and result.get("trusted_issuer_valid") and
                len(pack["receipts"]) == 1, "invalid_public_pack")
        parent = pack["receipts"][0]
        orders = value.get("private_order_receipts", [])
        require(isinstance(orders, list) and ("private_order_receipts" not in value or orders), "invalid_order_chain")
        has_link = "order_link" in value
        require(not require_order or (orders and has_link), "missing_order_artifacts")
        require(not (orders or has_link) or (parent.get("metadata", {}).get("surface") == "mcp" and
                                            parent.get("decision") == "allowed"), "invalid_order_parent")
        previous = ""
        for envelope in orders:
            previous = verify_order(envelope, previous, pack, parent, jwks)
        if has_link:
            verify_link(value["order_link"], parent, jwks)
        return {"valid": True, "public_pack_verified": True, "private_order_receipts_verified": len(orders),
                "order_link_verified": has_link, "linked_decision_content_verified": False}
    except InvalidReceipt as exc:
        return {"valid": False, "reason_codes": [str(exc)]}
    except (ValueError, TypeError, AttributeError, KeyError, OverflowError, RecursionError):
        return {"valid": False, "reason_codes": ["invalid_input"]}


def cli_result(source, jwks_file, *, now=None, allow_mock=False, require_order=False, verify_pack=evidence.verify_pack):
    try:
        require(jwks_file and not any("://" in path for path in (source, jwks_file)), "local_files_required")
        value = decision.strict_loads(sys.stdin.read() if source == "-" else Path(source).read_text(encoding="utf-8"))
        jwks = decision.strict_loads(Path(jwks_file).read_text(encoding="utf-8"))
        return verify(value, jwks, now=now, allow_mock=allow_mock, require_order=require_order, verify_pack=verify_pack)
    except (OSError, ValueError, OverflowError, RecursionError):
        return {"valid": False, "reason_codes": ["invalid_input"]}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", help="local result JSON or '-' for stdin")
    parser.add_argument("--jwks-file", required=True, help="independently trusted local issuer JWKS")
    parser.add_argument("--require-order", action="store_true", help="require a journal record and signed link")
    parser.add_argument("--now", help="override verification time for reproducibility")
    args = parser.parse_args(argv)
    result = cli_result(args.source, args.jwks_file, now=args.now, require_order=args.require_order)
    print(json.dumps(result, indent=2, sort_keys=True))
    return 0 if result["valid"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
