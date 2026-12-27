#!/usr/bin/env python3
"""Offline verification of a SatGate Cloud MCP receipt read."""
import argparse
import base64
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import re
import sys
import uuid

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

KALSHI_ROUTE = "mcp:tools/call:create_order_v2"
KALSHI_LAYOUT_V1 = ("satgate.kalshi_placement_opening.v1", "kalshi-create-v2-mcp.v1")
KALSHI_LAYOUT_V2 = ("satgate.kalshi_placement_opening.v2", "kalshi-create-v2-mcp.v2")
KALSHI_NOTE = dict(ORDER_PROFILE, schema_version="satgate.kalshi_placement_note.v1", record_type="private_note",
                   kind="kalshi_placement")
KALSHI_NOTE_FIELDS = set(KALSHI_NOTE) | set("""issuer issuer_kid observed_at parents attempt_id request_id
    opening_commitment facts_sha256 record_hash signature""".split())
KALSHI_PARENTS = set("""v1_receipt_id v1_receipt_hash link_id link_hash decision_id decision_hash
    decision_object_hash""".split())
KALSHI_SCOPE = set("tenant account creator connection_row generation site service market exchange_index".split())
KALSHI_REQUESTED = set("book_side count_contracts limit_price_usd client_order_id requested_exchange_index".split())
KALSHI_ID = r"[A-Za-z0-9][A-Za-z0-9_-]{0,127}"
KALSHI_VENUE_ID = r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}"
KALSHI_TICKER = r"[A-Za-z0-9][A-Za-z0-9._-]{0,63}"
KALSHI_COUNT = r"(?:0|[1-9][0-9]{0,9})(?:\.[0-9]{1,2})?"
KALSHI_AVERAGE = r"0\.[0-9]{1,6}|1\.0{1,6}"
KALSHI_AVERAGES = ("average_fill_price", "average_fee_paid")
KALSHI_MAX_SAFE = (1 << 53) - 1
KALSHI_MAX_REPLY = 16 << 10
MAX_ANSWER_BYTES = 4 << 20
KALSHI_LIMITS = (
    "Market, side, price and count are the issuer's signed record of the request. The answer does not carry the "
    "request bytes, so they rest on the issuer's signature. The reported counts are the issuer's record of Kalshi's "
    "reply when the order was placed, and rest on the same signature. A placement is not a fill, and nothing here "
    "shows a later fill or the venue's books.")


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


@contextmanager
def refusing(code):
    """Report any malformed input of the enclosed checks under one reason code."""
    try:
        yield
    except InvalidReceipt:
        raise
    except (ValueError, TypeError, AttributeError, KeyError, IndexError, OverflowError, RecursionError):
        raise InvalidReceipt(code) from None


def matches(value, pattern):
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def integer(value, low, high):
    return type(value) is int and low <= value <= high


def scaled(value, places):
    whole, _, frac = value.partition(".")
    return int(whole + frac.ljust(places, "0"))


def kalshi_json(raw):
    """Read the venue's reply bytes: bounded, no repeated name, no credential-like member, no -0."""
    decision.require(type(raw) is bytes and 0 < len(raw) <= KALSHI_MAX_REPLY)

    def parse_integer(word):
        decision.require(word != "-0")
        return int(word)
    value = json.loads(raw.decode("utf-8"), object_pairs_hook=decision.pairs, parse_int=parse_integer,
                       parse_constant=lambda _: decision.require(False))
    evidence.rfc8785.dumps(value)
    decision.require(isinstance(value, dict))
    decision.credential_free(value)
    return value


def kalshi_requested(requested, scope, layout_v2):
    decision.require(isinstance(requested, dict) and
                     {"book_side", "count_contracts", "limit_price_usd"} <= set(requested) <= KALSHI_REQUESTED)
    decision.require(requested["book_side"] in ("bid", "ask")
                     and matches(requested["count_contracts"], KALSHI_COUNT) and scaled(requested["count_contracts"], 2) > 0
                     and matches(requested["limit_price_usd"], r"0\.[0-9]{1,4}") and scaled(requested["limit_price_usd"], 4) > 0)
    if "client_order_id" in requested:
        decision.require(matches(requested["client_order_id"], KALSHI_VENUE_ID))
    if "requested_exchange_index" in requested:
        decision.require(integer(requested["requested_exchange_index"], 0, 1000)
                         and requested["requested_exchange_index"] == scope.get("exchange_index"))
    elif layout_v2:
        decision.require("exchange_index" not in scope)
    else:
        decision.require(scope["exchange_index"] == 0)


def kalshi_reported(raw, requested, layout_v2):
    """What the venue's own reply bytes say, by the closed parser of the gateway."""
    outer = kalshi_json(raw)
    decision.closed(outer, {"isError", "content"})
    content = outer["content"]
    decision.require(outer["isError"] is False and isinstance(content, list) and len(content) == 1)
    item = content[0]
    decision.closed(item, {"type", "text"})
    decision.require(item["type"] == "text" and isinstance(item["text"], str))
    reply = kalshi_json(item["text"].encode("utf-8"))
    required = {"order_id", "fill_count", "remaining_count", "ts_ms"}
    has_averages = layout_v2 and any(field in reply for field in KALSHI_AVERAGES)
    if has_averages:
        required.update(KALSHI_AVERAGES)
    decision.require(set(reply) in (required, required | {"client_order_id"}))
    order, fill, remain, ts = (reply[k] for k in ("order_id", "fill_count", "remaining_count", "ts_ms"))
    count = r"(?:0|[1-9][0-9]{0,9})\.[0-9]{2}"
    decision.require(matches(order, KALSHI_VENUE_ID) and order != requested.get("client_order_id")
                     and matches(fill, count) and matches(remain, count) and integer(ts, 1, KALSHI_MAX_SAFE)
                     and scaled(fill, 2) + scaled(remain, 2) <= scaled(requested["count_contracts"], 2))
    facts = dict(order_id=order, fill_count_contracts=fill, remaining_count_contracts=remain, venue_ts_ms=ts)
    if "client_order_id" in reply:
        client = reply["client_order_id"]
        decision.require(matches(client, KALSHI_VENUE_ID) and client != order
                         and client == requested.get("client_order_id", client))
        facts["client_order_id"] = client
    if has_averages:
        decision.require(scaled(fill, 2) > 0)
        for field in KALSHI_AVERAGES:
            decision.require(matches(reply[field], KALSHI_AVERAGE))
            facts[field + "_usd"] = reply[field]
    return facts


def kalshi_opening(note, opening, parent):
    with refusing("invalid_kalshi_opening"):
        raw = evidence.rfc8785.dumps(opening)
        decision.closed(opening, {"schema_version", "salt", "parser_version", "dispatch", "params_sha256",
                                  "result_b64", "facts"})
        layout = (opening["schema_version"], opening["parser_version"])
        decision.require(layout in (KALSHI_LAYOUT_V1, KALSHI_LAYOUT_V2))
        layout_v2 = layout == KALSHI_LAYOUT_V2
    require(decision.digest(raw) == note["opening_commitment"], "kalshi_commitment_mismatch")
    with refusing("invalid_kalshi_opening"):
        decision.decode(opening["salt"], 32)
        decision.prefixed(opening["params_sha256"], "sha256:", 32)
        dispatch = opening["dispatch"]
        decision.closed(dispatch, {"scope", "request_id", "attempt_id"})
        scope = dispatch["scope"]
        has_exchange = not layout_v2 or "exchange_index" in scope
        decision.closed(scope, KALSHI_SCOPE if has_exchange else KALSHI_SCOPE - {"exchange_index"})
        decision.require(dispatch["attempt_id"] == note["attempt_id"] and dispatch["request_id"] == note["request_id"])
        for field in ("tenant", "connection_row"):
            ident = uuid.UUID(scope[field])
            decision.require(ident.int != 0 and str(ident) == scope[field])
        decision.require(scope["tenant"] == parent["metadata"]["tenant_id"]
                         and all(matches(scope[f], KALSHI_ID) for f in ("account", "creator", "service"))
                         and matches(scope["market"], KALSHI_TICKER) and not scope["market"].lower().startswith("kxmve")
                         and scope["site"] in ("demo", "live") and integer(scope["generation"], 1, KALSHI_MAX_SAFE)
                         and (not has_exchange or integer(scope["exchange_index"], 0, 1000)))
        decision.credential_free(scope)
        facts = opening["facts"]
        decision.closed(facts, {"requested", "reported"})
        kalshi_requested(facts["requested"], scope, layout_v2)
    with refusing("kalshi_facts_mismatch"):
        reported = kalshi_reported(decision.decode(opening["result_b64"]), facts["requested"], layout_v2)
        decision.require(evidence.rfc8785.dumps(reported) == evidence.rfc8785.dumps(facts["reported"]))
        digest = decision.digest(evidence.rfc8785.dumps(dict(salt=opening["salt"], facts=facts)))
    require(digest == note["facts_sha256"], "kalshi_facts_mismatch")
    return scope, facts, layout_v2


def verify_kalshi(member, link, parent, jwks, now):
    """Check a recorded Kalshi order proof against the pack's receipt and the signed link."""
    with refusing("invalid_kalshi_note"):
        note, opening = member["note"], member["opening"]
        decision.closed(note, KALSHI_NOTE_FIELDS)
        decision.require(all(note[k] == v for k, v in KALSHI_NOTE.items()) and note["issuer"] == parent["issuer"]
                         and note["issuer_kid"] == parent["issuer_kid"]
                         and all(matches(note[k], KALSHI_ID) for k in ("issuer_kid", "attempt_id", "request_id")))
        current = decision.timestamp(now) if now is not None else datetime.now(timezone.utc)
        latest = current + timedelta(seconds=300)
        decision.require(decision.timestamp(note["observed_at"]) <= latest)
        decision.prefixed(note["record_hash"], "sha256:", 32)
        sig = decision.prefixed(note["signature"], "ed25519:", 64)
        payload = evidence.rfc8785.dumps({k: v for k, v in note.items() if k not in {"record_hash", "signature"}})
        parents = note["parents"]
        decision.closed(parents, KALSHI_PARENTS)
        decision.require(all(matches(parents[k], KALSHI_ID) for k in ("v1_receipt_id", "link_id", "decision_id")))
    require(decision.digest(payload) == note["record_hash"], "kalshi_note_hash_mismatch")
    signature(key_for(note, parent, jwks), sig, payload)
    require(parents["v1_receipt_id"] == parent["receipt_id"] and parents["v1_receipt_hash"] == parent["receipt_hash"],
            "kalshi_parent_mismatch")
    with refusing("kalshi_parent_mismatch"):
        decision.require(link["issuer"] == note["issuer"] and link["issuer_kid"] == note["issuer_kid"]
                         and link["receipt_id"] == parents["link_id"] and link["receipt_hash"] == parents["link_hash"]
                         and link["decision_receipt_id"] == parents["decision_id"]
                         and link["decision_receipt_hash"] == parents["decision_hash"]
                         and link["decision_object_hash"] == parents["decision_object_hash"]
                         and decision.timestamp(parent["issued_at"]) <= decision.timestamp(link["issued_at"]) <= latest)
    scope, facts, layout_v2 = kalshi_opening(note, opening, parent)
    requested, reported = facts["requested"], facts["reported"]
    order = {"venue_order_id": reported["order_id"], "market": scope["market"], "side": requested["book_side"],
             "price_usd": requested["limit_price_usd"], "count": requested["count_contracts"]}
    at_placement = {"fill_count_contracts": reported["fill_count_contracts"],
                    "remaining_count_contracts": reported["remaining_count_contracts"], "venue_ts_ms": reported["venue_ts_ms"]}
    if layout_v2 and "requested_exchange_index" in requested:
        order["requested_exchange_index"] = requested["requested_exchange_index"]
    for field in ("average_fill_price_usd", "average_fee_paid_usd"):
        if field in reported:
            at_placement[field] = reported[field]
    return {"kalshi_order_proof_state": "recorded", "kalshi_order_proof_verified": True,
            "kalshi_order": order, "kalshi_reported_at_placement": at_placement,
            "kalshi_requested_terms_rest_on": "issuer_signature", "kalshi_placement_is_fill": False,
            "kalshi_order_limits": KALSHI_LIMITS}


def kalshi_state(member):
    """The state of the member, or a refusal of any other shape."""
    require(isinstance(member, dict) and member.get("state") in ("recorded", "no_proof_held") and
            set(member) == ({"state"} if member["state"] == "no_proof_held" else {"state", "note", "opening"}),
            "invalid_kalshi_member")
    return member["state"]


def unavailable(messages):
    return {"valid": False, "reason_codes": ["crypto_unavailable"], "reasons": messages}


def verify(value, jwks, *, now=None, allow_mock=False, require_order=False, verify_pack=evidence.verify_pack):
    """Authenticate the disclosed artifacts, never the undisclosed v2 object or a fill."""
    missing = evidence.missing_dependency_messages()
    if missing:
        return unavailable(missing)
    try:
        require(isinstance(value, dict) and isinstance(jwks, dict), "invalid_input")
        failed = value.get("jsonrpc") == "2.0" and value.get("error") is not None
        if value.get("jsonrpc") == "2.0":
            value = value.get("result")
        if isinstance(value, dict) and "structuredContent" in value:
            require(not value.get("isError"), "invalid_input")
            value = value["structuredContent"]
        require(isinstance(value, dict) and "evidence_pack" in value and
                value.keys() <= {"evidence_pack", "private_order_receipts", "order_link", "kalshi_order_proof"},
                "invalid_input")
        pack = value["evidence_pack"]
        result = verify_pack(pack, jwks=jwks, require_trusted_issuer=True, now=now, allow_mock=allow_mock)
        require(result.get("valid") and result.get("trusted_issuer_valid") and
                len(pack["receipts"]) == 1, "invalid_public_pack")
        parent = pack["receipts"][0]
        orders = value.get("private_order_receipts", [])
        require(isinstance(orders, list) and ("private_order_receipts" not in value or orders), "invalid_order_chain")
        has_link = "order_link" in value
        has_proof = "kalshi_order_proof" in value
        # An envelope that reports an error and a result says two things. Answers without the member keep their result.
        require(not (has_proof and failed), "invalid_input")
        state = kalshi_state(value["kalshi_order_proof"]) if has_proof else None
        recorded = state == "recorded"
        require(not (has_proof and "private_order_receipts" in value), "conflicting_order_kinds")
        require(not require_order or ((orders or recorded) and has_link), "missing_order_artifacts")
        require(not recorded or has_link, "missing_order_artifacts")
        require(not (orders or has_link) or (parent.get("metadata", {}).get("surface") == "mcp" and
                                            parent.get("decision") == "allowed"), "invalid_order_parent")
        require(not recorded or parent.get("route_or_tool") == KALSHI_ROUTE, "invalid_order_parent")
        previous = ""
        for envelope in orders:
            previous = verify_order(envelope, previous, pack, parent, jwks)
        if has_link:
            verify_link(value["order_link"], parent, jwks)
        result = {"valid": True, "public_pack_verified": True, "private_order_receipts_verified": len(orders),
                  "order_link_verified": has_link, "linked_decision_content_verified": False}
        if recorded:
            result.update(verify_kalshi(value["kalshi_order_proof"], value["order_link"], parent, jwks, now))
        elif has_proof:
            result.update(kalshi_order_proof_state="no_proof_held", kalshi_order_proof_verified=False,
                          kalshi_no_proof_shows_no_order=False,
                          kalshi_order_note="This answer includes no order proof. That does not show whether an order "
                                            "was placed.")
        return result
    except InvalidReceipt as exc:
        return {"valid": False, "reason_codes": [str(exc)]}
    except (ValueError, TypeError, AttributeError, KeyError, OverflowError, RecursionError):
        return {"valid": False, "reason_codes": ["invalid_input"]}


def cli_result(source, jwks_file, *, now=None, allow_mock=False, require_order=False, verify_pack=evidence.verify_pack):
    try:
        require(jwks_file and not any("://" in path for path in (source, jwks_file)), "local_files_required")
        missing = evidence.missing_dependency_messages()
        if missing:
            return unavailable(missing)
        if source == "-":
            raw = sys.stdin.buffer.read(MAX_ANSWER_BYTES + 1)
        else:
            with Path(source).open("rb") as stream:
                raw = stream.read(MAX_ANSWER_BYTES + 1)
        require(len(raw) <= MAX_ANSWER_BYTES, "invalid_input")
        value = decision.strict_loads(raw.decode("utf-8"))
        jwks = decision.strict_loads(Path(jwks_file).read_text(encoding="utf-8"))
        return verify(value, jwks, now=now, allow_mock=allow_mock, require_order=require_order, verify_pack=verify_pack)
    except (OSError, ValueError, OverflowError, RecursionError):
        return {"valid": False, "reason_codes": ["invalid_input"]}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", help="local result JSON or '-' for stdin")
    parser.add_argument("--jwks-file", required=True, help="independently trusted local issuer JWKS")
    parser.add_argument("--require-order", action="store_true", help="require a journal record or a recorded Kalshi order proof, and the signed link")
    parser.add_argument("--now", help="override verification time for reproducibility")
    args = parser.parse_args(argv)
    result = cli_result(args.source, args.jwks_file, now=args.now, require_order=args.require_order)
    if result.get("reason_codes") == ["crypto_unavailable"]:
        print("\n".join(result["reasons"]))
        return 3
    print(json.dumps(result, indent=2, sort_keys=True))
    return 0 if result["valid"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
