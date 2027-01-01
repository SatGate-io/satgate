"""Exercise both standalone checkers through their real CLI and urllib paths."""
from contextlib import redirect_stderr, redirect_stdout
from email.message import Message
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import urllib.request
import urllib.response

from test_paid_rail import Fixture, NOW, VERIFIERS


ORIGINS = {'https://api.satgate.io', 'https://satgate-mcp-saas.fly.dev', 'https://mcp.satgate.io'}
FIRST = 'https://api.satgate.io'
OTHER = 'https://issuer.example'
JWKS_PATH = '/.well-known/jwks.json'
REFUSAL = 'receipt.issuer is not a SatGate address; to trust another issuer, pass its keys with --jwks-url or --jwks-file'


class IssuerDiscovery(unittest.TestCase):
    def setUp(self):
        self.fixture = Fixture()

    def pack(self, issuer, *others):
        pack = self.fixture.pack(dict(self.fixture.receipt(), issuer=issuer))
        for other in others:
            receipt = self.fixture.receipt()
            if other is None:
                del receipt['issuer']
            else:
                receipt['issuer'] = other
            pack['receipts'].append(self.fixture.sign(receipt))
        return pack

    def cli(self, surface, pack, *args, status=200, redirects=None):
        requests = []
        redirects = redirects or {}

        def transport(handler, req):
            url = req.full_url
            requests.append(url)
            headers = Message()
            code = status
            if url in redirects:
                headers['Location'] = redirects[url]
                code = 302
            body = json.dumps(self.fixture.jwks).encode() if code == 200 else b''
            response = urllib.response.addinfourl(io.BytesIO(body), headers, url, code)
            response.msg = 'test response'
            return response

        if not args and surface == 'tools':
            args = ('--require-trusted-issuer', '--discover-jwks')
        out, err = io.StringIO(), io.StringIO()
        with patch('sys.stdin', io.StringIO(json.dumps(pack))), \
             patch.object(urllib.request.HTTPSHandler, 'https_open', transport), \
             patch.object(urllib.request.HTTPHandler, 'http_open', transport), \
             patch.object(urllib.request, '_opener', None), \
             patch('urllib.request.getproxies', return_value={}), \
             patch('socket.socket.connect', side_effect=AssertionError('network forbidden')), \
             redirect_stdout(out), redirect_stderr(err):
            code = VERIFIERS[surface].main(['-', '--now', NOW, *args])
        return code, json.loads(out.getvalue()), requests

    def test_standalone_lists_equal(self):
        for surface, module in VERIFIERS.items():
            with self.subTest(surface=surface):
                self.assertEqual(module.SATGATE_ISSUER_ORIGINS, ORIGINS)

    def test_listed_discovery_uses_origin_only(self):
        for surface in VERIFIERS:
            for origin in sorted(ORIGINS):
                for issuer in (origin, origin + '/', origin + '/path?query=value',
                               origin.upper() + ':443/path?query=value'):
                    with self.subTest(surface=surface, issuer=issuer):
                        code, result, requests = self.cli(surface, self.pack(issuer, issuer))
                        self.assertEqual(requests, [origin + JWKS_PATH])
                        self.assertEqual(code, 0, result)
                        self.assertTrue(result['valid'])
                        self.assertTrue(result['trusted_issuer_valid'])

    def test_unlisted_refusal_is_exact_and_never_fetches(self):
        for surface in VERIFIERS:
            for issuer in (OTHER, FIRST + '.example', FIRST + '.', 'https://api-satgate.io',
                           'https://api%2esatgate.io', OTHER + '/api.satgate.io',
                           OTHER + '?issuer=' + FIRST, 'https://8.8.8.8',
                           'https://@api.satgate.io', FIRST + '#'):
                with self.subTest(surface=surface, issuer=issuer):
                    code, result, requests = self.cli(surface, self.pack(issuer))
                    self.assertEqual(requests, [])
                    self.assertEqual(code, 1)
                    self.assertFalse(result['valid'])
                    self.assertFalse(result['trusted_issuer_valid'])
                    self.assertIn('issuer_not_satgate', result['reason_codes'])
                    self.assertIn(REFUSAL, result['reasons'])

    def test_existing_invalid_issuer_checks_run_first(self):
        for surface in VERIFIERS:
            for issuer in ('http://api.satgate.io', FIRST + ':444', FIRST + '#fragment',
                           'https://user:pw@api.satgate.io', 'https://127.0.0.1'):
                with self.subTest(surface=surface, issuer=issuer):
                    code, result, requests = self.cli(surface, self.pack(issuer))
                    self.assertEqual(requests, [])
                    self.assertEqual(code, 1)
                    self.assertFalse(result['valid'])
                    self.assertEqual(result['reason_codes'][0], 'invalid_issuer')
                    self.assertNotIn('issuer_not_satgate', result['reason_codes'])

    def test_every_receipt_is_checked_before_key_request(self):
        for surface in VERIFIERS:
            for other, reason in ((OTHER, 'issuer_not_satgate'),
                                  (FIRST + ':444', 'invalid_issuer'),
                                  (None, 'trusted_issuer_required')):
                with self.subTest(surface=surface, later_issuer=other):
                    code, result, requests = self.cli(surface, self.pack(FIRST, FIRST, other))
                    self.assertEqual(requests, [])
                    self.assertEqual(code, 1)
                    self.assertFalse(result['valid'])
                    self.assertIn(reason, result['reason_codes'])

    def test_discovery_redirects_stay_on_the_initial_https_origin(self):
        start, hop = FIRST + JWKS_PATH, FIRST + '/hop'
        for surface in VERIFIERS:
            pack = self.pack(FIRST)
            for target in (OTHER + '/keys', 'https://mcp.satgate.io/keys',
                           '//issuer.example/keys', 'http://api.satgate.io/keys',
                           FIRST + ':444/keys', 'https://user@api.satgate.io/keys'):
                with self.subTest(surface=surface, target=target):
                    failure = self.cli(surface, pack, status=503)
                    result = self.cli(surface, pack, redirects={start: '/hop', hop: target})
                    self.assertEqual(result[2], [start, hop])
                    self.assertEqual(result[:2], failure[:2])
                    self.assertEqual(result[1]['reason_codes'], ['invalid_input'])
            with self.subTest(surface=surface, target='same origin'):
                end = 'https://API.SATGATE.IO:443/keys'
                code, result, requests = self.cli(surface, pack, redirects={start: '/hop', hop: end})
                self.assertEqual(requests, [start, hop, end])
                self.assertEqual(code, 0, result)
                self.assertTrue(result['trusted_issuer_valid'])

    def test_reader_key_sources_and_integrity_mode_are_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            keyfile = Path(tmp) / 'keys.json'
            keyfile.write_text(json.dumps(self.fixture.jwks))
            pack = self.pack(OTHER)
            url, target = OTHER + '/keys', 'https://keys.example/keys'
            for surface in VERIFIERS:
                strict = ('--require-trusted-issuer',) if surface == 'tools' else ()
                for args, requests, trusted in (
                    (strict + ('--discover-jwks', '--jwks-file', str(keyfile)), [], True),
                    (strict + ('--discover-jwks', '--jwks-url', url), [url, target], True),
                    (('--allow-embedded-key',) if surface == 'demo' else ('--pretty',), [], False),
                ):
                    with self.subTest(surface=surface, args=args):
                        code, result, seen = self.cli(surface, pack, *args, redirects={url: target})
                        self.assertEqual(seen, requests)
                        self.assertEqual(code, 0, result)
                        self.assertIs(result['trusted_issuer_valid'], trusted)
                with self.subTest(surface=surface, wrong_origin=True):
                    code, result, seen = self.cli(surface, pack, *strict, '--jwks-url', target)
                    self.assertEqual(seen, [target])
                    self.assertEqual(code, 1)
                    self.assertIn('jwks_issuer_mismatch', result['reason_codes'])
