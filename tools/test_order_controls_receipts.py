"""Receipts that carry stateful-control fields still verify.

A spending-limit refusal keeps decision=denied / decision_reason=policy_denied
and adds signed top-level fields (denial_code, argument_field, spend_window,
spend_limit). An allowed receipt may add the window total. Every verifier
accepts them: they are inside the signed payload and are not an enumerated
field. This pins that, with a trusted issuer, for both public verifier copies.
Synthetic keys only. Run:
  python -B -m unittest discover -s tools -p 'test_order_controls_receipts.py' -v
"""
import copy
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tools"))

import test_paid_rail as paid  # noqa: E402

NOW = paid.NOW


def refusal(r):
    r.update(denial_code="TOOL_SPEND_LIMIT_DENIED", argument_field="dollar_amount",
             spend_window="day", spend_limit="200")
    return r


def allowed_with_total(r):
    r.update(spend_window="day", spend_limit="200", spend_window_total="150")
    return r


def shared_refusal(r):
    # A refusal by a shared-budget limit with a symbol cap: spend_shared and
    # spend_symbol (canonical) are signed next to the rest. There is no
    # remaining field: a refusal makes no balance claim.
    r.update(denial_code="TOOL_SPEND_LIMIT_DENIED", argument_field="dollar_amount",
             spend_window="day", spend_limit="50", spend_shared=True,
             spend_symbol="BTC")
    return r


def shared_allowed(r):
    r.update(spend_window="day", spend_limit="200", spend_window_total="150",
             spend_shared=True, spend_symbol="BTC")
    return r


def approval_hold(r):
    r.update(denial_code="APPROVAL_REQUIRED", approval_id="apr_0123456789abcdef")
    return r


class OrderControlReceipts(unittest.TestCase):
    def setUp(self):
        self.f = paid.Fixture()

    def check(self, receipt, decision):
        pack = self.f.pack(receipt)
        for surface, verifier in paid.VERIFIERS.items():
            with self.subTest(surface=surface):
                result = verifier.verify_pack(pack, jwks=self.f.jwks, require_trusted_issuer=True,
                                              now=NOW, allow_mock=True)
                self.assertTrue(result["valid"], result)
                self.assertTrue(result["trusted_issuer_valid"], result)
                self.assertEqual(pack["receipts"][0]["decision"], decision)

    def test_spend_limit_refusal_verifies(self):
        self.check(refusal(self.f.receipt("denied", "policy_denied")), "denied")

    def test_allowed_receipt_with_window_total_verifies(self):
        self.check(allowed_with_total(self.f.receipt("allowed", "budget_authorized")), "allowed")

    def test_shared_budget_symbol_cap_refusal_verifies(self):
        self.check(shared_refusal(self.f.receipt("denied", "policy_denied")), "denied")

    def test_shared_budget_allowed_receipt_verifies(self):
        self.check(shared_allowed(self.f.receipt("allowed", "budget_authorized")), "allowed")

    def test_tampering_with_the_shared_fields_is_caught(self):
        pack = self.f.pack(shared_refusal(self.f.receipt("denied", "policy_denied")))
        for key, value in (("spend_symbol", "ETH"), ("spend_shared", False)):
            tampered = copy.deepcopy(pack)
            tampered["receipts"][0][key] = value
            for surface, verifier in paid.VERIFIERS.items():
                with self.subTest(surface=surface, key=key):
                    result = verifier.verify_pack(tampered, jwks=self.f.jwks, require_trusted_issuer=True,
                                                  now=NOW, allow_mock=True)
                    self.assertFalse(result["valid"], result)

    def test_shared_refusal_as_the_gateway_signs_it_verifies(self):
        # The gateway's spend-limit refusal is a verified policy denial with no
        # budget evaluation. Build it that way and add the shared fields.
        r = shared_refusal(paid.verified_not_evaluated(self.f))
        pack = paid.verified_not_evaluated_pack(self.f, r)
        for surface, verifier in paid.VERIFIERS.items():
            with self.subTest(surface=surface):
                result = verifier.verify_pack(copy.deepcopy(pack), jwks=self.f.jwks, require_trusted_issuer=True,
                                              now=NOW, allow_mock=True)
                self.assertTrue(result["valid"], result)
                self.assertTrue(result["trusted_issuer_valid"], result)

    def test_a_remaining_key_on_a_refusal_is_refused_by_the_demo_copy(self):
        # Why the receipt has no remaining field: the demo verifier refuses a
        # verified refusal that makes a balance claim. (The tools copy does not
        # look at this key; the copies differ, which is a finding in the PR
        # notes, and neither verifier is edited here.)
        r = shared_refusal(paid.verified_not_evaluated(self.f))
        r["spend_remaining"] = "10"
        pack = paid.verified_not_evaluated_pack(self.f, r)
        result = paid.VERIFIERS["demo"].verify_pack(copy.deepcopy(pack), jwks=self.f.jwks,
                                                    require_trusted_issuer=True, now=NOW, allow_mock=True)
        self.assertFalse(result["valid"], result)

    def test_approval_hold_verifies(self):
        self.check(approval_hold(self.f.receipt("denied", "policy_denied")), "denied")

    def test_held_decision_and_historical_refusal_both_verify(self):
        for decision, reason in (("held", "held_for_approval"), ("denied", "policy_denied")):
            r = paid.verified_not_evaluated(self.f)
            r.update(decision=decision, decision_reason=reason, denial_code="APPROVAL_REQUIRED",
                     approval_id="apr_0123456789abcdef01234567", argument_field="dollar_amount")
            pack = paid.verified_not_evaluated_pack(self.f, r)
            for surface, verifier in paid.VERIFIERS.items():
                with self.subTest(decision=decision, surface=surface):
                    result = verifier.verify_pack(copy.deepcopy(pack), jwks=self.f.jwks, require_trusted_issuer=True,
                                                  now=NOW, allow_mock=True)
                    self.assertTrue(result["valid"], result)
                    self.assertEqual(pack["receipts"][0]["decision"], decision)

    def test_signed_false_hold_profiles_fail(self):
        for broken in ({"decision": "denied"}, {"decision_reason": "policy_denied"},
                       {"approval_id": "apr_invalid"}, {"denial_code": "APPROVAL_DENIED"},
                       {"spend_remaining": "3"}):
            r = paid.verified_not_evaluated(self.f)
            r.update(decision="held", decision_reason="held_for_approval", denial_code="APPROVAL_REQUIRED",
                     approval_id="apr_0123456789abcdef01234567")
            r.update(broken)
            pack = paid.verified_not_evaluated_pack(self.f, r)
            for surface, verifier in paid.VERIFIERS.items():
                with self.subTest(broken=broken, surface=surface):
                    result = verifier.verify_pack(copy.deepcopy(pack), jwks=self.f.jwks, require_trusted_issuer=True,
                                                  now=NOW, allow_mock=True)
                    self.assertFalse(result["valid"], result)
                    self.assertIn("invalid_approval_hold", result["reason_codes"])

    def test_tampering_with_the_new_fields_is_caught(self):
        pack = self.f.pack(refusal(self.f.receipt("denied", "policy_denied")))
        tampered = copy.deepcopy(pack)
        tampered["receipts"][0]["spend_limit"] = "2000"
        for surface, verifier in paid.VERIFIERS.items():
            with self.subTest(surface=surface):
                result = verifier.verify_pack(tampered, jwks=self.f.jwks, require_trusted_issuer=True,
                                              now=NOW, allow_mock=True)
                self.assertFalse(result["valid"], result)

    def test_spend_limits_on_an_allowed_receipt_verifies(self):
        r = self.f.receipt("allowed", "budget_authorized")
        r.update(spend_window="day", spend_limit="300", spend_window_total="12.01",
                 spend_shared=True, spend_limits=[
                     {"window": "day", "limit": "300", "window_total": "12.01"},
                     {"window": "day", "limit": "200", "window_total": "42", "shared": True},
                 ])
        pack = self.f.pack(r)
        for surface, verifier in limit_verifiers().items():
            with self.subTest(surface=surface):
                result = verifier.verify_pack(copy.deepcopy(pack), jwks=self.f.jwks,
                                              require_trusted_issuer=True, now=NOW, allow_mock=True)
                self.assertTrue(result["valid"], result)
                self.assertTrue(result["trusted_issuer_valid"], result)

    def test_cap_units_covered_by_signature_1201(self):
        receipt = shared_allowed(self.f.receipt("allowed", "budget_authorized"))
        receipt.update(spend_unit="USD", spend_counts="dollar_amount",
                       spend_limits=[dict(window="day", limit="200", window_total="150",
                                          shared=True, unit="USD", counts="dollar_amount")])
        pack = self.f.pack(receipt)
        altered = copy.deepcopy(pack)
        altered["receipts"][0]["spend_limits"][0]["unit"] = "EUR"
        for surface, verifier in {**paid.VERIFIERS, **limit_verifiers()}.items():
            with self.subTest(surface=surface):
                result = verifier.verify_pack(copy.deepcopy(pack), jwks=self.f.jwks,
                                              require_trusted_issuer=True, now=NOW, allow_mock=True)
                self.assertTrue(result["valid"], result)
                self.assertTrue(result["trusted_issuer_valid"], result)
                self.assertFalse(verifier.verify_pack(copy.deepcopy(altered), jwks=self.f.jwks,
                                                      require_trusted_issuer=True, now=NOW,
                                                      allow_mock=True)["valid"])

    def test_a_changed_spend_limits_window_total_fails_the_signature_check(self):
        r = self.f.receipt("allowed", "budget_authorized")
        r.update(spend_window="day", spend_limit="300", spend_window_total="12.01",
                 spend_limits=[{"window": "day", "limit": "300", "window_total": "12.01"}])
        pack = self.f.pack(r)
        tampered = copy.deepcopy(pack)
        tampered["receipts"][0]["spend_limits"][0]["window_total"] = "99"
        for surface, verifier in limit_verifiers().items():
            with self.subTest(surface=surface):
                result = verifier.verify_pack(copy.deepcopy(tampered), jwks=self.f.jwks,
                                              require_trusted_issuer=True, now=NOW, allow_mock=True)
                self.assertFalse(result["valid"], result)


def limit_verifiers():
    """The demo copy and the released receipt-bundle-v2 and -v3 checkers, as shipped."""
    import importlib.util
    out = {}
    for surface, path in (
        ("demo", ROOT / "demo" / "verify_evidence_pack.py"),
        ("receipt-bundle-v2", ROOT / "tools" / "checker-bundles" / "receipt-bundle-v2" / "verify_evidence_pack.py"),
        ("receipt-bundle-v3", ROOT / "tools" / "checker-bundles" / "receipt-bundle-v3" / "verify_evidence_pack.py"),
    ):
        spec = importlib.util.spec_from_file_location("verify_" + surface.replace("-", "_"), path)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        out[surface] = module
    return out


if __name__ == "__main__":
    unittest.main()
