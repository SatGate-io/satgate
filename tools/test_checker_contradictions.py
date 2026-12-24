"""A file that says two things is refused, by both pack checkers and the record checker.

Synthetic keys and artifacts only, plus the sample Packs already published in
this repository. The frozen readers in tools/fixtures say what passed before.
Run: python -B -m unittest discover -s tools -p 'test_checker_contradictions.py' -v
"""
import copy
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

import test_paid_rail as paid
import test_reader_compatibility as matrix
import test_receipt_record as records

ROOT = Path(__file__).resolve().parents[1]
CHECKERS = paid.VERIFIERS
BEFORE = {surface: matrix.load_pack(matrix.PIN / surface / 'verify_evidence_pack.py', 'before_' + surface)
          for surface in ('tools', 'demo')}
SAMPLES = sorted((ROOT / 'satgate-landing/public/evidence').glob('*-refusal-*.json')) + sorted(
    (ROOT / 'satgate-landing/public/evidence').glob('admit-usdc-paid-*.json'))
OTHER = '00000000-0000-4000-8000-00000000dead'

EVALUATED, NO_BALANCE, PROJECTED = (
    ('allowed', 'budget_authorized'), ('denied', 'auth_missing'), ('allowed', 'observe_projected'))
LOOP = 'the Pack this repository\'s own gateway writes'
# Every outer field a gateway writes as a copy of a signed value: the receipt
# that carries it, another value of the same type, and another type.
PAIRS = {
    'tenant_id': (EVALUATED, OTHER, 7),
    'request_id': (EVALUATED, 'another-request', ['test-request']),
    'upstream_contacted': (LOOP, False, 1),
    'upstream_status': (LOOP, 500, '200'),
    'settlement': (LOOP, True, 0),
    'provider_price_status': (LOOP, 'KNOWN', None),
    'correlation.evidence_pack_id': (EVALUATED, 'another-pack', None),
    'correlation.receipt_id': (EVALUATED, 'another-receipt', 1),
    'correlation.receipt_hash': (EVALUATED, 'sha256:' + 'A' * 43, None),
    'correlation.tenant_id': (EVALUATED, OTHER, False),
    'correlation.request_id': (EVALUATED, 'another-request', {}),
    'correlation.route_or_tool': (EVALUATED, '/another', ['/synthetic']),
    'correlation.decision': (EVALUATED, 'denied', True),
    'correlation.decision_reason': (EVALUATED, 'policy_denied', None),
    'request_context.tenant_id': (EVALUATED, OTHER, 0),
    'request_context.request_id': (EVALUATED, 'another-request', None),
    'request_context.method': (EVALUATED, 'GET', None),
    'request_context.path': (EVALUATED, '/another', 3),
    'request_context.route_or_tool': (EVALUATED, '/another', {}),
    'budget_state.credit_unit': (EVALUATED, '1 credit = $1000', 1),
    'budget_state.spend_mode': (NO_BALANCE, 'evaluated', None),
    'budget_state.cost_credits': (NO_BALANCE, 5, False),
    'budget_state.projected_cost_credits': (PROJECTED, 5, True),
}


def rehash(pack):
    """Anyone can recompute the hash of the unsigned outer part."""
    pack['evidence_pack_hash'] = CHECKERS['demo'].sha256_evidence_pack_hash(pack)
    return pack


def gateway_pack(f, profile, receipt=None, make=None):
    """A Pack with every outer field the gateway writes."""
    if receipt is None:
        receipt = f.receipt(*profile)
        receipt['metadata'].update(method='POST', path='/synthetic/path')
    pack = (make or f.pack)(receipt)
    signed = pack['receipts'][0]
    meta = {name: signed['metadata'].get(name, '') for name in ('tenant_id', 'request_id', 'method', 'path')}
    ids = {name: meta[name] for name in ('tenant_id', 'request_id')}
    pack.update(ids)
    pack['correlation'] = dict(ids, **{name: signed[name] for name in (
        'evidence_pack_id', 'receipt_id', 'receipt_hash', 'route_or_tool', 'decision', 'decision_reason')})
    pack['request_context'] = dict(meta, route_or_tool=signed['route_or_tool'])
    return f.archive(pack)


def loop_pack(f):
    """A Pack shaped like evidencePack in pkg/proxy/agent_loop.go makes it."""
    signed = f.sign(dict(
        schema_version='satgate.receipt.v1', schema_url='https://satgate.io/.well-known/satgate-receipt.schema.json',
        canonicalization='jcs-rfc8785', hash_algorithm='sha256', signature_algorithm='ed25519',
        issuer='https://issuer.example', issuer_kid='test-key', receipt_id='test-receipt', evidence_pack_id='test-pack',
        decision='allowed', decision_reason='policy_allowed', policy_version='test-policy', route_or_tool='/synthetic',
        timestamp='2026-01-01T00:00:00Z', issued_at='2026-01-01T00:00:00Z', capability_hash='sha256:' + 'a' * 64,
        upstream_contacted=True, upstream_status=200, provider_price_status='UNKNOWN', settlement=False,
        metadata={'public_key_ed25519_b64': f.x}))
    pack = {name: signed[name] for name in (
        'evidence_pack_id', 'receipt_id', 'issuer', 'decision', 'decision_reason', 'route_or_tool', 'capability_hash',
        'receipt_hash', 'settlement', 'provider_price_status', 'upstream_contacted', 'upstream_status')}
    return dict(pack, schema_version='satgate.evidence_pack.v1', budget_state={}, environment='runtime', receipts=[signed])


def loop_names():
    """The names that writer puts in the signed receipt, and in the outer part."""
    source = (ROOT / 'pkg/proxy/agent_loop.go').read_text()
    body = source[source.index(') evidencePack('):]
    signed, outer = body[:body.index('\n}\n')].split('\treturn map[string]any{\n')
    literal, later = r'^\t\t"(\w+)":', r'^\treceipt\["(\w+)"\] = '
    return {*re.findall(literal, signed, re.M), *re.findall(later, signed, re.M)}, set(re.findall(literal, outer, re.M))


def honest_pack(f, profile):
    return loop_pack(f) if profile is LOOP else gateway_pack(f, profile)


def with_outer(pack, dotted, value=None, drop=False):
    pack = copy.deepcopy(pack)
    *blocks, name = dotted.split('.')
    target = pack
    for block in blocks:
        target = target[block]
    if drop:
        del target[name]
    else:
        target[name] = value
    return rehash(pack)


class Contradictions(unittest.TestCase):
    def setUp(self):
        self.f = paid.Fixture()
        self.pack = gateway_pack(self.f, EVALUATED)
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.keys = self.directory / 'jwks.json'
        self.keys.write_text(json.dumps(self.f.jwks))

    def verify(self, module, pack):
        return module.verify_pack(copy.deepcopy(pack), jwks=self.f.jwks, require_trusted_issuer=True, now=paid.NOW)

    def cli(self, script, text, keys=None):
        env = dict(os.environ, PYTHONPATH=str(ROOT / 'demo/_vendor'), PYTHONDONTWRITEBYTECODE='1')
        proc = subprocess.run(
            [sys.executable, '-B', str(script), '-', '--now', paid.NOW, '--require-trusted-issuer',
             '--jwks-file', str(keys or self.keys)],
            input=text, text=True, capture_output=True, cwd=self.directory, env=env, timeout=30)
        self.assertNotIn('Traceback', proc.stderr)
        return proc.returncode, json.loads(proc.stdout)

    def pack_cli(self, surface, text, keys=None):
        return self.cli(ROOT / surface / 'verify_evidence_pack.py', text, keys)

    def record_cli(self, text, keys=None):
        return self.cli(ROOT / 'tools/verify_receipt_record.py', text, keys)

    # ---- the outer part against the signed receipt ----

    def test_honest_packs_keep_their_exact_verdict(self):
        for profile in (EVALUATED, NO_BALANCE, PROJECTED, ('allowed', 'sandbox_no_spend'), ('denied', 'policy_denied')):
            pack = gateway_pack(self.f, profile)
            for surface, module in CHECKERS.items():
                with self.subTest(surface=surface, profile=profile):
                    result = self.verify(module, pack)
                    self.assertTrue(result['valid'], result['reasons'])
                    self.assertEqual(result, self.verify(BEFORE[surface], pack))
        pack = loop_pack(self.f)
        self.assertTrue(self.verify(CHECKERS['tools'], pack)['valid'])
        for surface, module in CHECKERS.items():
            self.assertEqual(self.verify(module, pack), self.verify(BEFORE[surface], pack), surface)

    def test_every_copy_this_repositorys_gateway_writes_is_compared(self):
        """Read from the writer's two literals and what it adds to the receipt after them, so a copy added there without a check fails here."""
        signed, outer = loop_names()
        copies = (signed & outer) - {'schema_version'}
        self.assertLessEqual({'decision', 'issuer', 'upstream_contacted', 'settlement', 'receipt_hash'}, copies)
        honest = loop_pack(self.f)
        for name in sorted(copies):
            value = honest[name]
            lie = not value if isinstance(value, bool) else value + (1 if isinstance(value, int) else '-other')
            for surface, module in CHECKERS.items():
                with self.subTest(surface=surface, field=name):
                    result = self.verify(module, with_outer(honest, name, lie))
                    self.assertFalse(result['valid'])
                    self.assertTrue(any(f'pack.{name} ' in reason for reason in result['reasons']), result['reasons'])

    def test_every_pair_changed_value_changed_type_and_absent(self):
        for dotted, (profile, value, other_type) in PAIRS.items():
            honest = honest_pack(self.f, profile)
            code = 'budget_state_mismatch' if dotted.startswith('budget_state.') else 'pack_primary_mismatch'
            for surface, module in CHECKERS.items():
                for case, lie in (('value', value), ('type', other_type)):
                    with self.subTest(surface=surface, field=dotted, case=case):
                        result = self.verify(module, with_outer(honest, dotted, lie))
                        self.assertFalse(result['valid'])
                        self.assertIn(code, result['reason_codes'])
                        self.assertTrue(any(f'pack.{dotted} ' in reason for reason in result['reasons']), result['reasons'])
                        self.assertTrue(result['checks']['signature_valid'])
                with self.subTest(surface=surface, field=dotted, case='absent'):
                    pack = with_outer(honest, dotted, drop=True)
                    self.assertEqual(self.verify(module, pack), self.verify(BEFORE[surface], pack))

    def test_the_pairs_tested_are_the_pairs_compared_in_both_copies(self):
        for surface, module in CHECKERS.items():
            with self.subTest(surface=surface):
                self.assertEqual(['.'.join(path) for path, _, _ in module.OUTER_COPIES], list(PAIRS))

    def test_both_copies_carry_the_same_text(self):
        source = {surface: (ROOT / surface / 'verify_evidence_pack.py').read_text() for surface in CHECKERS}
        for first, last in (('# The outer part of a Pack is not signed.', 'def _verify_pack('),
                            ('def refuse_repeated_names(', 'def load_jwks(')):
            blocks = {text[text.index(first):text.index(last)] for text in source.values()}
            self.assertEqual(len(blocks), 1, first)

    def test_an_outer_block_that_is_not_an_object(self):
        for block in ('correlation', 'request_context', 'budget_state'):
            for value in ('denied', [], None):
                for surface, module in CHECKERS.items():
                    with self.subTest(surface=surface, block=block, value=value):
                        self.assertFalse(self.verify(module, with_outer(self.pack, block, value))['valid'])

    def test_nothing_signed_allows_only_what_the_gateway_writes(self):
        receipt = self.f.receipt(*NO_BALANCE)
        for name in ('tenant_id', 'request_id'):
            del receipt['metadata'][name]
        honest = gateway_pack(self.f, NO_BALANCE, receipt)
        self.assertEqual(honest['tenant_id'], '')
        for surface, module in CHECKERS.items():
            with self.subTest(surface=surface):
                self.assertTrue(self.verify(module, honest)['valid'])
                for dotted in ('tenant_id', 'correlation.request_id', 'request_context.method'):
                    self.assertFalse(self.verify(module, with_outer(honest, dotted, 'invented'))['valid'], dotted)
                self.assertFalse(self.verify(module, with_outer(honest, 'settlement', True))['valid'])
        # An evaluated receipt that signs no credit unit: the old default label.
        receipt = self.f.receipt(*EVALUATED)
        unit = receipt['budget'].pop('credit_unit')
        pack = self.f.pack(dict(receipt, budget=dict(receipt['budget'], credit_unit=unit)))
        pack = dict(pack, receipts=[self.f.sign(receipt)])
        pack.update({k: pack['receipts'][0][k] for k in ('receipt_hash', 'budget')})
        for label, valid in (('1 credit = $0.000001', True), ('1 credit = $1000', False)):
            pack['budget_state']['credit_unit'] = label
            self.assertIs(self.verify(CHECKERS['tools'], pack)['valid'], valid, label)
            self.assertFalse(self.verify(CHECKERS['demo'], pack)['valid'], label)
        del pack['budget_state']['credit_unit']
        for surface, module in CHECKERS.items():
            self.assertTrue(self.verify(module, pack)['valid'], surface)

    def test_null_is_refused_in_every_listed_field_in_both_copies(self):
        """The gateway leaves a field out or writes a value, never null, whether or not the receipt signs one."""
        for profile in (EVALUATED, NO_BALANCE, PROJECTED, LOOP):
            honest = honest_pack(self.f, profile)
            for surface, module in CHECKERS.items():
                if profile is LOOP and surface == 'demo':
                    continue  # That copy does not accept this writer's Packs at all.
                self.assertTrue(self.verify(module, honest)['valid'])
                for path, _, _ in module.OUTER_COPIES:
                    dotted = '.'.join(path)
                    pack = copy.deepcopy(honest)
                    if len(path) == 2 and path[0] not in pack:
                        continue
                    with self.subTest(surface=surface, profile=profile, field=dotted):
                        result = self.verify(module, with_outer(pack, dotted, None))
                        self.assertFalse(result['valid'])
                        self.assertTrue(any(f'pack.{dotted} ' in reason for reason in result['reasons']), result['reasons'])

    def test_the_contract_names_every_outer_field_that_is_compared(self):
        """Each name the checker's own source mentions is written into the outer part with a lie."""
        text = (ROOT / 'tools/VERIFIER-CONTRACT.md').read_text()
        lists = text[text.index('## Signed mirrors and untrusted input'):text.index('Apart from these and the mirrors above')]
        contract = set(re.findall(r'`(\w+)`', lists))
        for surface, module in CHECKERS.items():
            names = set(re.findall(r'"([a-z][a-z0-9_]*)"', Path(module.__file__).read_text()))
            compared = set()
            for profile in (EVALUATED, NO_BALANCE, PROJECTED):
                honest = honest_pack(self.f, profile)
                for name in names:
                    reasons = self.verify(module, with_outer(honest, name, 'another value'))['reasons']
                    compared.update({name} if any(f'pack.{name} ' in reason for reason in reasons) else ())
            with self.subTest(surface=surface):
                self.assertGreater(len(compared), 25)
                self.assertEqual(sorted(compared - contract - {'receipts'}), [])  # the signed receipts themselves

    def test_a_held_receipt_is_accepted_and_refused_when_the_outer_part_contradicts_it(self):
        receipt = paid.verified_not_evaluated(self.f)
        receipt.update(decision='held', decision_reason='held_for_approval', denial_code='APPROVAL_REQUIRED',
                       approval_id='apr_0123456789abcdef01234567')
        receipt['metadata'].update(method='POST', path='/synthetic/path')
        honest = gateway_pack(self.f, None, receipt, lambda r: paid.verified_not_evaluated_pack(self.f, r))
        lies = {dotted: value for dotted, (profile, value, _) in PAIRS.items() if profile is EVALUATED}
        lies.update({'decision': 'denied', 'decision_reason': 'policy_denied', 'route_or_tool': '/another',
                     'correlation.decision_reason': 'policy_allowed', 'budget_state.cost_credits': 5})
        for surface, module in CHECKERS.items():
            with self.subTest(surface=surface, case='sound'):
                result = self.verify(module, honest)
                self.assertTrue(result['valid'], result['reasons'])
                self.assertEqual(self.pack_cli(surface, json.dumps(honest))[0], 0)
            for dotted, value in lies.items():
                for lie in (value, 'allowed') if dotted.endswith('decision') else (value,):
                    with self.subTest(surface=surface, field=dotted, lie=lie):
                        result = self.verify(module, with_outer(honest, dotted, lie))
                        self.assertFalse(result['valid'])
                        self.assertTrue(result['checks']['signature_valid'])
                        self.assertTrue(any(f'pack.{dotted} ' in reason or dotted.startswith('budget_state.') and 'budget_state' in reason
                                            for reason in result['reasons']), result['reasons'])

    def lying_pack(self):
        pack = copy.deepcopy(self.pack)
        pack.update(tenant_id=OTHER, request_id='another-request')
        pack['correlation'].update(decision='denied', decision_reason='policy_denied', tenant_id=OTHER,
                                   route_or_tool='/another', request_id='another-request')
        pack['request_context'].update(tenant_id=OTHER, method='GET', path='/another',
                                       route_or_tool='/another', request_id='another-request')
        return rehash(pack)

    def test_cli_refuses_an_outer_part_that_names_another_decision_tool_and_account(self):
        for surface in CHECKERS:
            with self.subTest(surface=surface):
                self.assertEqual(self.pack_cli(surface, json.dumps(self.pack))[0], 0)
                code, result = self.pack_cli(surface, json.dumps(self.lying_pack()))
                self.assertEqual((code, result['valid']), (1, False))
                self.assertIn('pack_primary_mismatch', result['reason_codes'])

    def test_published_samples_stay_accepted_and_refuse_a_changed_account(self):
        self.assertEqual(len(SAMPLES), 5)
        for path in SAMPLES:
            pack = json.loads(path.read_text())
            self.assertIsInstance(pack['evidence_pack_hash'], str)
            for surface, module in CHECKERS.items():
                with self.subTest(surface=surface, sample=path.name):
                    options = dict(now=pack['issued_at'])
                    result = module.verify_pack(copy.deepcopy(pack), **options)
                    self.assertTrue(result['valid'], result['reasons'])
                    self.assertEqual(result, BEFORE[surface].verify_pack(copy.deepcopy(pack), **options))
                    self.assertFalse(module.verify_pack(with_outer(pack, 'tenant_id', OTHER), **options)['valid'])

    def test_archive_metadata_needs_its_hash_in_both_copies(self):
        for value in ('missing', None, '', 5):
            pack = copy.deepcopy(self.pack)
            del pack['evidence_pack_hash']
            if value != 'missing':
                pack['evidence_pack_hash'] = value
            for surface, module in CHECKERS.items():
                with self.subTest(surface=surface, value=value):
                    self.assertFalse(self.verify(module, pack)['valid'])
        # A Pack that was never archived has neither, and still passes.
        for field in CHECKERS['demo'].ARCHIVE_FIELDS:
            pack.pop(field, None)
        for surface, module in CHECKERS.items():
            self.assertTrue(self.verify(module, pack)['valid'], surface)

    # ---- a name written twice ----

    def repeated(self, text):
        """The same JSON with one name written twice, at different places."""
        start = text.index('{', text.index('"receipts"')) + 1
        meta = text.index('{', text.index('"metadata"', start)) + 1
        yield 'signed decision', text[:start] + '"decision":"denied",' + text[start:]
        yield 'same value', text[:start] + '"decision":"allowed",' + text[start:]
        yield 'other case', text[:start] + '"Decision":"denied",' + text[start:]
        yield 'escaped name', text[:start] + '"\\u0064ecision":"denied",' + text[start:]
        yield 'nested', text[:meta] + '"tenant_id":"another",' + text[meta:]
        yield 'outer', '{"tenant_id":"another",' + text[1:]
        yield 'schema version', '{"schema_version":"satgate.receipt.v2",' + text[1:]

    def test_pack_that_writes_a_name_twice_is_refused(self):
        text = json.dumps(self.pack)
        for surface in CHECKERS:
            for name, changed in self.repeated(text):
                with self.subTest(surface=surface, case=name):
                    self.assertNotEqual(changed, text)
                    code, result = self.pack_cli(surface, changed)
                    self.assertEqual((code, result['valid'], result['reason_codes']), (2, False, ['invalid_input']))

    def repeated_keys(self):
        path = self.directory / 'repeated.json'
        path.write_text(json.dumps(self.f.jwks).replace('"x":', '"x": "another", "x":'))
        return path

    def test_key_file_that_writes_a_name_twice_is_refused(self):
        for surface in CHECKERS:
            with self.subTest(surface=surface):
                code, result = self.pack_cli(surface, json.dumps(self.pack), self.repeated_keys())
                self.assertEqual((code, result['valid']), (2, False))
        code, result = self.record_cli(records.text(*self.record()), self.repeated_keys())
        self.assertEqual((code, result['valid']), (2, False))

    def test_pack_checker_still_works_without_its_sibling_files(self):
        for surface in CHECKERS:
            alone = self.directory / surface
            alone.mkdir()
            script = shutil.copy(ROOT / surface / 'verify_evidence_pack.py', alone)
            text = json.dumps(self.pack)
            self.assertEqual(self.cli(script, text)[0], 0, surface)
            self.assertEqual(self.cli(script, next(self.repeated(text))[1])[0], 2, surface)

    # ---- the record checker ----

    def record(self, **terminal):
        b = records.Builder(self.f)
        receipt = b.base(self.f.receipt(*EVALUATED), 10)
        receipt['metadata'].update(method='POST', path='/synthetic/path')
        packs = [gateway_pack(self.f, EVALUATED, receipt)]
        return packs, b.manifest(packs, **terminal)

    def test_record_with_a_lying_line_is_refused(self):
        packs, manifest = self.record()
        self.assertEqual(self.record_cli(records.text(packs, manifest))[0], 0)
        packs[0]['correlation']['decision'] = 'denied'
        rehash(packs[0])
        code, result = self.record_cli(records.text(packs, manifest))
        self.assertEqual((code, result['status']), (1, 'invalid'))
        self.assertIn('pack_primary_mismatch', result['problems'][0]['message'])

    def test_record_line_that_writes_a_name_twice_is_refused(self):
        packs, manifest = self.record()
        line, last = records.text(packs, manifest).splitlines()
        cases = [(name, changed + '\n' + last) for name, changed in self.repeated(line)]
        cases.append(('last line', line + '\n{"count":99,' + last[1:]))
        for name, text in cases:
            with self.subTest(case=name):
                code, result = self.record_cli(text)
                self.assertEqual((code, result['status']), (1, 'invalid'))
                self.assertIn('writes the same name twice', result['problems'][0]['message'])

    def test_record_made_before_its_range_was_over_warns_and_keeps_its_status(self):
        cut = dict(schema_version=records.REC.TRUNCATED_SCHEMA, truncated=True, truncation_reason='test_cutoff')
        for terminal, status, exit_code in (({}, 'complete', 0), (cut, 'truncated', 4)):
            for generated_at, warned in (('2026-01-01T23:59:59Z', True), (records.TO, False),
                                         ('2026-01-02T00:00:01Z', False)):
                with self.subTest(status=status, generated_at=generated_at):
                    code, result = self.record_cli(records.text(*self.record(generated_at=generated_at, **terminal)))
                    self.assertEqual((code, result['status'], result['problems']), (exit_code, status, []))
                    self.assertEqual([w['code'] for w in result['warnings']],
                                     ['range_not_over_when_made'] if warned else [])

    def test_range_warning_compares_every_digit_written(self):
        cut = dict(schema_version=records.REC.TRUNCATED_SCHEMA, truncated=True, truncation_reason='test_cutoff')
        for to, generated_at, warned in (
                ('2026-01-02T00:00:00.000000001Z', '2026-01-02T00:00:00Z', True),
                ('2026-01-02T00:00:00.0000005Z', '2026-01-02T00:00:00.00000049Z', True),
                ('2026-01-02T00:00:00.000000001Z', '2026-01-02T01:00:00+01:00', True),
                ('2026-01-02T00:00:00.000000001Z', '2026-01-02T01:00:00.000000001+01:00', False),
                ('2026-01-02T00:00:00.000000001Z', '2026-01-02T00:00:00.000000002Z', False),
                ('2026-01-02T00:00:00.10Z', '2026-01-02T00:00:00.1Z', False),
                ('2026-01-02T00:00:00.9Z', '2026-01-02T00:00:01Z', False)):
            for terminal, status, exit_code in (({}, 'complete', 0), (cut, 'truncated', 4)):
                with self.subTest(status=status, to=to, generated_at=generated_at):
                    code, result = self.record_cli(records.text(*self.record(to=to, generated_at=generated_at, **terminal)))
                    self.assertEqual((code, result['status'], result['problems']), (exit_code, status, []))
                    self.assertEqual([w['code'] for w in result['warnings']],
                                     ['range_not_over_when_made'] if warned else [])


if __name__ == '__main__':
    unittest.main()
