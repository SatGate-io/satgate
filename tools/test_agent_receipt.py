import base64
import copy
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


class AgentReceiptTests(unittest.TestCase):
    def setUp(self):
        self.fixture = paid.Fixture()
        r = allowed_free(self.fixture, route_or_tool="mcp:tools/call:place_crypto_order")
        r["metadata"]["surface"] = "mcp"
        pack = paid.verified_not_evaluated_pack(self.fixture, r)
        parent = pack["receipts"][0]
        self.order = dict(reader.ORDER_PROFILE, evidence_pack_id=pack["evidence_pack_id"],
                          receipt_id=parent["receipt_id"], receipt_hash=parent["receipt_hash"],
                          issuer=parent["issuer"], issuer_kid=parent["issuer_kid"], issued_at=parent["issued_at"],
                          observed_at=parent["issued_at"], venue="robinhood", instrument_kind="crypto",
                          operation="place", instrument="BTC", side="buy", amount_usd="12.50",
                          amount_basis="requested_usd", broker_order_id="fixture-number", broker_number_state="present",
                          state="acknowledged")
        link = dict(reader.LINK_PROFILE, issuer=parent["issuer"], issuer_kid=parent["issuer_kid"],
                    issued_at=parent["issued_at"], receipt_id="fixture-link", v1_receipt_id=parent["receipt_id"],
                    v1_receipt_hash=parent["receipt_hash"], decision_receipt_id="fixture-decision",
                    decision_receipt_hash=reader.decision.digest(b"decision"), decision_object_hash=reader.decision.digest(b"object"))
        self.value = {"evidence_pack": pack, "private_order_receipts": [self.signed_order(self.order)],
                      "order_link": self.signed_link(link)}

    def signed_order(self, record, previous=""):
        payload = reader.evidence.rfc8785.dumps(record)
        msg = b"satgate.order_receipt.v1\x00" + previous.encode() + b"\x00" + payload
        sig = self.fixture.key.sign(msg)
        return dict(canonical=base64.b64encode(payload).decode(), hash=reader.decision.digest(msg + sig),
                    signature=base64.b64encode(sig).decode(), **({"previous_hash": previous} if previous else {}))

    def signed_link(self, link):
        clean = {k: v for k, v in link.items() if k not in ("receipt_hash", "signature")}
        payload = reader.evidence.rfc8785.dumps(clean)
        return dict(clean, receipt_hash=reader.decision.digest(payload),
                    signature="ed25519:" + reader.evidence.b64url_encode(self.fixture.key.sign(payload)))

    def verdict(self, value=None, jwks=None, strict=True):
        return reader.verify(self.value if value is None else value, self.fixture.jwks if jwks is None else jwks,
                             now=paid.NOW, allow_mock=True, require_order=strict)

    def test_all_three_and_revision_order(self):
        chain = self.value["private_order_receipts"]
        chain.append(self.signed_order(dict(self.order, amount_usd="12.55"), chain[0]["hash"]))
        self.assertEqual(self.verdict(), dict(valid=True, public_pack_verified=True,
                         private_order_receipts_verified=2, order_link_verified=True,
                         linked_decision_content_verified=False))
        chain.reverse()
        self.assertFalse(self.verdict()["valid"])

    def test_tampering_and_real_signatures_on_wrong_parents(self):
        variants = []
        for field, value in [("evidence_pack_id", "other-pack"), ("receipt_id", "other-receipt"),
                             ("receipt_hash", reader.decision.digest(b"other")), ("issuer", "https://other.example")]:
            changed = copy.deepcopy(self.value)
            changed["private_order_receipts"][0] = self.signed_order(dict(self.order, **{field: value}))
            variants.append((field, changed))
        changed = copy.deepcopy(self.value)
        changed["order_link"] = self.signed_link(dict(changed["order_link"], v1_receipt_id="other-receipt"))
        variants.append(("link_parent", changed))
        for group, field in [("private_order_receipts", "signature"), ("order_link", "decision_object_hash"),
                             ("evidence_pack", "receipt_id")]:
            changed = copy.deepcopy(self.value)
            obj = changed[group][0] if isinstance(changed[group], list) else changed[group]
            obj[field] = "corrupted"
            variants.append((group, changed))
        for name, variant in variants:
            with self.subTest(name=name):
                self.assertFalse(self.verdict(variant)["valid"])
        self.assertFalse(self.verdict(jwks=paid.Fixture().jwks)["valid"])

    def test_pack_only_and_cli(self):
        self.assertTrue(self.verdict({"evidence_pack": self.value["evidence_pack"]}, strict=False)["valid"])
        self.assertFalse(self.verdict({"evidence_pack": self.value["evidence_pack"]})["valid"])
        with tempfile.TemporaryDirectory() as tmp:
            source, jwks = Path(tmp) / "response.json", Path(tmp) / "jwks.json"
            source.write_text(json.dumps(dict(jsonrpc="2.0", id=7, result={"structuredContent": self.value})))
            jwks.write_text(json.dumps(self.fixture.jwks))
            for cli, flags in [("demo/verify_evidence_pack.py", ["--agent-receipt", "--allow-mock"]),
                               ("tools/verify_agent_receipt.py", [])]:
                with self.subTest(cli=cli):
                    args = [sys.executable, "-B", str(ROOT / cli), str(source), *flags,
                            "--jwks-file", str(jwks), "--require-order", "--now", paid.NOW]
                    result = subprocess.run(args, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertTrue(json.loads(result.stdout)["order_link_verified"])
                    source_json = source.read_text()
                    source.write_text('{"evidence_pack":{},"evidence_pack":{}}')
                    result = subprocess.run(args, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 1)
                    source.write_text(source_json)
