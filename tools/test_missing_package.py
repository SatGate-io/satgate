"""A missing Python package is said plainly and is never a verdict about a receipt."""
import json
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
RFC8785 = "Signatures could not be checked because the Python package 'rfc8785' is not installed. Install it with: pip install rfc8785"
# Runs one checker as a program in a Python where the named packages cannot be imported.
RUN = """
import runpy, sys
missing = set(filter(None, sys.argv[1].split(",")))
class Missing:
    def find_spec(self, name, path=None, target=None):
        if name.partition(".")[0] in missing:
            raise ModuleNotFoundError(f"No module named {name!r}", name=name)
sys.meta_path.insert(0, Missing())
script = sys.argv[2]
sys.argv = sys.argv[2:]
sys.path.insert(0, script.rpartition("/")[0])
runpy.run_path(script, run_name="__main__")
"""


class MissingPackageTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root)
        for folder in ("demo", "tools"):  # the checkers as downloaded files, with no vendored package beside them
            (self.root / folder).mkdir()
            for source in (ROOT / folder).glob("*.py"):
                shutil.copy(source, self.root / folder / source.name)
        (self.root / "answer.json").write_text("{}")
        (self.root / "keys.json").write_text(json.dumps({"keys": []}))

    def run_checker(self, script, missing, *options):
        return subprocess.run([sys.executable, "-B", "-c", RUN, missing, str(self.root / script), str(self.root / "answer.json"),
                               "--jwks-file", str(self.root / "keys.json"), *options], capture_output=True, text=True, timeout=60)

    def test_missing_rfc8785_gives_the_sentence_and_exit_3(self):
        for script, options in (("demo/verify_agent_receipt.py", ()), ("demo/verify_agent_receipt.py", ("--require-order",)),
                                ("demo/verify_evidence_pack.py", ()), ("demo/verify_evidence_pack.py", ("--agent-receipt",)),
                                ("tools/verify_agent_receipt.py", ()), ("tools/verify_evidence_pack.py", ()), ("tools/verify_receipt_record.py", ())):
            with self.subTest(script=script, options=options):
                result = self.run_checker(script, "rfc8785", *options)
                self.assertEqual(result.stdout.strip(), RFC8785, result.stderr)
                self.assertEqual(result.returncode, 3)
                self.assertNotIn("Traceback", result.stderr)

    def test_missing_cryptography_is_no_verdict_either(self):
        for script in ("demo/verify_agent_receipt.py", "demo/verify_evidence_pack.py", "tools/verify_evidence_pack.py", "tools/verify_receipt_record.py"):
            with self.subTest(script=script):
                result = self.run_checker(script, "cryptography")
                self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
                self.assertIn("cryptography", result.stdout)
                self.assertNotIn("Traceback", result.stderr)

    def test_with_both_packages_the_input_is_judged(self):
        for script in ("demo/verify_agent_receipt.py", "demo/verify_evidence_pack.py", "tools/verify_evidence_pack.py"):
            with self.subTest(script=script):
                result = self.run_checker(script, "")
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertNotIn("not installed", result.stdout)


if __name__ == "__main__":
    unittest.main()
