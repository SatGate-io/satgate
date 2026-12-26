"""Exercise the receipt-bundle-v3 download outside the repository, without network.

It has to do two things the older downloads do not: accept a held receipt, and
refuse a file that contradicts itself. Everything else that the older download
accepts has to stay accepted. Synthetic keys and artifacts only.
Run: python -B -m unittest discover -s tools -p 'test_checker_bundle_v3.py' -v
"""
import copy
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

import test_checker_bundle_v2 as v2
import test_checker_contradictions as contradictions
import test_held_receipt_names as names
import test_order_controls_receipts as controls
import test_paid_rail as paid
import test_reader_compatibility as matrix
import test_receipt_record as records
import test_unavailable_check_receipts as unavailable
import test_x402_rail as x402

TOOLS = Path(__file__).resolve().parent
NEW, OLD = 'receipt-bundle-v3', 'unavailable-check-v1'
# tools/ may gain checks after this release; the release stays as it was.
# Since this release: a missing package is said plainly instead of stopping the import.
CHANGED_SINCE = {'verify_evidence_pack.py', 'verify_receipt_record.py', 'receipt_bundle_v2.py', 'receipt_decision_v2.py', 'receipt_observation_v2.py'}
RANGE_WARNING = 'range_not_over_when_made'

# The v2 guard, which also records any attempt to open a file of this repository's readers.
GUARD = v2.GUARD.replace('''sys.addaudithook(audit)
''', '''def opened(event, args):
    if event == 'open' and isinstance(args[0], str):
        path = os.path.realpath(args[0])
        if any(path.startswith(root + os.sep) for root in os.environ['REPOSITORY_READERS'].split(os.pathsep)):
            Path(os.environ['REPOSITORY_ATTEMPT']).touch()
            raise AssertionError('repository_file_opened')

sys.addaudithook(audit)
sys.addaudithook(opened)
''')


def held(f):
    receipt = paid.verified_not_evaluated(f)
    receipt.update(decision='held', decision_reason='held_for_approval', denial_code='APPROVAL_REQUIRED',
                   approval_id='apr_0123456789abcdef01234567')
    receipt['metadata'].update(method='POST', path='/synthetic/path')
    return receipt


def held_pack(f, receipt=None):
    """A held Pack with every outer field the gateway writes."""
    return contradictions.gateway_pack(f, None, receipt or held(f), lambda r: paid.verified_not_evaluated_pack(f, r))


def without_range_warning(result):
    """The record verdict, without the one warning the newer reader adds."""
    result = copy.deepcopy(result)
    result['warnings'] = [w for w in result.get('warnings', []) if w['code'] != RANGE_WARNING]
    return result


class CheckerBundleV3(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(tmp.cleanup)
        cls.tmp = Path(tmp.name).resolve()
        cls.work = cls.tmp / 'work'
        cls.work.mkdir()
        cls.guard = cls.tmp / 'guard.py'
        cls.guard.write_text(GUARD)
        cls.attempts = [cls.tmp / 'socket-attempt', cls.tmp / 'repository-attempt']
        cls.env = dict(os.environ, SOCKET_ATTEMPT=str(cls.attempts[0]), REPOSITORY_ATTEMPT=str(cls.attempts[1]),
                       REPOSITORY_READERS=os.pathsep.join([str(TOOLS), str(TOOLS.parent / 'demo')]))
        cls.env.pop('PYTHONPATH', None)
        cls.downloads = {name: shutil.copytree(v2.BUNDLES / name, cls.tmp / name) for name in (NEW, OLD)}
        cls.goldens = json.loads(matrix.GOLDENS.read_text())

    def setUp(self):
        self.f = paid.Fixture()
        self.b = records.Builder(self.f)

    def run_checker(self, bundle, script, text, jwks=None, now=paid.NOW):
        """As a person runs it: both files from the download folder, an issuer key file, nothing else."""
        keys = self.work / 'issuer-jwks.json'
        keys.write_text(json.dumps(jwks or self.f.jwks))
        source = self.work / 'input.json'
        source.write_text(text)
        proc = subprocess.run(
            [sys.executable, '-B', str(self.guard), str(Path(self.downloads[bundle]) / script), str(source),
             '--jwks-file', str(keys), '--require-trusted-issuer', '--now', now],
            cwd=self.work, env=self.env, text=True, capture_output=True, timeout=60)
        self.assertFalse(any(path.exists() for path in self.attempts), proc.stderr)
        self.assertNotIn('Traceback', proc.stderr)
        return proc.returncode, json.loads(proc.stdout)

    def check_pack(self, bundle, pack):
        return self.run_checker(bundle, 'verify_evidence_pack.py', json.dumps(pack))

    def check_record(self, bundle, packs, **manifest):
        return self.run_checker(bundle, 'verify_receipt_record.py', records.text(packs, self.b.manifest(packs, **manifest)))

    def test_download_matches_its_hashes_and_the_tools_sources(self):
        download = v2.BUNDLES / NEW
        self.assertEqual({p.name for p in download.iterdir()}, v2.FILES)
        # test_reader_compatibility.py pins this list by its own digest.
        entries = dict(line.split('  ', 1)[::-1] for line in (download / 'SHA256SUMS').read_text().splitlines())
        self.assertEqual(set(entries), v2.FILES - {'SHA256SUMS'})
        for name, digest in entries.items():
            data = (download / name).read_bytes()
            self.assertEqual(hashlib.sha256(data).hexdigest(), digest, name)
            if name not in CHANGED_SINCE:
                self.assertEqual(data, (TOOLS / name).read_bytes(), name)

    def test_it_is_in_the_inventory_and_needs_no_deliberate_difference(self):
        digest = hashlib.sha256((v2.BUNDLES / NEW / 'SHA256SUMS').read_bytes()).hexdigest()
        self.assertEqual(matrix.IMMUTABLE_BUNDLE_MANIFESTS[NEW], digest)
        self.assertIn(NEW, matrix.V2_PACK_READERS)
        rows = [line for line in (TOOLS / 'READER-COMPATIBILITY.md').read_text().splitlines()
                if line.startswith(f'| `tools/checker-bundles/{NEW}/')]
        self.assertEqual(len(rows), 2)
        self.assertIn(f'`{digest}`', rows[1])
        self.assertNotIn(NEW, {reader for readers, _, _, _ in matrix.DELIBERATE_V1_DIFFERENCES for reader in readers})

    def every_kind(self):
        """One agent's day: allowed, refused, not checkable, paid and waiting for approval."""
        packs = [self.b.allowed(10), self.b.refused(20)]
        packs += [self.b.pack(self.b.base(unavailable.refusal(self.f, reason), 30 + n))
                  for n, reason in enumerate(unavailable.REASONS)]
        # A USDC receipt names no agent key, so it is never a line of an agent's record.
        packs += [self.f.pack(self.b.base(self.f.receipt('allowed', 'budget_authorized'), 40)),
                  self.f.pack(self.b.base(self.f.receipt('paid'), 41)), self.b.opener(42)]
        return packs, held_pack(self.f, self.b.base(held(self.f), 50)), [self.b.closer(80), self.b.gap(90)]

    def test_record_with_every_kind_is_complete_and_the_older_download_refuses_only_the_held_line(self):
        before, waiting, after = self.every_kind()
        packs = [*before, waiting, *after]
        manifest = dict(windows=[records.window_entry(before[-1], after[0], 5)], generated_at=records.TO)
        code, result = self.check_record(NEW, packs, **manifest)
        self.assertEqual((code, result['status'], result['problems'], [w['code'] for w in result['warnings']]),
                         (0, 'complete', [], ['calls_without_receipts']))
        self.assertTrue(result['valid'] and result['complete'] and result['trusted_issuer_valid'])
        self.assertEqual({p['decision'] for p in packs}, {'allowed', 'denied', 'paid', 'held'})
        for pack in packs:
            with self.subTest(kind=(pack['decision'], pack['decision_reason'])):
                self.assertEqual(self.check_pack(NEW, pack)[0], 0)
                self.assertEqual(self.check_pack(OLD, pack)[0], 1 if pack is waiting else 0)

        # What the older download says about the same record: invalid, for that one line.
        code, result = self.check_record(OLD, packs, **manifest)
        self.assertEqual((code, result['status'], result['valid']), (1, 'invalid', False))
        self.assertEqual([(p['code'], p.get('line')) for p in result['problems']],
                         [('receipt_invalid', packs.index(waiting) + 1), ('receipt_hashes_mismatch', None),
                          ('counts_by_reason_mismatch', None)])
        # Without the held line the two downloads give the same verdict.
        self.assertEqual(self.check_record(NEW, before + after, **manifest),
                         self.check_record(OLD, before + after, **manifest))

    def test_a_held_receipt_is_refused_when_its_outer_part_contradicts_it(self):
        honest = held_pack(self.f, self.b.base(held(self.f), 10))
        self.assertEqual(self.check_pack(NEW, honest)[0], 0)
        self.assertEqual(self.check_record(NEW, [honest])[0], 0)
        for field, lie in (('decision', 'allowed'), ('decision_reason', 'policy_allowed'), ('route_or_tool', '/another'),
                           ('tenant_id', contradictions.OTHER), ('correlation.decision', 'allowed'),
                           ('correlation.decision_reason', 'policy_allowed'), ('correlation.receipt_id', 'another-receipt'),
                           ('request_context.path', '/another'), ('budget_state.cost_credits', 5)):
            with self.subTest(field=field):
                pack = contradictions.with_outer(honest, field, lie)
                code, result = self.check_pack(NEW, pack)
                self.assertEqual((code, result['valid'], result['checks']['signature_valid']), (1, False, True))
                self.assertTrue(any(field.split('.')[0] in reason for reason in result['reasons']), result['reasons'])
                code, result = self.check_record(NEW, [pack])
                self.assertEqual((code, result['status']), (1, 'invalid'))
        # The signed held pair itself: nothing else goes with it.
        for change in (dict(decision='allowed'), dict(decision_reason='policy_allowed'), dict(denial_code='RATE_LIMITED'),
                       dict(approval_id='another'), dict(rail='l402')):
            with self.subTest(signed=change):
                receipt = held(self.f)
                receipt.update(change)
                self.assertEqual(self.check_pack(NEW, held_pack(self.f, receipt))[0], 1)

    def test_a_held_receipt_with_a_spend_field_is_refused_alone_and_in_a_record(self):
        for name, change in controls.HELD_WITH_SPEND.items():
            with self.subTest(case=name):
                receipt = self.b.base(held(self.f), 10)
                for field, value in copy.deepcopy(change).items():
                    if field in ('metadata', 'policy'):
                        receipt[field].update(value)
                    else:
                        receipt[field] = value
                pack = held_pack(self.f, receipt)
                code, result = self.check_pack(NEW, pack)
                self.assertEqual((code, result['reason_codes'], result['checks']['signature_valid']),
                                 (1, ['invalid_approval_hold'], True))
                code, result = self.check_record(NEW, [pack])
                self.assertEqual((code, result['status']), (1, 'invalid'))

    def test_a_held_receipt_is_a_closed_list_alone_and_in_a_record(self):
        everything = self.b.base(names.whole_hold(self.f, names.SOUND_SHAPES['everything']), 10)
        honest = held_pack(self.f, everything)
        self.assertEqual((self.check_pack(NEW, honest)[0], self.check_record(NEW, [honest])[0]), (0, 0))
        for name in names.CLAIMS:
            for part, pack in (('signed', held_pack(self.f, {**everything, name: '12.01'})),
                               ('outer', contradictions.with_outer(honest, name, '12.01'))):
                with self.subTest(name=name, part=part):
                    code, result = self.check_pack(NEW, pack)
                    self.assertEqual((code, result['reason_codes'], result['checks']['signature_valid']), (1, ['invalid_approval_hold'], True))
                    code, result = self.check_record(NEW, [pack])
                    self.assertEqual((code, result['status']), (1, 'invalid'))

    def test_dollar_limits_without_a_balance_are_accepted(self):
        for name, change in names.WRITTEN.items():
            with self.subTest(form=name):
                pack = self.b.allowed(10, **change)
                self.assertEqual((self.check_pack(NEW, pack)[0], self.check_record(NEW, [pack])[0]), (0, 0))
        self.assertEqual(self.check_pack(NEW, self.b.allowed(20, **names.CHANGED['extra name remaining']))[0], 1)

    def test_values_of_the_wrong_type_are_answered(self):
        packs = [self.b.allowed(10)]
        for value in ([], {}):
            text = records.text(packs, dict(self.b.manifest(packs), key_hash=value))
            code, result = self.run_checker(NEW, 'verify_receipt_record.py', text)  # Fails on a traceback.
            self.assertEqual((code, result['status']), (1, 'invalid'))

    def test_every_compatibility_vector_gets_the_whole_answer_of_the_tools_reader(self):
        options = dict(jwks=self.goldens['jwks'], require_trusted_issuer=True, now=self.goldens['now'])
        tools, bundle = (matrix.load_pack(path / 'verify_evidence_pack.py', name) for path, name in (
            (TOOLS, 'v3_tools'), (Path(self.downloads[NEW]), 'v3_bundle')))
        for case in self.goldens['packs']:
            with self.subTest(vector=case['name']):
                self.assertEqual(bundle.verify_pack(copy.deepcopy(case['pack']), **options),
                                 tools.verify_pack(copy.deepcopy(case['pack']), **options))
        # Record verdicts are compared cell by cell in test_reader_compatibility.py.
        self.assertIn(NEW, matrix.RECORD_READERS)

    def older_vectors(self):
        """Every signed receipt the older download was released with, and every one published since."""
        yield from ((case['name'], case['pack'], self.goldens['jwks']) for case in self.goldens['packs'])
        for corpus in (paid.signed_corpus, x402.x402_corpus):
            yield from ((name, pack, self.f.jwks) for name, pack, _ in corpus(self.f))
        for name, mutate, reason in (('spend refusal', controls.refusal, ('denied', 'policy_denied')),
                                     ('spend total', controls.allowed_with_total, ('allowed', 'budget_authorized')),
                                     ('shared refusal', controls.shared_refusal, ('denied', 'policy_denied')),
                                     ('shared total', controls.shared_allowed, ('allowed', 'budget_authorized')),
                                     ('older approval refusal', controls.approval_hold, ('denied', 'policy_denied'))):
            yield name, self.f.archive(self.f.pack(mutate(self.f.receipt(*reason)))), self.f.jwks
        for profile in (contradictions.EVALUATED, contradictions.NO_BALANCE, contradictions.PROJECTED, contradictions.LOOP):
            yield f'gateway {profile}', contradictions.honest_pack(self.f, profile), self.f.jwks
        yield from ((path.name, json.loads(path.read_text()), None) for path in contradictions.SAMPLES)

    def test_nothing_sound_that_the_older_download_accepts_becomes_invalid(self):
        old, new = (matrix.load_pack(Path(self.downloads[name]) / 'verify_evidence_pack.py', 'v3_against_' + str(n))
                    for n, name in enumerate((OLD, NEW)))
        accepted = 0
        for name, pack, jwks in self.older_vectors():
            options = dict(jwks=jwks, require_trusted_issuer=jwks is not None, now=pack['issued_at'] if jwks is None else paid.NOW)
            before = old.verify_pack(copy.deepcopy(pack), **options)
            if before['valid']:
                accepted += 1
                with self.subTest(pack=name):
                    self.assertEqual(new.verify_pack(copy.deepcopy(pack), **options), before)
        self.assertGreaterEqual(accepted, 60)

        # The same receipts as lines of an agent's record, and the published records.
        # A golden Pack names no agent key, so each receipt gets one and is signed again.
        cases = [(case['name'], case['text'], self.goldens['jwks']) for case in self.goldens['records'] if case['status']]
        for case in self.goldens['packs']:
            if case['valid']:
                receipt = self.b.base(case['pack']['receipts'][0], 10)
                receipt['metadata']['public_key_ed25519_b64'] = self.f.x
                strict = receipt['budget'].get('spend_mode') == 'not_evaluated'
                pack = paid.verified_not_evaluated_pack(self.f, receipt) if strict else self.f.pack(receipt)
                if 'request_id' in pack:  # The fixture writes its own fixed id there.
                    pack['request_id'] = receipt['metadata']['request_id']
                cases.append((case['name'], records.text([pack], self.b.manifest([pack], issuer=receipt['issuer'])), self.f.jwks))
        kept = set()
        for name, text, jwks in cases:
            (old_code, before), (new_code, after) = (
                self.run_checker(bundle, 'verify_receipt_record.py', text, jwks) for bundle in (OLD, NEW))
            if old_code in (0, 4):
                kept.add(name)
                with self.subTest(record=name):
                    self.assertEqual(new_code, old_code)
                    self.assertEqual(without_range_warning(after), without_range_warning(before))
        self.assertLessEqual({'complete-all-shapes', 'truncated-all-shapes', 'allowed/budget_authorized', 'free-allow',
                              'paid/payment_verified/l402', 'spend-refusal', 'shared-allow', 'approval-hold'}, kept)
        self.assertGreaterEqual(len(kept), 25)

    def test_what_only_the_newer_download_refuses_is_a_named_stricter_rule(self):
        honest = contradictions.gateway_pack(self.f, contradictions.EVALUATED)
        text = json.dumps(honest)
        no_hash = {name: value for name, value in honest.items() if name != 'evidence_pack_hash'}
        lying = contradictions.with_outer(honest, 'correlation.decision', 'denied')
        for rule, changed, code, reason in (
                ('the outer part contradicts the signed receipt', json.dumps(lying), 1, 'pack_primary_mismatch'),
                ('archive metadata without its hash', json.dumps(no_hash), 1, 'evidence_pack_hash_mismatch'),
                ('a name written twice', '{"tenant_id":"another",' + text[1:], 2, 'invalid_input')):
            with self.subTest(rule=rule):
                self.assertEqual(self.run_checker(OLD, 'verify_evidence_pack.py', changed)[0], 0)
                actual, result = self.run_checker(NEW, 'verify_evidence_pack.py', changed)
                self.assertEqual((actual, result['valid'], result['reason_codes']), (code, False, [reason]))
        # A record made before its range was over: a warning, not a refusal.
        packs = [self.b.allowed(10)]
        for bundle, warnings in ((OLD, []), (NEW, [RANGE_WARNING])):
            code, result = self.check_record(bundle, packs)
            self.assertEqual((code, result['status'], [w['code'] for w in result['warnings']]), (0, 'complete', warnings))


if __name__ == '__main__':
    unittest.main()
