"""The agent receipt checker reads the order proof of a Kalshi receipt.

Every vector is made here with throwaway keys and invented ids; no real receipt,
account, order or key is used. Nothing here reaches the network. Run:
  python -B -m unittest discover -s tools -p 'test_agent_receipt_kalshi.py' -v
"""
import base64
import copy
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import test_paid_rail as paid
from test_every_action_receipts import allowed_free

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "demo"))
import verify_agent_receipt as reader

NOW = paid.NOW
ROUTE = "mcp:tools/call:create_order_v2"
TENANT = "a0000000-0000-4000-8000-000000000001"
ROW = "a0000000-0000-4000-8000-000000000002"
OTHER = "https://other.example"


def b64url(raw):
    return base64.urlsafe_b64encode(raw).decode().rstrip("=")


def digest(raw):
    return "sha256:" + b64url(hashlib.sha256(raw).digest())


def flip(text, at=len("ed25519:") + 4):
    return text[:at] + ("B" if text[at] == "A" else "A") + text[at + 1:]


def jcs(value):
    return reader.evidence.rfc8785.dumps(value)


def reply_bytes(order, fill, remaining, client="fixture-client", extra=None, error=False):
    """The venue's create reply as the gateway keeps it: an outer envelope around a JSON text."""
    inner = dict(fill_count=fill, order_id=order, remaining_count=remaining, ts_ms=1797290880000)
    if client is not None:
        inner["client_order_id"] = client
    inner.update(extra or {})
    text = json.dumps(inner, separators=(",", ":"))
    return json.dumps(dict(isError=error, content=[dict(type="text", text=text)]), separators=(",", ":")).encode()


class KalshiVectorTests(unittest.TestCase):
    def setUp(self):
        self.fixture = paid.Fixture()

    def sign(self, record, hash_field, key=None):
        raw = jcs({k: v for k, v in record.items() if k not in (hash_field, "signature")})
        record[hash_field] = digest(raw)
        record["signature"] = "ed25519:" + b64url((key or self.fixture.key).sign(raw))

    def make(self, edit=None, route=ROUTE, order="fixture-venue-order", fill="0.00", remaining="2.00", note_key=None,
             receipt_id="test-receipt", link_key=None):
        """One answer with a Kalshi proof: the pack, the signed link and the proof, signed by the fixture key."""
        r = allowed_free(self.fixture, route_or_tool=route, receipt_id=receipt_id)
        r["metadata"].update(surface="mcp", tenant_id=TENANT)
        pack = paid.verified_not_evaluated_pack(self.fixture, r)
        receipt = pack["receipts"][0]
        common = dict(reader.ORDER_PROFILE, issuer=receipt["issuer"], issuer_kid=receipt["issuer_kid"])
        requested = dict(book_side="bid", count_contracts="2.00", limit_price_usd="0.0100",
                         client_order_id="fixture-client", requested_exchange_index=0)
        reported = dict(order_id=order, fill_count_contracts=fill, remaining_count_contracts=remaining,
                        venue_ts_ms=1797290880000, client_order_id="fixture-client")
        scope = dict(tenant=TENANT, account=ROW, creator="fixture-creator", connection_row=ROW, generation=7,
                     site="demo", service="kalshi", market="KXFIXTURE-26JAN01-B1", exchange_index=0)
        rid = receipt["receipt_id"]
        opening = dict(schema_version="satgate.kalshi_placement_opening.v1", salt=b64url(hashlib.sha256(b"salt").digest()),
                       parser_version="kalshi-create-v2-mcp.v1",
                       dispatch=dict(scope=scope, request_id="req-" + rid, attempt_id="att-" + rid),
                       params_sha256=digest(b"params"), result_b64=b64url(reply_bytes(order, fill, remaining)),
                       facts=dict(requested=requested, reported=reported))
        decision_hash, object_hash = digest(b"decision"), digest(b"object")
        link = dict(reader.LINK_PROFILE, issuer=receipt["issuer"], issuer_kid=receipt["issuer_kid"],
                    issued_at="2026-01-01T00:00:01Z", receipt_id="k1-link-" + rid, v1_receipt_id=rid,
                    v1_receipt_hash=receipt["receipt_hash"], decision_receipt_id="k1-" + rid,
                    decision_receipt_hash=decision_hash, decision_object_hash=object_hash)
        ctx = dict(opening=opening, facts_for_digest=None, link=link, note={}, parents={}, receipt=receipt)
        if edit:
            edit(ctx)
        self.sign(link, "receipt_hash", link_key)
        parents = dict(v1_receipt_id=rid, v1_receipt_hash=receipt["receipt_hash"], link_id=link["receipt_id"],
                       link_hash=link["receipt_hash"], decision_id="k1-" + rid, decision_hash=decision_hash,
                       decision_object_hash=object_hash)
        parents.update(ctx["parents"])
        note = dict(common, schema_version="satgate.kalshi_placement_note.v1", record_type="private_note",
                    kind="kalshi_placement", observed_at="2026-01-01T00:00:00Z", parents=parents,
                    attempt_id="att-" + rid, request_id="req-" + rid, opening_commitment=digest(jcs(opening)),
                    facts_sha256=digest(jcs(dict(salt=opening["salt"], facts=ctx["facts_for_digest"] or opening["facts"]))))
        note.update(ctx["note"])
        self.sign(note, "record_hash", note_key)
        return {"evidence_pack": pack, "order_link": link,
                "kalshi_order_proof": dict(state="recorded", note=note, opening=opening)}

    def check(self, value, jwks=None, strict=False, **kwargs):
        return reader.verify(value, self.fixture.jwks if jwks is None else jwks, now=NOW, allow_mock=True,
                             require_order=strict, **kwargs)

    def refused(self, value, code, jwks=None, strict=False):
        verdict = self.check(value, jwks, strict)
        self.assertEqual(verdict, dict(valid=False, reason_codes=[code]))


def proof(answer):
    return answer["kalshi_order_proof"]


class RecordedProof(KalshiVectorTests):
    def test_a_recorded_proof_names_its_order(self):
        answer = self.make()
        expected = dict(valid=True, public_pack_verified=True, private_order_receipts_verified=0,
                        order_link_verified=True, linked_decision_content_verified=False,
                        kalshi_order_proof_state="recorded", kalshi_order_proof_verified=True,
                        kalshi_order=dict(venue_order_id="fixture-venue-order", market="KXFIXTURE-26JAN01-B1",
                                          side="bid", price_usd="0.0100", count="2.00"),
                        kalshi_reported_at_placement=dict(fill_count_contracts="0.00", remaining_count_contracts="2.00",
                                                          venue_ts_ms=1797290880000),
                        kalshi_requested_terms_rest_on="issuer_signature", kalshi_placement_is_fill=False,
                        kalshi_order_limits=reader.KALSHI_LIMITS)
        self.assertEqual(self.check(answer), expected)
        self.assertEqual(self.check(answer, strict=True), expected)
        self.assertIn("not a fill", expected["kalshi_order_limits"])
        self.assertIn("issuer's signature", expected["kalshi_order_limits"])
        self.assertIn("rest on the same signature", expected["kalshi_order_limits"])

    def test_it_says_what_the_venue_reported(self):
        verdict = self.check(self.make(order="fixture-part-order", fill="1.00", remaining="1.00"))
        self.assertEqual(verdict["kalshi_order"]["venue_order_id"], "fixture-part-order")
        self.assertEqual(verdict["kalshi_reported_at_placement"]["fill_count_contracts"], "1.00")
        self.assertIs(verdict["kalshi_placement_is_fill"], False)

    def test_the_answer_may_be_wrapped_like_any_other(self):
        answer = self.make()
        result = dict(structuredContent=answer, content=[dict(type="text", text="Receipt found.")])
        for wrapped in (result, dict(jsonrpc="2.0", id=7, result=result)):
            self.assertEqual(self.check(wrapped), self.check(answer))

    def test_the_cli_of_both_checkers(self):
        answer = self.make()
        with tempfile.TemporaryDirectory() as tmp:
            source, jwks = Path(tmp) / "answer.json", Path(tmp) / "jwks.json"
            source.write_text(json.dumps(dict(jsonrpc="2.0", id=7, result={"structuredContent": answer})))
            jwks.write_text(json.dumps(self.fixture.jwks))
            for cli, flags in [("demo/verify_evidence_pack.py", ["--agent-receipt", "--allow-mock"]),
                               ("tools/verify_agent_receipt.py", [])]:
                with self.subTest(cli=cli):
                    args = [sys.executable, "-B", str(ROOT / cli), str(source), *flags, "--jwks-file", str(jwks),
                            "--require-order", "--now", NOW]
                    result = subprocess.run(args, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    out = json.loads(result.stdout)
                    self.assertEqual(out["kalshi_order"]["venue_order_id"], "fixture-venue-order")
                    self.assertEqual(out["kalshi_order_proof_state"], "recorded")
                    # A repeated name is refused anywhere, also inside the proof.
                    good = source.read_text()
                    for doc in (good.replace('"kind": "kalshi_placement"', '"kind": "kalshi_placement", "kind": "x"'),
                                good.replace('"book_side": "bid"', '"book_side": "bid", "BOOK_SIDE": "ask"'),
                                good.replace('"state": "recorded"', '"state": "recorded", "state": "no_proof_held"')):
                        self.assertNotEqual(doc, good)
                        source.write_text(doc)
                        self.assertEqual(subprocess.run(args, capture_output=True, text=True).returncode, 1)
                    source.write_text(good)

    def test_the_reply_bytes_are_read_again(self):
        def reply(raw, **reported):
            """Put these reply bytes in the opening, and the facts that agree with them if given."""
            def edit(ctx):
                ctx["opening"]["result_b64"] = b64url(raw)
                facts = ctx["opening"]["facts"]["reported"]
                for name, value in reported.items():
                    facts.pop(name, None) if value is None else facts.update({name: value})
            return edit
        ok = dict(order="fixture-venue-order", fill="0.00", remaining="2.00")
        dup_inner = ('{"order_id":"fixture-venue-order","order_id":"fixture-venue-order","fill_count":"0.00",'
                     '"remaining_count":"2.00","ts_ms":1797290880000,"client_order_id":"fixture-client"}')
        cases = {
            "an error reply": reply(reply_bytes(**ok, error=True)),
            "a repeated name in the reply text": reply(json.dumps(dict(isError=False, content=[dict(type="text", text=dup_inner)])).encode()),
            "a repeated name in the envelope": reply(reply_bytes(**ok).replace(b'{"isError":false', b'{"isError":false,"isError":false', 1)),
            "a case twin in the reply text": reply(json.dumps(dict(isError=False, content=[dict(
                type="text", text=dup_inner.replace('"order_id":"fixture-venue-order","order_id"', '"order_id":"fixture-venue-order","ORDER_ID"'))])).encode()),
            "a credential name in the reply": reply(reply_bytes(**ok, extra=dict(api_token="x"))),
            "a credential in an order id": reply(reply_bytes("sgcap_fixture", "0.00", "2.00"), order_id="sgcap_fixture"),
            "more filled than asked": reply(reply_bytes("fixture-venue-order", "2.00", "2.00"),
                                            fill_count_contracts="2.00", remaining_count_contracts="2.00"),
            "a client id that is not the request's": reply(reply_bytes(**ok, client="fixture-other-client"),
                                                           client_order_id="fixture-other-client"),
            "an order id that is the client id": reply(reply_bytes("fixture-client", "0.00", "2.00", client=None),
                                                       order_id="fixture-client", client_order_id=None),
            "a count with one decimal": reply(reply_bytes("fixture-venue-order", "0.0", "2.00"), fill_count_contracts="0.0"),
            "another order id than the facts": reply(reply_bytes("fixture-other", "0.00", "2.00")),
            "an empty reply": reply(b""),
            "a reply that is too long": reply(reply_bytes(**ok, extra=dict(pad="x" * 17000))),
        }
        self.assertTrue(self.check(self.make(edit=reply(reply_bytes(**ok))))["valid"])
        for name, edit in cases.items():
            with self.subTest(name):
                self.refused(self.make(edit=edit), "kalshi_facts_mismatch")

    def test_changes_after_signing_are_refused(self):
        def note(**kw):
            return lambda a: proof(a)["note"].update(**kw)

        def opening(path, **kw):
            def change(a):
                node = proof(a)["opening"]
                for step in path:
                    node = node[step]
                node.update(**kw)
            return change
        changes = {
            "note signature": (lambda a: proof(a)["note"].update(signature=flip(proof(a)["note"]["signature"])), "invalid_signature"),
            "note observed_at": (note(observed_at="2026-01-01T00:00:00.5Z"), "kalshi_note_hash_mismatch"),
            "note commitment": (note(opening_commitment=digest(b"other")), "kalshi_note_hash_mismatch"),
            "note facts digest": (note(facts_sha256=digest(b"other")), "kalshi_note_hash_mismatch"),
            "note parent": (lambda a: proof(a)["note"]["parents"].update(v1_receipt_id="other-receipt"), "kalshi_note_hash_mismatch"),
            "note extra member": (note(extra="x"), "invalid_kalshi_note"),
            "note schema": (note(kind="other"), "invalid_kalshi_note"),
            "opening price": (opening(["facts", "requested"], limit_price_usd="0.0900"), "kalshi_commitment_mismatch"),
            "opening count": (opening(["facts", "requested"], count_contracts="9.00"), "kalshi_commitment_mismatch"),
            "opening order id": (opening(["facts", "reported"], order_id="fixture-other"), "kalshi_commitment_mismatch"),
            "opening market": (opening(["dispatch", "scope"], market="KXOTHER-1"), "kalshi_commitment_mismatch"),
            "opening salt": (opening([], salt=b64url(b"x" * 32)), "kalshi_commitment_mismatch"),
            "opening extra member": (opening([], extra="x"), "invalid_kalshi_opening"),
            "state no_proof_held with a note": (lambda a: proof(a).update(state="no_proof_held"), "invalid_kalshi_member"),
            "no opening": (lambda a: proof(a).pop("opening"), "invalid_kalshi_member"),
            "link signature": (lambda a: a["order_link"].update(signature=flip(a["order_link"]["signature"])), "invalid_signature"),
            "link of another receipt": (lambda a: a["order_link"].update(v1_receipt_id="other-receipt"), "link_parent_mismatch"),
            "link removed": (lambda a: a.pop("order_link"), "missing_order_artifacts"),
            "unknown member": (lambda a: a.update(extra={}), "invalid_input"),
            "pack changed": (lambda a: a["evidence_pack"]["receipts"][0].update(decision_reason="budget_exhausted"), "invalid_public_pack"),
        }
        good = self.make()
        self.assertTrue(self.check(good)["valid"])
        for name, (change, code) in sorted(changes.items()):
            with self.subTest(name):
                changed = copy.deepcopy(good)
                change(changed)
                self.refused(changed, code)

    def test_a_signed_proof_that_does_not_add_up_is_refused(self):
        def other_facts(ctx):
            ctx["opening"]["facts"]["reported"]["order_id"] = "fixture-other"

        def facts_not_the_openings(ctx):
            ctx["facts_for_digest"] = copy.deepcopy(ctx["opening"]["facts"])
            ctx["opening"]["facts"]["requested"]["limit_price_usd"] = "0.0900"

        def scope(**kw):
            return lambda ctx: ctx["opening"]["dispatch"]["scope"].update(**kw)

        def requested(**kw):
            return lambda ctx: ctx["opening"]["facts"]["requested"].update(**kw)

        def opening(**kw):
            return lambda ctx: ctx["opening"].update(**kw)

        def no_side(ctx):
            del ctx["opening"]["facts"]["requested"]["book_side"]

        def dispatch(**kw):
            return lambda ctx: ctx["opening"]["dispatch"].update(**kw)

        def note(**kw):
            return lambda ctx: ctx["note"].update(**kw)

        def parents(**kw):
            return lambda ctx: ctx["parents"].update(**kw)

        def link(**kw):
            return lambda ctx: ctx["link"].update(**kw)

        cases = {
            "reported facts that are not the reply": (other_facts, "kalshi_facts_mismatch"),
            "signed facts that are not the opening's": (facts_not_the_openings, "kalshi_facts_mismatch"),
            "a commitment to other bytes": (note(opening_commitment=digest(b"other")), "kalshi_commitment_mismatch"),
            "a scope of another tenant": (scope(tenant="a0000000-0000-4000-8000-0000000000ff"), "invalid_kalshi_opening"),
            "a scope tenant that is not a uuid": (scope(tenant="tenant"), "invalid_kalshi_opening"),
            "an account that is no id": (scope(account="two words"), "invalid_kalshi_opening"),
            "a site that is neither demo nor live": (scope(site="paper"), "invalid_kalshi_opening"),
            "a combo market": (scope(market="KXMVE-1"), "invalid_kalshi_opening"),
            "a creator that looks like a credential": (scope(creator="sgcap_abc"), "invalid_kalshi_opening"),
            "a request with no side": (no_side, "invalid_kalshi_opening"),
            "a side that is not bid or ask": (requested(book_side="buy"), "invalid_kalshi_opening"),
            "a price of zero": (requested(limit_price_usd="0.0000"), "invalid_kalshi_opening"),
            "a price of one": (requested(limit_price_usd="1.0000"), "invalid_kalshi_opening"),
            "a count of zero": (requested(count_contracts="0"), "invalid_kalshi_opening"),
            "a request for another exchange": (requested(requested_exchange_index=4), "invalid_kalshi_opening"),
            "another parser": (opening(parser_version="other.v1"), "invalid_kalshi_opening"),
            "another opening schema": (opening(schema_version="other.v1"), "invalid_kalshi_opening"),
            "a salt of the wrong length": (opening(salt="AAAA"), "invalid_kalshi_opening"),
            "a params digest that is not one": (opening(params_sha256="params"), "invalid_kalshi_opening"),
            "an attempt of another note": (dispatch(attempt_id="att-other"), "invalid_kalshi_opening"),
            "a request of another note": (dispatch(request_id="req-other"), "invalid_kalshi_opening"),
            "a scope with another member": (scope(extra=1), "invalid_kalshi_opening"),
            "a dispatch with another member": (dispatch(extra=1), "invalid_kalshi_opening"),
            "facts with another member": (lambda ctx: ctx["opening"]["facts"].update(extra=1), "invalid_kalshi_opening"),
            "a request with another member": (requested(time_in_force="good_till_canceled"), "invalid_kalshi_opening"),
            "a nil connection row": (lambda ctx: ctx["opening"]["dispatch"]["scope"].update(
                account="00000000-0000-0000-0000-000000000000", connection_row="00000000-0000-0000-0000-000000000000"),
                "invalid_kalshi_opening"),
            "a connection row in capitals": (lambda ctx: ctx["opening"]["dispatch"]["scope"].update(
                account=ROW.upper(), connection_row=ROW.upper()), "invalid_kalshi_opening"),
            "a generation of zero": (scope(generation=0), "invalid_kalshi_opening"),
            "a generation that is a string": (scope(generation="7"), "invalid_kalshi_opening"),
            "a generation that is a boolean": (scope(generation=True), "invalid_kalshi_opening"),
            "a note whose parents have another member": (parents(extra="x"), "invalid_kalshi_note"),
            "a note of another issuer": (note(issuer=OTHER), "invalid_kalshi_note"),
            "a note of another key id": (note(issuer_kid="other-key"), "invalid_kalshi_note"),
            "a note from the future": (note(observed_at="2026-06-01T00:00:00Z"), "invalid_kalshi_note"),
            "a note with an odd id": (note(attempt_id="a b"), "invalid_kalshi_note"),
            "a note of another receipt": (parents(v1_receipt_id="other-receipt"), "kalshi_parent_mismatch"),
            "a note of another receipt hash": (parents(v1_receipt_hash=digest(b"other")), "kalshi_parent_mismatch"),
            "a note naming another link": (parents(link_hash=digest(b"another link")), "kalshi_parent_mismatch"),
            "a note naming another link id": (parents(link_id="k1-link-another"), "kalshi_parent_mismatch"),
            "a note naming another decision": (parents(decision_hash=digest(b"another decision")), "kalshi_parent_mismatch"),
            "a note naming another decision id": (parents(decision_id="k1-another"), "kalshi_parent_mismatch"),
            "a note naming another decision object": (parents(decision_object_hash=digest(b"another object")), "kalshi_parent_mismatch"),
            "a link made before its receipt": (link(issued_at="2025-12-31T23:59:59Z"), "kalshi_parent_mismatch"),
            "a link from the future": (link(issued_at="2026-01-02T00:05:01Z"), "kalshi_parent_mismatch"),
            "a link of another receipt hash": (link(v1_receipt_hash=digest(b"other")), "link_parent_mismatch"),
            "a link of another issuer": (link(issuer=OTHER), "issuer_mismatch"),
        }
        self.assertTrue(self.check(self.make(edit=lambda ctx: None))["valid"])
        for name, (edit, code) in cases.items():
            with self.subTest(name):
                self.refused(self.make(edit=edit), code)

    def test_what_may_differ_is_accepted(self):
        # The account and the connection are two fields; the clocks of signer and reader may be five minutes apart.
        for name, edit in {
            "an account that is not the connection":
                lambda ctx: ctx["opening"]["dispatch"]["scope"].update(account="other-account"),
            "a link five minutes ahead": lambda ctx: ctx["link"].update(issued_at="2026-01-02T00:05:00Z"),
            "a note five minutes ahead": lambda ctx: ctx["note"].update(observed_at="2026-01-02T00:05:00Z"),
        }.items():
            with self.subTest(name):
                verdict = self.check(self.make(edit=edit), strict=True)
                self.assertIs(verdict.get("kalshi_order_proof_verified"), True, verdict)

    def test_an_envelope_with_an_error_and_a_result_is_refused(self):
        recorded = self.make()
        plain = {k: v for k, v in recorded.items() if k != "kalshi_order_proof"}
        for member in (recorded["kalshi_order_proof"], dict(state="no_proof_held")):
            result = dict(structuredContent=dict(plain, kalshi_order_proof=member))
            envelope = dict(jsonrpc="2.0", id=7, result=result)
            self.assertTrue(self.check(envelope)["valid"])
            self.refused(dict(envelope, error=dict(code=-32000, message="failed")), "invalid_input")
        # An answer without the member gets what it always got.
        old = dict(jsonrpc="2.0", id=7, result=dict(structuredContent=plain), error=dict(code=-32000, message="failed"))
        self.assertEqual(self.check(old), self.check(plain))

    def test_a_link_that_names_another_decision(self):
        # Link and note are each signed and valid, and disagree on the decision.
        answer = self.make()
        answer["order_link"]["decision_receipt_hash"] = digest(b"another decision")
        self.sign(answer["order_link"], "receipt_hash")
        self.refused(answer, "kalshi_parent_mismatch")

    def test_the_note_is_checked_against_the_given_keys_only(self):
        other = paid.Fixture()
        # Pack and link by the trusted key, the note by another key under the same key id.
        self.refused(self.make(note_key=other.key), "invalid_signature")
        answer = self.make()
        self.refused(answer, "invalid_public_pack", jwks=other.jwks)
        self.refused(answer, "invalid_public_pack", jwks=dict(keys=[]))
        self.refused(answer, "invalid_public_pack", jwks=dict())

    def test_the_link_and_the_note_are_signed_by_one_key_id(self):
        other = paid.Fixture()
        both = dict(keys=self.fixture.jwks["keys"] + [dict(other.jwks["keys"][0], kid="other-key")])
        answer = self.make(edit=lambda ctx: ctx["link"].update(issuer_kid="other-key"), link_key=other.key)
        self.refused(answer, "kalshi_parent_mismatch", jwks=both)
        plain = self.make()
        self.assertTrue(self.check(plain, jwks=both)["valid"])

    def test_the_proof_of_another_receipt_is_refused(self):
        first, second = self.make(), self.make(order="fixture-other-order", receipt_id="other-receipt")
        self.assertTrue(self.check(second)["valid"])
        proof_only = copy.deepcopy(first)
        proof_only["kalshi_order_proof"] = second["kalshi_order_proof"]
        self.refused(proof_only, "kalshi_parent_mismatch")
        with_link = copy.deepcopy(proof_only)
        with_link["order_link"] = second["order_link"]
        self.refused(with_link, "link_parent_mismatch")
        with_pack = copy.deepcopy(first)
        with_pack["evidence_pack"] = second["evidence_pack"]
        self.refused(with_pack, "link_parent_mismatch")

    def test_only_a_receipt_of_a_kalshi_order_call(self):
        self.refused(self.make(route="mcp:tools/call:place_crypto_order"), "invalid_order_parent")
        parent = self.make()
        parent["evidence_pack"]["receipts"][0]["metadata"]["surface"] = "http"
        self.assertFalse(self.check(parent)["valid"])


class SecondLayout(KalshiVectorTests):
    V1 = ("satgate.kalshi_placement_opening.v1", "kalshi-create-v2-mcp.v1")
    V2 = ("satgate.kalshi_placement_opening.v2", "kalshi-create-v2-mcp.v2")

    def vector(self, *, pair=V2, scope_index=0, requested_index=0, reply_fields=None, reported_fields=None,
               fill="1.00", transform_reply=lambda raw: raw, edit=None):
        remaining = "0.00" if fill == "2.00" else "1.00"

        def set_opening(ctx):
            opening = ctx["opening"]
            opening["schema_version"], opening["parser_version"] = pair
            scope = opening["dispatch"]["scope"]
            scope["account"] = "fixture-account"
            requested = opening["facts"]["requested"]
            for record, field, index in ((scope, "exchange_index", scope_index),
                                         (requested, "requested_exchange_index", requested_index)):
                if index is ...:
                    del record[field]
                else:
                    record[field] = index
            fields = reply_fields or {}
            raw = reply_bytes("fixture-venue-order", fill, remaining, extra=fields)
            opening["result_b64"] = b64url(transform_reply(raw))
            report = {name + "_usd": fields[name] for name in ("average_fill_price", "average_fee_paid")
                      if name in fields}
            opening["facts"]["reported"].update(report if reported_fields is None else reported_fields)
            if edit is not None:
                edit(ctx)
        return self.make(edit=set_opening, fill=fill, remaining=remaining)

    def test_exact_layout_pairs_even_for_legacy_content(self):
        self.assertTrue(self.check(self.vector(pair=self.V1, requested_index=...))["valid"])
        self.assertTrue(self.check(self.vector(pair=self.V2))["valid"])
        for pair in ((self.V2[0], self.V1[1]), (self.V1[0], self.V2[1]), (self.V2[0], "other"),
                     ("other", self.V2[1]), ("other", "other")):
            with self.subTest(pair=pair):
                self.refused(self.vector(pair=pair), "invalid_kalshi_opening")

    def test_exchange_member_presence_and_value(self):
        for index in (..., 0, 7, 1000):
            with self.subTest(index=index):
                baseline = self.check(self.vector(pair=self.V1), strict=True)
                verdict = self.check(self.vector(scope_index=index, requested_index=index), strict=True)
                if index is not ...:
                    baseline["kalshi_order"]["requested_exchange_index"] = index
                self.assertEqual(verdict, baseline)
        for scope_index, requested_index in ((..., 0), (0, ...), (7, ...), (0, 7), (7, 0), (..., None),
                                             (None, None), (False, 0), (0, False), (7.0, 7), (7, 7.0),
                                             (-1, 0), (1001, 1001), ("0", "0")):
            with self.subTest(scope=scope_index, requested=requested_index):
                self.refused(self.vector(scope_index=scope_index, requested_index=requested_index),
                             "invalid_kalshi_opening")
        self.refused(self.vector(pair=self.V1, scope_index=..., requested_index=...), "invalid_kalshi_opening")

    def test_averages_are_optional_exact_strings_even_when_no_exchange_was_named(self):
        for price, fee, fill, index in (("0.5600", "0.0000", "2.00", 0), ("1.000000", "0.0", "1.00", ...),
                                         ("0.000001", "1.0", "0.01", 1000)):
            with self.subTest(price=price, fee=fee, fill=fill, index=index):
                fields = dict(average_fill_price=price, average_fee_paid=fee)
                baseline = self.check(self.vector(fill=fill, scope_index=index, requested_index=index), strict=True)
                baseline["kalshi_reported_at_placement"].update(average_fill_price_usd=price, average_fee_paid_usd=fee)
                self.assertEqual(self.check(self.vector(fill=fill, scope_index=index, requested_index=index,
                                                        reply_fields=fields), strict=True), baseline)

    def test_averages_require_both_reply_members_and_a_positive_fill(self):
        both = dict(average_fill_price="0.5600", average_fee_paid="0.0120")
        for fields, fill, pair in ((both, "0.00", self.V2), (both, "1.00", self.V1),
                                    (dict(both, extra=0), "1.00", self.V2), (dict(extra=0), "1.00", self.V2),
                                    (dict(average_fill_price="0.5600"), "1.00", self.V2),
                                    (dict(average_fee_paid="0.0120"), "1.00", self.V2)):
            with self.subTest(fields=fields, fill=fill, pair=pair):
                self.refused(self.vector(pair=pair, reply_fields=fields, fill=fill), "kalshi_facts_mismatch")
        for name in both:
            for bad in (None, 0, 0.5, True, [], {}, "0", "1", "0.", ".5", "00.5", "0.1234567",
                        "1.0000000", "1.000001", "2.0", "+0.5", "-0.5", "5e-1", "0.5 ", "0.5\n", "0.５"):
                with self.subTest(name=name, bad=bad):
                    self.refused(self.vector(reply_fields=dict(both, **{name: bad})), "kalshi_facts_mismatch")

    def test_averages_are_reprojected_and_duplicate_names_are_refused(self):
        both = dict(average_fill_price="0.5600", average_fee_paid="0.0120")
        for reply, reported in ((both, dict(average_fill_price_usd="0.56", average_fee_paid_usd="0.0120")),
                                (both, dict(average_fill_price_usd="0.5600")), (both, {}),
                                ({}, dict(average_fill_price_usd="0.5600", average_fee_paid_usd="0.0120"))):
            with self.subTest(reply=reply, reported=reported):
                self.refused(self.vector(reply_fields=reply, reported_fields=reported), "kalshi_facts_mismatch")
        for name in ("average_fill_price", "AVERAGE_FILL_PRICE"):
            def duplicate(raw):
                outer = json.loads(raw)
                outer["content"][0]["text"] = '{"' + name + '":"0.5600",' + outer["content"][0]["text"][1:]
                return json.dumps(outer).encode()
            with self.subTest(name=name):
                self.refused(self.vector(reply_fields=both, transform_reply=duplicate), "kalshi_facts_mismatch")

    def test_link_and_unsigned_envelope_rules_still_apply(self):
        self.refused(self.vector(edit=lambda ctx: ctx["link"].update(issued_at="2026-01-02T00:05:01Z")),
                     "kalshi_parent_mismatch")
        answer = self.vector()
        self.refused(dict(jsonrpc="2.0", result=answer, error={}), "invalid_input")
        answer["kalshi_order_proof"] = dict(state="no_proof_held")
        verdict = self.check(answer)
        self.assertIs(verdict["kalshi_order_proof_verified"], False)
        self.assertNotIn("kalshi_order", verdict)
        self.assertNotIn("kalshi_reported_at_placement", verdict)

    def test_both_clis_bound_the_answer_read_in_bytes(self):
        both = dict(average_fill_price="0.5600", average_fee_paid="0.0120")
        raw = json.dumps(self.vector(reply_fields=both), ensure_ascii=False).encode()
        # Non-ASCII in unsigned envelope text distinguishes a byte limit from a character limit.
        raw = b'{"structuredContent":' + raw + b',"content":[{"type":"text","text":"\xc3\xa9"}]}'
        at_limit = raw.ljust(4 * 1024 * 1024, b" ")
        with tempfile.TemporaryDirectory() as tmp:
            source, jwks = Path(tmp) / "answer.json", Path(tmp) / "jwks.json"
            jwks.write_text(json.dumps(self.fixture.jwks))
            for cli, flags in (("demo/verify_evidence_pack.py", ["--agent-receipt"]), ("tools/verify_agent_receipt.py", [])):
                for from_stdin in (False, True):
                    for payload, code in ((at_limit, 0), (at_limit + b" ", 1)):
                        with self.subTest(cli=cli, from_stdin=from_stdin, size=len(payload)):
                            source.write_bytes(payload)
                            args = [sys.executable, "-B", str(ROOT / cli), "-" if from_stdin else str(source),
                                    *flags, "--now", NOW, "--require-order", "--jwks-file", str(jwks)]
                            result = subprocess.run(args, input=payload if from_stdin else None, capture_output=True)
                            self.assertEqual(result.returncode, code, (result.stdout, result.stderr))
                            self.assertEqual(result.stderr, b"")
                            out = json.loads(result.stdout)
                            if code == 0:
                                self.assertEqual(out, self.check(json.loads(raw), strict=True))
                            else:
                                self.assertEqual(out, dict(valid=False, reason_codes=["invalid_input"]))


class NoProofHeld(KalshiVectorTests):
    def held_nothing(self, **kwargs):
        answer = self.make(**kwargs)
        answer["kalshi_order_proof"] = dict(state="no_proof_held")
        return answer

    def test_no_proof_held_says_that_it_does_not_show_whether_an_order_was_placed(self):
        answer = self.held_nothing()
        verdict = self.check(answer)
        self.assertEqual(verdict, dict(valid=True, public_pack_verified=True, private_order_receipts_verified=0,
                                       order_link_verified=True, linked_decision_content_verified=False,
                                       kalshi_order_proof_state="no_proof_held", kalshi_order_proof_verified=False,
                                       kalshi_no_proof_shows_no_order=False,
                                       kalshi_order_note="This answer includes no order proof. That does not show "
                                                         "whether an order was placed."))
        self.assertNotIn("kalshi_order", verdict)
        del answer["order_link"]
        self.assertEqual(self.check(answer)["kalshi_order_proof_state"], "no_proof_held")

    def test_no_proof_held_is_never_enough_for_require_order(self):
        answer = self.held_nothing()
        self.refused(answer, "missing_order_artifacts", strict=True)
        del answer["order_link"]
        self.refused(answer, "missing_order_artifacts", strict=True)

    def test_no_proof_held_checks_nothing_more(self):
        # Whatever else is in the answer is judged as it was before the member existed.
        answer = self.held_nothing()
        answer["order_link"]["signature"] = "corrupted"
        self.refused(answer, "invalid_input")
        plain = dict(evidence_pack=answer["evidence_pack"], kalshi_order_proof=dict(state="no_proof_held"))
        self.assertTrue(self.check(plain)["valid"])

    def test_none_is_not_a_state(self):
        # The state was called none in a draft. Nothing was released with it, and it is refused like any other word.
        for answer in (self.held_nothing(), self.make()):
            answer["kalshi_order_proof"] = dict(state="none")
            self.refused(answer, "invalid_kalshi_member")
            self.refused(answer, "invalid_kalshi_member", strict=True)

    def test_any_other_state_member_or_shape_is_refused(self):
        good = self.make()
        shapes = [dict(state="pending"), dict(state="Recorded"), dict(state="none"), dict(state="None"),
                  dict(state="NO_PROOF_HELD"), dict(state="no proof held"), dict(state=""), dict(state=None),
                  dict(state=["no_proof_held"]), dict(state="no_proof_held", note={}),
                  dict(state="no_proof_held", extra=1), dict(), dict(state="recorded"),
                  dict(state="recorded", note=proof(good)["note"]),
                  dict(state="recorded", note=proof(good)["note"], opening=proof(good)["opening"], extra=1),
                  dict(state="pending", note=proof(good)["note"], opening=proof(good)["opening"]),
                  dict(state="Recorded", note=proof(good)["note"], opening=proof(good)["opening"]),
                  dict(state="none", note=proof(good)["note"], opening=proof(good)["opening"]),
                  dict(state="no_proof_held", note=proof(good)["note"], opening=proof(good)["opening"]),
                  "no_proof_held", ["no_proof_held"], None, 1, True]
        for shape in shapes:
            with self.subTest(shape=repr(shape)[:60]):
                answer = copy.deepcopy(good)
                answer["kalshi_order_proof"] = shape
                self.refused(answer, "invalid_kalshi_member")
        for member in ("kalshi_order_proofs", "Kalshi_Order_Proof", "kalshi_order_receipts", "kalshi_fill_proof"):
            answer = copy.deepcopy(good)
            answer[member] = answer.pop("kalshi_order_proof")
            self.refused(answer, "invalid_input")


class WhatItReplaces(KalshiVectorTests):
    def test_require_order_takes_a_recorded_proof_in_place_of_the_journal(self):
        answer = self.make()
        self.assertTrue(self.check(answer, strict=True)["valid"])
        del answer["order_link"]
        self.refused(answer, "missing_order_artifacts", strict=True)
        self.refused(answer, "missing_order_artifacts")

    def test_a_recorded_proof_needs_the_link_without_the_flag_too(self):
        answer = self.make()
        del answer["order_link"]
        self.refused(answer, "missing_order_artifacts")

    def test_an_answer_with_both_kinds_is_refused(self):
        robinhood = KalshiRobinhoodPair.order(self)
        for state_member in (self.make()["kalshi_order_proof"], dict(state="no_proof_held")):
            answer = self.make()
            answer["kalshi_order_proof"] = state_member
            answer["private_order_receipts"] = robinhood
            for strict in (False, True):
                self.refused(answer, "conflicting_order_kinds", strict=strict)
        answer = self.make()
        answer["private_order_receipts"] = []
        self.refused(answer, "invalid_order_chain")

    def test_no_proof_is_what_it_was(self):
        answer = self.make()
        del answer["kalshi_order_proof"]
        self.assertEqual(self.check(answer), dict(valid=True, public_pack_verified=True,
                                                  private_order_receipts_verified=0, order_link_verified=True,
                                                  linked_decision_content_verified=False))
        self.refused(answer, "missing_order_artifacts", strict=True)


class KalshiRobinhoodPair:
    """A signed journal record for the same receipt, as the old checker reads it."""

    @staticmethod
    def order(case):
        answer = case.make()
        receipt = answer["evidence_pack"]["receipts"][0]
        record = dict(reader.ORDER_PROFILE, evidence_pack_id=receipt["evidence_pack_id"], receipt_id=receipt["receipt_id"],
                      receipt_hash=receipt["receipt_hash"], issuer=receipt["issuer"], issuer_kid=receipt["issuer_kid"],
                      issued_at=receipt["issued_at"], observed_at=receipt["issued_at"], venue="robinhood",
                      instrument_kind="crypto", operation="place", instrument="BTC", side="buy", amount_usd="12.50",
                      amount_basis="requested_usd", broker_order_id="fixture-number", broker_number_state="present",
                      state="acknowledged")
        payload = jcs(record)
        message = b"satgate.order_receipt.v1\x00" + b"" + b"\x00" + payload
        sig = case.fixture.key.sign(message)
        return [dict(canonical=base64.b64encode(payload).decode(), hash=reader.decision.digest(message + sig),
                     signature=base64.b64encode(sig).decode())]


class TheOldAnswersAreUnchanged(unittest.TestCase):
    """Answers without the member get the same result and the same text as before the member existed."""

    def setUp(self):
        self.fixture = paid.Fixture()

    def run_cli(self, text, *flags):
        with tempfile.TemporaryDirectory() as tmp:
            source, jwks = Path(tmp) / "answer.json", Path(tmp) / "jwks.json"
            source.write_text(text)
            jwks.write_text(json.dumps(self.fixture.jwks))
            args = [sys.executable, "-B", str(ROOT / "tools/verify_agent_receipt.py"), str(source), "--jwks-file",
                    str(jwks), "--now", NOW, *flags]
            done = subprocess.run(args, capture_output=True, text=True)
            return done.returncode, done.stdout, done.stderr

    def test_the_text_of_the_old_answers(self):
        r = allowed_free(self.fixture, route_or_tool="mcp:tools/call:place_crypto_order")
        r["metadata"]["surface"] = "mcp"
        pack = paid.verified_not_evaluated_pack(self.fixture, r)
        pack_only = json.dumps(dict(evidence_pack=pack))
        accepted = ('{\n  "linked_decision_content_verified": false,\n  "order_link_verified": false,\n'
                    '  "private_order_receipts_verified": 0,\n  "public_pack_verified": true,\n  "valid": true\n}\n')
        self.assertEqual(self.run_cli(pack_only), (0, accepted, ""))
        refused_missing = '{\n  "reason_codes": [\n    "missing_order_artifacts"\n  ],\n  "valid": false\n}\n'
        self.assertEqual(self.run_cli(pack_only, "--require-order"), (1, refused_missing, ""))
        refused_input = '{\n  "reason_codes": [\n    "invalid_input"\n  ],\n  "valid": false\n}\n'
        for text in ('{"evidence_pack":{},"evidence_pack":{}}', json.dumps(dict(evidence_pack=pack, other={})),
                     json.dumps(dict(evidence_pack=pack, kalshi_order_proof_x={})), "[]", ""):
            self.assertEqual(self.run_cli(text), (1, refused_input, ""), text[:40])


if __name__ == "__main__":
    unittest.main()
