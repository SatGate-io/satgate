"""What a held receipt may carry, and an allowed one that counts against dollar limits.

A held receipt is a closed list of names, signed and unsigned part alike. An
allowed receipt that reads no credit balance may carry the owner's dollar
limits, in the one form the gateway writes. A value of the wrong JSON type is
an answer, never a traceback. Synthetic keys only. Run:
  python -B -m unittest discover -s tools -p 'test_held_receipt_names.py' -v
"""
from concurrent.futures import ThreadPoolExecutor
import copy
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import test_checker_contradictions as contradictions
import test_every_action_receipts as ea
import test_order_controls_receipts as controls
import test_paid_rail as paid
import test_receipt_record as records
import test_unavailable_check_receipts as unavailable
import test_x402_rail as x402

ROOT = Path(__file__).resolve().parents[1]
APPROVAL = "apr_0123456789abcdef01234567"
# Names that say something about money or a decision, and one nobody uses.
CLAIMS = ("cost", "cost_usd", "price", "amount", "dollar_amount", "total_spend", "daily_spend", "window_total",
          "budget_used", "credits_used", "budget_limit_usd", "owner_decision", "zz_invented")
VALUES = ("12.01", None, "", 0, False, [], {})
# Every name the gateway can write on a hold, beside what the fixture already has.
WHOLE_HOLD = {
    "receipt": {
        "argument_field": "dollar_amount", "event_history_ref": "https://issuer.example/synthetic-proof",
        "evidence_access_id": "synthetic", "issuer_trusted": True, "jwks_url": "https://issuer.example/jwks.json",
        "schema_url": "https://issuer.example/schema.json", "timestamp": "2026-01-01T00:00:00Z",
        "trust_anchor": "issuer_jwks", "verify_url": "https://issuer.example/verify",
    },
    "authority": {
        "budget_id_hash": "sha256:b", "budget_subject_hash": "sha256:s", "delegation_budget": 5, "delegation_depth": 1,
        "parent_token_id_hash": "sha256:p", "token_id_hash": records.KEY,
    },
    "metadata": {
        "mcp_house_connection": 7, "mcp_jsonrpc_id_raw": "7", "mcp_upstream_id": "upstream", "method": "POST",
        "path": "/synthetic/path", "surface": "mcp",
    },
    "policy": {name: "synthetic" for name in (
        "hash", "id", "name", "policy_decision_mode", "policy_effective_hash", "policy_id_hash", "policy_source",
        "policy_version_hash", "route_or_tool", "version")},
}
# The parts that make up the sound shapes: which argument, which connection, whose key.
SOUND_SHAPES = {
    "minimal": {},
    "argument": {"receipt": ["argument_field"]},
    "call id": {"metadata": ["mcp_jsonrpc_id_raw"]},
    "connection": {"metadata": ["mcp_upstream_id", "mcp_house_connection"]},
    "delegated key": {"authority": ["delegation_depth", "delegation_budget", "parent_token_id_hash"]},
    "budget named": {"authority": ["budget_id_hash", "budget_subject_hash"]},
    **{part: {part: list(names)} for part, names in WHOLE_HOLD.items()},
    "everything": {part: list(names) for part, names in WHOLE_HOLD.items()},
}
LIMIT = {"window": "day", "limit": "300", "window_total": "12.01"}
SINGLE = {"spend_window": "day", "spend_limit": "300", "spend_window_total": "12.01"}
WRITTEN = {
    "the single fields alone": SINGLE,
    "one limit": {**SINGLE, "spend_limits": [LIMIT]},
    "several": {**SINGLE, "spend_limits": [LIMIT, {**LIMIT, "window": "week", "limit": "1000.50"}]},
    "shared": {**SINGLE, "spend_shared": True, "spend_limits": [{**LIMIT, "shared": True}]},
    "by symbol": {**SINGLE, "spend_symbol": "BRK.B", "spend_limits": [LIMIT]},
    "by count": {**SINGLE, "spend_unit": "USD", "spend_counts": "order_max_cost",
                 "spend_limits": [{**LIMIT, "unit": "USD", "counts": "order_max_cost"}]},
    "the most there can be": {**SINGLE, "spend_limits": [LIMIT] * 8},
    "the longest amount": {**SINGLE, "spend_limits": [{**LIMIT, "limit": "9" * 40}]},
}


def one(**change):
    return {**SINGLE, "spend_limits": [{**LIMIT, **change}]}


def without(value, name):
    return {k: v for k, v in value.items() if k != name}


CHANGED = {
    **{f"extra name {name}": one(**{name: "1"}) for name in ("remaining", "budget_id", "zz_invented", "limit_usd")},
    **{f"entry without {name}": {**SINGLE, "spend_limits": [without(LIMIT, name)]} for name in LIMIT},
    **{f"entry window {v!r}": one(window=v) for v in ("month", "Day", "", None, 1, ["day"])},
    **{f"entry limit {v!r}": one(limit=v) for v in (300, 300.5, None, True, "", "-1", "+1", "1.", ".5", "1.2.3", "1e3", " 1",
                                                    "1\n", "1,000", "\u0661", "9" * 41, ["300"], {"limit": "300"})},
    **{f"entry total {v!r}": one(window_total=v) for v in (12.01, None, "", "-1", "x")},
    **{f"entry shared {v!r}": one(shared=v) for v in (False, None, 1, "true")},
    **{f"entry {k} {v!r}": one(**{k: v}) for k in ("unit", "counts") for v in (None, "", 1, ["USD"])},
    **{f"list {v!r}"[:40]: {**SINGLE, "spend_limits": v} for v in ([], {}, None, "300", LIMIT, ["300"], [[LIMIT]], [LIMIT, None], [LIMIT] * 9)},
    "the list alone": {"spend_limits": [LIMIT]},
    **{f"without {name}": {**without(SINGLE, name), "spend_limits": [LIMIT]} for name in SINGLE},
    **{f"{k} {v!r}": {**one(), k: v} for k, v in (
        ("spend_window", "month"), ("spend_limit", 300), ("spend_window_total", None), ("spend_shared", False), ("spend_symbol", "btc"),
        ("spend_symbol", "-"), ("spend_symbol", ""), ("spend_symbol", None), ("spend_symbol", "ABCDEFGHIJKLM"), ("spend_unit", ""), ("spend_counts", 1))},
    "beside a refusal code": {**one(), "denial_code": "TOOL_SPEND_LIMIT_DENIED"},
    "another spelling": {**SINGLE, "Spend-Limits": [LIMIT]},
    "in another place": {**SINGLE, "extension": {"spend_limits": [LIMIT]}},
    "in another place, without the name limit": {**SINGLE, "extension": [{"spend_limits": [without(LIMIT, "limit")]}]},
    "in the metadata": {**SINGLE, "metadata": {"spend_limits": [LIMIT]}},
    "a second one in the policy": {**one(), "policy": {"spend_limits": [LIMIT]}},
    "a limit beside it": {**one(), "limit": "300"},
    "a limit in the metadata": {**one(), "metadata": {"limit": "300"}},
    "a balance beside it": {**one(), "remaining_credits": 3},
}


def held(f, change=None):
    r = paid.verified_not_evaluated(f)
    r.update(decision="held", decision_reason="held_for_approval", denial_code="APPROVAL_REQUIRED", approval_id=APPROVAL)
    r["metadata"].update(method="POST", path="/synthetic/path")
    return changed(r, change)


def changed(receipt, change):
    """The receipt with some names more, and names in its objects more."""
    receipt = copy.deepcopy(receipt)
    for name, value in copy.deepcopy(change or {}).items():
        if name in ("metadata", "policy", "authority"):
            receipt[name].update(value)
        else:
            receipt[name] = value
    return receipt


def whole_hold(f, shape):
    parts = {part: {name: WHOLE_HOLD[part][name] for name in names} for part, names in shape.items()}
    receipt = held(f, {**parts.pop("receipt", {}), **parts})
    demo, policy = paid.VERIFIERS["demo"], receipt["policy"]
    if "policy_id_hash" in policy:  # The demo copy checks these against the policy.
        policy.update(policy_id_hash=demo.sha256_string_hash(policy["policy_id"]),
                      policy_version_hash=demo.sha256_string_hash(policy["policy_version"]))
        policy["policy_effective_hash"] = demo.canonical_effective_policy_hash(policy) or policy["policy_effective_hash"]
    return receipt


class Checks(unittest.TestCase):
    maxDiff = None

    def setUp(self):
        self.f = paid.Fixture()
        self.b = records.Builder(self.f)
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.keys = Path(tmp.name) / "jwks.json"
        self.keys.write_text(json.dumps(self.f.jwks))

    def plain(self, receipt):
        return paid.verified_not_evaluated_pack(self.f, receipt)

    def gateway(self, receipt):
        """The Pack with every outer field the gateway writes, archive data and all."""
        pack = contradictions.gateway_pack(self.f, None, receipt, self.plain)
        pack.update(caveat="Synthetic.", redaction={
            "authorization_header": "redacted", "raw_capability_token": "redacted", "raw_budget_id": "redacted"})
        pack.update({name: receipt[name] for name in ("jwks_url", "schema_url", "verify_url") if name in receipt})
        pack["previous_evidence_pack_hash"] = "sha256:" + "A" * 43
        return contradictions.rehash(pack)

    def record(self, packs, **manifest):
        return records.text(packs, self.b.manifest(packs, **manifest))

    def cli(self, script, text, trusted=True):
        trust = ["--require-trusted-issuer", "--jwks-file", str(self.keys)] if trusted else []
        proc = subprocess.run(
            [sys.executable, "-B", str(ROOT / script), "-", "--now", paid.NOW, *trust], input=text, text=True, capture_output=True,
            env=dict(os.environ, PYTHONPATH=str(ROOT / "demo/_vendor"), PYTHONDONTWRITEBYTECODE="1"), timeout=60)
        self.assertNotIn("Traceback", proc.stderr)
        return proc.returncode, json.loads(proc.stdout)

    def verdicts(self, packs, line=True):
        """What each reader says about each named Pack: module, command line and, as a record line, the record checker."""
        jobs = [(name, f"{surface} command line", f"{surface}/verify_evidence_pack.py", json.dumps(pack))
                for name, pack in packs.items() for surface in paid.VERIFIERS]
        if line:
            jobs += [(name, "record line", "tools/verify_receipt_record.py", self.record([pack])) for name, pack in packs.items()]
        for name, pack in packs.items():
            for surface, verifier in paid.VERIFIERS.items():
                yield name, f"{surface} module", verifier.verify_pack(
                    copy.deepcopy(pack), jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)
        with ThreadPoolExecutor(4) as pool:
            for (name, way, _, _), (code, result) in zip(jobs, pool.map(lambda job: self.cli(*job[2:]), jobs)):
                self.assertEqual(code, 0 if result["valid"] else 1, (name, way))
                yield name, way, result

    def accepted(self, packs, line=True):
        for name, way, result in self.verdicts(packs, line):
            with self.subTest(case=name, way=way):
                self.assertTrue(result["valid"] and result["trusted_issuer_valid"], result)

    def refused(self, packs, code, checks=None, line=True):
        """Refused, for this reason, and (with checks) for nothing else."""
        for name, way, result in self.verdicts(packs, line):
            with self.subTest(case=name, way=way):
                self.assertFalse(result["valid"], "accepted")
                if way == "record line":
                    self.assertEqual(result["problems"][0]["code"], "receipt_invalid")
                    self.assertIn(code, result["problems"][0]["message"])
                    continue
                self.assertTrue(result["checks"]["signature_valid"])
                self.assertIn(code, result["reason_codes"])
                if checks:
                    self.assertEqual(result["reason_codes"], [code])
                    self.assertEqual([k for k, ok in result["checks"].items() if ok is False], checks)


class HeldReceiptNames(Checks):
    def test_both_copies_carry_the_same_rules(self):
        texts = []
        for surface in paid.VERIFIERS:
            source = (ROOT / surface / "verify_evidence_pack.py").read_text()
            texts.append(source[source.index("# A held receipt says an order waits."):source.index("def has_other_spend_limits(")])
        self.assertEqual(*texts)

    def test_the_whole_hold_below_has_every_listed_name(self):
        receipt = self.f.sign(whole_hold(self.f, SOUND_SHAPES["everything"]))
        for surface, verifier in paid.VERIFIERS.items():
            with self.subTest(surface=surface):
                self.assertEqual(set(verifier.HOLD_NAMES), {"receipt", "authority", "metadata", "policy"})
                self.assertEqual(set(receipt), verifier.HOLD_NAMES["receipt"])
                for part in ("authority", "metadata", "policy"):
                    self.assertEqual(set(receipt[part]), verifier.HOLD_NAMES[part])
                self.assertEqual(set(self.gateway(receipt)), verifier.HOLD_OUTER_NAMES["pack"])

    def test_every_sound_shape_is_accepted_in_every_outer_form(self):
        packs = {}
        for name, shape in SOUND_SHAPES.items():
            receipt = self.b.base(whole_hold(self.f, shape), 10)
            packs[name] = self.gateway(receipt)
            packs[name + ", never archived"] = self.plain(receipt)
        receipt = self.b.base(whole_hold(self.f, SOUND_SHAPES["everything"]), 10)
        # The other outer names the contract lists, and the approval's own, equal to what is signed.
        repeated = {name: receipt[name] for name in ("approval_id", "denial_code", "policy_version", "timestamp")}
        packs["repeats signed values"] = contradictions.rehash({**self.gateway(receipt), **repeated})
        packs["repeats signed values, never archived"] = {**self.plain(receipt), **repeated}
        self.accepted(packs)

    def test_a_signed_name_off_the_list_is_refused_wherever_it_stands(self):
        packs = {}
        for name in CLAIMS:
            packs[name] = self.gateway(self.b.base(held(self.f, {name: "12.01"}), 10))
            packs[f"metadata.{name}"] = self.plain(self.b.base(held(self.f, {"metadata": {name: None}}), 10))
        self.refused(packs, "invalid_approval_hold", ["receipt_0_approval_hold"])

    def test_its_presence_decides_not_its_value(self):
        places = {
            "": lambda name, value: {name: value},
            "metadata": lambda name, value: {"metadata": {name: value}},
            "policy": lambda name, value: {"policy": {name: value}},
            "inside a listed name": lambda name, value: {"metadata": {"mcp_upstream_id": {name: value}}},
            "inside a listed name, in a list": lambda name, value: {"argument_field": [{name: value}]},
            "beside another budget": lambda name, value: {"metadata": {"budget": {name: value}}},
        }
        for name in (*CLAIMS, *controls.SPEND_DETAIL, "Decision", "approval-id"):
            for place, change in places.items():
                for value in VALUES:
                    pack = self.plain(held(self.f, change(name, value)))
                    for surface, verifier in paid.VERIFIERS.items():
                        result = verifier.verify_pack(pack, jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)
                        if result["valid"] or result["reason_codes"] != ["invalid_approval_hold"]:
                            self.fail((surface, name, place, value, result["reason_codes"]))
        # The authority has an older rule of its own, which names the reason first.
        for surface, verifier in paid.VERIFIERS.items():
            result = verifier.verify_pack(self.plain(held(self.f, {"authority": {"cost": None}})),
                                          jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)
            self.assertIn("invalid_approval_hold", result["reason_codes"], surface)

    def test_an_outer_name_off_the_list_is_refused_wherever_it_stands(self):
        honest = self.gateway(self.b.base(held(self.f), 10))
        bare = self.plain(self.b.base(held(self.f), 10))
        self.accepted({"sound": honest, "sound, never archived": bare})
        names = (*CLAIMS, *controls.SPEND_DETAIL, "approval_status", "approved", "outcome")
        # As written, entries of spend_limits also have a "limit" key, which was refused before by itself.
        values = {**controls.SPEND_DETAIL, "spend_limits": [{"window": "day", "window_total": "12.01"}]}
        packs = {name: contradictions.with_outer(honest, name, values.get(name, "12.01")) for name in names}
        packs["environment"] = contradictions.with_outer(honest, "environment", "runtime")
        packs.update({f"{name}, never archived": {**bare, name: None} for name in names})
        self.refused(packs, "invalid_approval_hold", ["pack_no_forbidden_claims"])
        nested = {}
        for value in VALUES:
            for block in ("correlation", "request_context", "redaction"):
                nested[f"{block} {value!r}"] = contradictions.with_outer(honest, f"{block}.zz_invented", value)
        nested["inside a listed name"] = contradictions.with_outer(honest, "caveat", {"cost": "12.01"})
        nested["inside a listed name, in a list"] = contradictions.with_outer(honest, "archive_retention", [{"cost": None}])
        self.refused(nested, "invalid_approval_hold", line=False)
        # The exact budget_state has checks of its own; nothing else fits into it either.
        for name in (*CLAIMS, *controls.SPEND_DETAIL):
            pack = contradictions.with_outer(honest, f"budget_state.{name}", None)
            for surface, verifier in paid.VERIFIERS.items():
                with self.subTest(surface=surface, budget_state=name):
                    self.assertFalse(verifier.verify_pack(pack, jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)["valid"])

    def test_an_outer_name_that_repeats_a_signed_one_has_to_equal_it(self):
        honest = self.gateway(self.b.base(held(self.f), 10))
        packs = {f"{name} {value!r}": contradictions.with_outer(honest, name, value) for name, value in (
            ("approval_id", "apr_" + "0" * 24), ("approval_id", None), ("approval_id", [APPROVAL]), ("denial_code", "RATE_LIMITED"),
            ("denial_code", ""), ("policy_version", "v2"), ("rail", "l402"), ("amount_sats", 1), ("settlement", False),
            ("upstream_contacted", False), ("timestamp", "2026-01-01T00:00:00Z"))}
        self.refused(packs, "invalid_approval_hold")

    def test_a_hold_in_a_file_of_two_receipts(self):
        waiting = self.b.base(held(self.f), 10)
        other = self.b.base(ea.allowed_free(self.f), 20)
        for first, second in ((waiting, other), (other, waiting)):
            pack = self.plain(first)
            pack["receipts"].append(self.f.sign(second))
            label = first["decision"] + " first"
            self.accepted({label: pack}, line=False)
            self.refused({f"{label}, outer {name}": {**pack, name: value} for name, value in (
                ("total_spend", "12.01"), ("spend_window_total", None), ("owner_decision", {}))}, "invalid_approval_hold", line=False)
            second = self.f.sign(changed(second, {"metadata": {"cost": "1"}}))
            tainted = {**pack, "receipts": [pack["receipts"][0], second]}
            results = {surface: v.verify_pack(tainted, jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)
                       for surface, v in paid.VERIFIERS.items()}
            for surface, result in results.items():
                with self.subTest(surface=surface, order=label):
                    self.assertEqual("invalid_approval_hold" in result["reason_codes"], second["decision"] == "held")
        # Approval names beside a first receipt that signs none are refused as well.
        pack = self.plain(other)
        pack["receipts"].append(self.f.sign(waiting))
        self.refused({"approval of the second": {**pack, "approval_id": APPROVAL}}, "invalid_approval_hold", line=False)

    def test_budget_state_carries_no_other_name_when_a_hold_comes_second(self):
        # The first receipt is of a kind whose budget_state has no exact shape.
        waiting = self.f.sign(self.b.base(held(self.f), 10))
        kinds = (contradictions.EVALUATED, contradictions.PROJECTED, ("allowed", "sandbox_no_spend"), ("denied", "policy_denied"),
                 ("denied", "auth_missing"))
        for profile in kinds:
            label, pack = " / ".join(profile), contradictions.honest_pack(self.f, profile)
            alone = contradictions.with_outer(pack, "budget_state.zz_invented", "1")
            pack = contradictions.rehash({**pack, "receipts": [*pack["receipts"], waiting]})
            self.accepted({label: pack}, line=False)
            self.refused({f"{label}, budget_state.{name} {value!r}": contradictions.with_outer(pack, f"budget_state.{name}", value)
                          for name in (*CLAIMS, *controls.SPEND_DETAIL, "approval_id") for value in ("12.01", None)},
                         "invalid_approval_hold", line=False)
            # Without a hold in the file the older rule stands.
            for surface, verifier in paid.VERIFIERS.items():
                with self.subTest(surface=surface, alone=label):
                    result = verifier.verify_pack(alone, jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)
                    self.assertNotIn("invalid_approval_hold", result["reason_codes"])

    def test_a_file_without_a_hold_keeps_its_outer_names(self):
        pack = {**self.plain(self.b.base(ea.allowed_free(self.f), 10)), "zz_invented": "1", "cost": "12.01"}
        self.accepted({"allowed": pack})


class DollarLimitsWithoutABalance(Checks):
    def free(self, change):
        return self.b.base(changed(ea.allowed_free(self.f), change), 10)

    def test_every_form_the_gateway_writes_is_accepted(self):
        packs = {name: self.plain(self.free(change)) for name, change in WRITTEN.items()}
        packs["with every outer field"] = self.gateway(self.free(WRITTEN["by count"]))
        self.accepted(packs)

    def test_before_this_rule_the_list_was_refused(self):
        before = contradictions.BEFORE["demo"]
        for name, change in WRITTEN.items():
            result = before.verify_pack(self.plain(self.free(change)), jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)
            with self.subTest(case=name):
                self.assertEqual(result["valid"], "spend_limits" not in change, result["reason_codes"])

    def test_every_changed_form_is_refused(self):
        self.refused({name: self.plain(self.free(change)) for name, change in CHANGED.items()}, "invalid_not_evaluated_provenance")

    def test_no_other_receipt_may_carry_the_list(self):
        written = WRITTEN["one limit"]
        others = {
            "gap": ea.gap(self.f), "opener": ea.opener(self.f), "closer": ea.closer(self.f),
            **{reason: unavailable.refusal(self.f, reason) for reason in unavailable.REASONS},
        }
        for name, receipt in others.items():
            pack = self.plain(changed(receipt, written))
            for surface, verifier in paid.VERIFIERS.items():
                with self.subTest(case=name, surface=surface):
                    self.assertFalse(verifier.verify_pack(pack, jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)["valid"])
        # A plain refusal: the demo copy has always refused it, and still does.
        for code in ("TOOL_SPEND_LIMIT_DENIED", None):
            receipt = changed(paid.verified_not_evaluated(self.f), {**written, **({"denial_code": code} if code else {})})
            result = paid.VERIFIERS["demo"].verify_pack(self.plain(receipt), jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)
            self.assertEqual((result["valid"], result["reason_codes"]), (False, ["invalid_not_evaluated_provenance"]))

    def test_the_outer_part_may_not_repeat_the_list(self):
        pack = self.plain(self.free(WRITTEN["one limit"]))
        self.refused({"outer": {**pack, "spend_limits": [LIMIT]}}, "invalid_not_evaluated_provenance")


class WrongTypes(Checks):
    """The twenty command lines that ended in a traceback."""

    def test_each_is_answered_and_invalid(self):
        settled = next(pack for _, pack, valid in x402.x402_corpus(self.f) if valid)
        day = [self.b.allowed(10), self.b.refused(20)]
        sound = self.b.manifest(day)
        cases = {}
        for value in ([], {}, ["eip155:8453"]):
            bad = copy.deepcopy(settled)
            bad["receipts"][0]["network"] = value
            for trusted in (True, False):
                for surface in paid.VERIFIERS:
                    cases[f"network {value!r}, {surface}, trusted {trusted}"] = (f"{surface}/verify_evidence_pack.py", json.dumps(bad), trusted)
            cases[f"network {value!r}, record line"] = ("tools/verify_receipt_record.py", records.text([bad], sound), True)
        for value in ([], {}):
            for trusted in (True, False):
                cases[f"key_hash {value!r}, trusted {trusted}"] = (
                    "tools/verify_receipt_record.py", records.text(day, dict(sound, key_hash=value)), trusted)
        for name, change in (("receipt_id", {"receipt_id": ["a"]}), ("evidence_pack_id", {"evidence_pack_id": {"a": 1}}),
                             ("request_id", {"metadata": {"request_id": ["a"]}})):
            pack = self.plain(changed(self.b.base(paid.verified_not_evaluated(self.f), 20), change))
            for trusted in (True, False):
                cases[f"signed {name}, trusted {trusted}"] = ("tools/verify_receipt_record.py", self.record([pack]), trusted)
        window = self.plain(changed(self.b.base(ea.opener(self.f), 20), {"route_or_tool": ["a"]}))
        cases["signed route_or_tool of a window"] = ("tools/verify_receipt_record.py", self.record([window]), True)
        for name, (script, text, trusted) in cases.items():
            with self.subTest(case=name):
                code, result = self.cli(script, text, trusted)
                self.assertEqual((code, result["valid"]), (1, False))
                self.assertTrue(result.get("reason_codes") or [p["code"] for p in result["problems"]])

    def test_the_same_record_with_plain_values_is_sound(self):
        packs = [self.b.allowed(10), self.b.refused(20)]
        self.assertEqual(self.cli("tools/verify_receipt_record.py", self.record(packs))[0], 0)


if __name__ == "__main__":
    unittest.main()
