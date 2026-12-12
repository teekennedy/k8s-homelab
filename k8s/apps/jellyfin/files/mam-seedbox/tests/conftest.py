import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

from mam_seedbox import Seedbox


class Stub:
    """An HTTP server answering every GET with the configured response."""

    def __init__(self):
        self.status = 200
        self.body: dict = {}
        self.headers: dict[str, str] = {}
        self.cookies: list[str] = []
        self.user_agents: list[str] = []
        stub = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                stub.cookies.append(self.headers.get("Cookie", ""))
                stub.user_agents.append(self.headers.get("User-Agent", ""))
                data = json.dumps(stub.body).encode()
                self.send_response(stub.status)
                for name, value in stub.headers.items():
                    self.send_header(name, value)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *args):
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_port}/"
        threading.Thread(
            target=self.server.serve_forever, args=(0.05,), daemon=True
        ).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


@pytest.fixture
def gluetun():
    stub = Stub()
    stub.body = {"public_ip": "203.0.113.1", "organization": "Example VPN"}
    yield stub
    stub.close()


@pytest.fixture
def mam():
    stub = Stub()
    stub.body = {"Success": True, "msg": "Completed"}
    yield stub
    stub.close()


@pytest.fixture
def session(tmp_path):
    """The mounted secret's mam_id file. Not created until a test writes it."""
    return tmp_path / "secret/mam_id"


@pytest.fixture
def make_seedbox(tmp_path, session, gluetun, mam):
    """Builds a Seedbox; each call is a fresh process sharing the same disk."""

    def make(api_url=None):
        return Seedbox(
            session_file=session,
            state_file=tmp_path / "config/mam-seedbox/state.json",
            api_url=api_url or mam.url,
            gluetun_url=gluetun.url,
        )

    return make
