import gzip
import json
import zlib

import pytest
import requests

from satgate import RedirectRefusedError, SatGateAgentClient, SatGateError
from test_credential_redirects import _Server

LIMIT = 1024 * 1024


@pytest.fixture
def fetch():
    servers = []

    def run(body, content_type="application/json", encoding=None, status=200):
        headers = {"Content-Type": content_type} if content_type is not None else {}
        if encoding:
            headers["Content-Encoding"] = encoding
        server = _Server(answer=lambda *args: (status, headers, body))
        servers.append(server)
        return SatGateAgentClient(server.url(), timeout=2).fetch_jwks()

    yield run
    for server in servers:
        server.close()


def sized_json(size):
    return b'{"keys":[]}' + b" " * (size - len(b'{"keys":[]}'))


@pytest.mark.parametrize("compressed", [False, True])
def test_caps_jwks_body(fetch, compressed):
    body = sized_json(LIMIT + 1)
    with pytest.raises(SatGateError, match="JWKS response is too large"):
        fetch(gzip.compress(body) if compressed else body, encoding="gzip" if compressed else None)


def test_accepts_json_at_the_limit(fetch):
    assert fetch(sized_json(LIMIT), "Application/JSON; charset=UTF-8") == {"keys": []}
    assert fetch(b'{"keys":[]}', "application/jwk-set+json") == {"keys": []}


def test_accepts_supported_compressed_json(fetch):
    assert fetch(gzip.compress(b'{"keys":[]}'), encoding="gzip") == {"keys": []}


def test_rejects_unrequested_encoding(fetch):
    with pytest.raises(SatGateError, match="Unsupported JWKS response encoding"):
        fetch(zlib.compress(b'{"keys":[]}'), encoding="deflate")


def test_rejects_invalid_gzip(fetch):
    with pytest.raises(requests.exceptions.ContentDecodingError, match="Could not decode JWKS response"):
        fetch(b"not gzip", encoding="gzip")


@pytest.mark.parametrize("content_type", ["text/plain", None])
def test_requires_json_media_type(fetch, content_type):
    with pytest.raises(SatGateError, match="JWKS response must be JSON"):
        fetch(b'{"keys":[]}', content_type)


@pytest.mark.parametrize("body", [b"not JSON", json.dumps([]).encode()])
def test_requires_a_json_object(fetch, body):
    with pytest.raises(SatGateError, match="JWKS response must be a JSON object"):
        fetch(body)


def test_http_error_excludes_response_text(fetch):
    with pytest.raises(SatGateError, match=r"^jwks failed: 503$"):
        fetch(b"unavailable", status=503)


@pytest.mark.parametrize("status", [302, 503])
def test_closes_non_success_without_reading_the_body(monkeypatch, status):
    class Body:
        closed = False

        def read(self, *args, **kwargs):
            pytest.fail("response body should not be read")

        def close(self):
            self.closed = True

    body = Body()

    def send(*args, **kwargs):
        response = requests.Response()
        response.status_code = status
        response.headers["Location"] = "/other"
        response.raw = body
        return response

    monkeypatch.setattr(requests.adapters.HTTPAdapter, "send", send)
    error = RedirectRefusedError if status == 302 else SatGateError
    with pytest.raises(error):
        SatGateAgentClient("http://127.0.0.1").fetch_jwks()
    assert body.closed
