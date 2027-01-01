import traceback

import pytest
import requests

from satgate import SatGateAgentClient, SatGateError
from satgate import _http
from satgate._http import send_without_redirects
from test_credential_redirects import _Server
from test_request_url_errors import _closed_port


def test_transport_error_uses_the_prepared_query():
    url = f"http://127.0.0.1:{_closed_port()}/sample?first=url-value"
    with requests.Session() as session:
        session.params = {"shared": "session value"}
        with pytest.raises(requests.ConnectionError) as caught:
            send_without_redirects("GET", url, session=session, timeout=2,
                                   params={"other": "request/value"})
    error = caught.value
    assert "shared=session+value&other=request%2Fvalue" in error.request.url
    rendered = "".join(traceback.format_exception(type(error), error, error.__traceback__))
    for value in ("url-value", "session+value", "request%2Fvalue"):
        assert value not in rendered
    assert "with url: [path and query removed]" in str(error)


@pytest.mark.parametrize("user_info", ["user:password", "user", ":password"])
def test_gateway_rejects_user_information_before_sending(user_info):
    server = _Server()
    try:
        client = SatGateAgentClient(f"http://{user_info}@127.0.0.1:{server.port}", token="sample")
        with pytest.raises(SatGateError, match="URL for .* has a user name or password") as caught:
            client.get("/sample")
        assert type(caught.value).__name__ == "RequestUrlRefusedError"
        assert server.requests == []
    finally:
        server.close()


def test_every_error_in_a_long_or_circular_chain_is_cleaned():
    url = "http://127.0.0.1:9/sample?first=url-value"
    chain = [requests.ConnectionError(f"failed: {url} ({i})") for i in range(60)]
    for outer, inner in zip(chain, chain[1:]):
        outer.__cause__ = inner
    chain[-1].__context__ = chain[0]
    assert _http.hide_url(chain[0], url) is chain[0]
    assert not [error for error in chain if "url-value" in str(error)]
