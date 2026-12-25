"""A signatures file beside a pack changes nothing for the pack checkers.

Run: python -B -m unittest discover -s tools -p 'test_pq_signatures_beside_pack.py' -v
"""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
DATA = ROOT / 'tools/pq-receipt-check/testdata'


class SignaturesBesidePack(unittest.TestCase):
    def check(self, surface, pack):
        env = dict(os.environ, PYTHONPATH=str(ROOT / 'demo/_vendor'), PYTHONDONTWRITEBYTECODE='1')
        proc = subprocess.run(
            [sys.executable, '-B', str(ROOT / surface / 'verify_evidence_pack.py'), str(pack), '--now', '2026-12-02T00:00:00Z',
             '--require-trusted-issuer', '--jwks-file', str(DATA / 'jwks.json')],
            capture_output=True, text=True, env=env, timeout=60)
        return proc.returncode, proc.stdout, proc.stderr

    def test_same_answer_with_and_without(self):
        sound = (DATA / 'pack.json').read_text()
        cases = {
            'pack': (sound, 0),
            'pack of two': ((DATA / 'pack-of-two.json').read_text(), 0),
            'changed pack': (sound.replace('"example_tool"', '"another_tool"'), 1),
        }
        for surface in ('tools', 'demo'):
            for name, (text, code) in cases.items():
                with self.subTest(surface=surface, case=name), tempfile.TemporaryDirectory() as directory:
                    pack = Path(directory) / 'pack.json'
                    pack.write_text(text)
                    alone = self.check(surface, pack)
                    shutil.copy(DATA / 'signatures.json', directory)
                    self.assertEqual(self.check(surface, pack), alone)
                    self.assertEqual(alone[0], code, alone[1])


if __name__ == '__main__':
    unittest.main()
