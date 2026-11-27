"""An in-memory Wizarr that serves the routes configure.py uses.

Responses mimic Wizarr v2026.10.1: WTForms markup, the redirects that signal
success, the CSRF check on FlaskForm routes and the session that /login hands
out under DISABLE_BUILTIN_AUTH.
"""

import hashlib
import json
import re
import threading
from email.parser import BytesParser
from email.policy import HTTP
from html import escape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

import pytest

CSRF = "csrf-token-1"
SESSION = "session-1"


class FakeWizarr:
    def __init__(self):
        self.admin = None  # (username, password)
        self.settings = {
            "server_name": "Wizarr",
            "wizard_acl_enabled": True,
            "expiry_action": "delete",
            "cinema_posters_source": "",
        }
        self.activity_tracking = True
        self.api_keys = {}  # id -> {"name", "hash", "active"}
        self.servers = {}  # id -> dict
        self.steps = {}  # id -> step dict
        self.bundles = {}  # id -> {"name", "description", "steps": [step ids]}
        self.reachable_urls = set()
        self.fail_scans = False
        self.fail_key_deletes = False
        self.requests = []  # (method, path)
        self._ids = iter(range(1, 10_000))

    def next_id(self):
        return next(self._ids)

    def add_step(self, **step):
        step_id = self.next_id()
        self.steps[step_id] = {
            "category": "post_invite",
            "title": None,
            "requires": [],
            "require_interaction": False,
            **step,
        }
        return step_id

    def steps_of(self, server_type):
        return sorted(
            (s for s in self.steps.values() if s["server_type"] == server_type),
            key=lambda s: s["position"],
        )

    def writes(self):
        return [r for r in self.requests if r[0] != "GET"]


class FakeKube:
    def __init__(self, secrets=None):
        self.secrets = dict(secrets or {})  # (namespace, name) -> data
        self.writes = []

    def get_secret(self, namespace, name):
        data = self.secrets.get((namespace, name))
        return dict(data) if data is not None else None

    def write_secret(self, namespace, name, data, *, exists):
        assert exists == ((namespace, name) in self.secrets)
        self.secrets[(namespace, name)] = dict(data)
        self.writes.append((namespace, name))


def _checkbox(name, checked):
    state = " checked" if checked else ""
    return f'<input{state} id="{name}" name="{name}" type="checkbox" value="y">'


def _select(name, choices, value):
    options = "".join(
        f'<option{" selected" if v == value else ""} value="{escape(v)}">{escape(label)}</option>'
        for v, label in choices
    )
    return f'<select id="{name}" name="{name}">{options}</select>'


def _errors(errors):
    return "".join(
        f'<p class="mt-1 text-sm text-red-600 dark:text-red-500">{escape(e)}</p>'
        for e in errors
    )


def make_handler(w: FakeWizarr):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        # -- plumbing

        def _reply(self, status, body=b"", ctype="text/html", headers=None):
            if isinstance(body, str):
                body = body.encode()
            self.send_response(status)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            for k, v in (headers or {}).items():
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(body)

        def _redirect(self, location, headers=None):
            self._reply(302, "", headers={"Location": location, **(headers or {})})

        def _json(self, obj, status=200):
            self._reply(status, json.dumps(obj), "application/json")

        def _form(self):
            length = int(self.headers.get("Content-Length", 0))
            raw = self.rfile.read(length)
            ctype = self.headers.get("Content-Type", "")
            if ctype.startswith("multipart/form-data"):
                msg = BytesParser(policy=HTTP).parsebytes(
                    f"Content-Type: {ctype}\r\n\r\n".encode() + raw
                )
                fields, files = {}, {}
                for part in msg.iter_parts():
                    name = part.get_param("name", header="content-disposition")
                    if part.get_filename():
                        files[name] = part.get_payload(decode=True)
                    else:
                        fields[name] = part.get_payload(decode=True).decode()
                return fields, files
            return {k: v[0] for k, v in parse_qs(raw.decode()).items()}, {}

        def _logged_in(self):
            return f"session={SESSION}" in (self.headers.get("Cookie") or "")

        def _api_ok(self):
            key = self.headers.get("X-API-Key") or ""
            digest = hashlib.sha256(key.encode()).hexdigest()
            return any(k["hash"] == digest and k["active"] for k in w.api_keys.values())

        def _route(self, method):
            url = urlsplit(self.path)
            path, query = url.path, parse_qs(url.query)
            w.requests.append((method, path))
            if path == "/health":
                return self._reply(200 if w.admin else 302, "ok")
            if path.startswith("/setup"):
                return self._setup(method)
            if not w.admin:
                return self._redirect("/setup/")
            if path == "/login":
                return self._redirect("/", {"Set-Cookie": f"session={SESSION}; Path=/"})
            if path.startswith("/api/"):
                if not self._api_ok():
                    return self._json({"error": "Unauthorized"}, 401)
                return self._api(method, path)
            if not self._logged_in():
                return self._redirect("/login")
            form, files = self._form() if method == "POST" else ({}, {})
            return self._admin(method, path, query, form, files)

        def do_GET(self):
            self._route("GET")

        def do_POST(self):
            self._route("POST")

        def do_DELETE(self):
            self._route("DELETE")

        # -- setup

        def _setup(self, method):
            if w.admin:
                return self._redirect("/admin")
            page = (
                f'<form><input id="csrf_token" name="csrf_token" type="hidden" value="{CSRF}">'
                '<input id="username" name="username" type="text" value=""></form>'
            )
            if method == "GET":
                return self._reply(200, page)
            form, _ = self._form()
            pw = form.get("password", "")
            if form.get("csrf_token") != CSRF:
                return self._reply(200, page + _errors(["The CSRF token is missing."]))
            if pw != form.get("confirm") or not re.search(
                r"(?=.*[a-z])(?=.*[A-Z])(?=.*\d)", pw
            ):
                return self._reply(200, page + _errors(["bad password"]))
            w.admin = (form["username"], pw)
            return self._redirect(
                "/admin", {"Set-Cookie": f"session={SESSION}; Path=/"}
            )

        # -- JSON API

        def _api(self, method, path):
            if path == "/api/status":
                return self._json({"users": 0})
            if path == "/api/servers":
                servers = [
                    {
                        "id": i,
                        "name": s["server_name"],
                        "server_type": s["server_type"],
                        "server_url": s["server_url"],
                    }
                    for i, s in w.servers.items()
                ]
                return self._json({"servers": servers, "count": len(servers)})
            if path == "/api/libraries":
                libraries = [
                    {"id": i, "name": "Movies", "server_id": i}
                    for i, s in w.servers.items()
                    if s.get("scanned")
                ]
                return self._json({"libraries": libraries, "count": len(libraries)})
            if path == "/api/api-keys":
                keys = [
                    {"id": i, "name": k["name"]}
                    for i, k in w.api_keys.items()
                    if k["active"]
                ]
                return self._json({"api_keys": keys, "count": len(keys)})
            if m := re.fullmatch(r"/api/api-keys/(\d+)", path):
                if w.fail_key_deletes:
                    return self._json({"error": "Internal server error"}, 500)
                w.api_keys[int(m[1])]["active"] = False
                return self._json({"message": "deleted"})
            return self._json({"error": "not found"}, 404)

        # -- admin pages

        def _csrf_ok(self, form):
            return form.get("csrf_token") == CSRF

        def _general_page(self, errors=()):
            s = w.settings
            choices = [
                ("", "First server (default)"),
                ("invite", "Invite's server"),
            ] + [(str(i), srv["server_name"]) for i, srv in w.servers.items()]
            return (
                f'<form><input id="csrf_token" name="csrf_token" type="hidden" value="{CSRF}">'
                f'<input id="server_name" name="server_name" type="text" value="{escape(s["server_name"])}">'
                + _select("cinema_posters_source", choices, s["cinema_posters_source"])
                + _checkbox("wizard_acl_enabled", s["wizard_acl_enabled"])
                + _select(
                    "expiry_action",
                    [("delete", "Delete User"), ("disable", "Disable User")],
                    s["expiry_action"],
                )
                + _errors(errors)
                + '<p class="font-medium text-red-600 mb-1">Delete Only:</p>'
                '<button class="bg-red-600 text-white">Clean Expired Users</button></form>'
            )

        def _activity_page(self):
            return (
                '<form><input type="hidden" name="action" value="set_tracking">'
                f'<input id="activity-tracking-enabled" type="checkbox" name="activity_tracking_enabled" value="true"'
                f'{" checked" if w.activity_tracking else ""}></form>'
            )

        def _bundles_page(self):
            out = []
            for bundle_id, b in w.bundles.items():
                out.append(
                    f'<button hx-get="/settings/wizard/bundle/{bundle_id}/edit">Edit</button>'
                )
                for category in ("pre_invite", "post_invite"):
                    out.append(
                        f'<ul data-bundle="{bundle_id}" data-category="{category}">'
                    )
                    for step_id in b["steps"]:
                        if w.steps[step_id]["category"] == category:
                            out.append(
                                f'<li data-id="{step_id}" data-category="{category}"></li>'
                            )
                    out.append("</ul>")
            return "".join(out)

        def _admin(self, method, path, query, form, files):
            if path == "/settings/general":
                if method == "POST":
                    if not self._csrf_ok(form):
                        return self._reply(
                            200, self._general_page(["The CSRF token is missing."])
                        )
                    w.settings = {
                        "server_name": form.get("server_name", ""),
                        "wizard_acl_enabled": "wizard_acl_enabled" in form,
                        "expiry_action": form.get("expiry_action", "delete"),
                        "cinema_posters_source": form.get("cinema_posters_source", ""),
                    }
                return self._reply(200, self._general_page())
            if path == "/activity/settings":
                if method == "POST" and form.get("action") == "set_tracking":
                    w.activity_tracking = (
                        form.get("activity_tracking_enabled") == "true"
                    )
                return self._reply(200, self._activity_page())
            if path == "/settings/api-keys/create":
                if not self._csrf_ok(form):
                    return self._reply(200, _errors(["The CSRF token is missing."]))
                if any(
                    k["name"] == form["name"] and k["active"]
                    for k in w.api_keys.values()
                ):
                    return self._reply(
                        200, _errors(["API key with this name already exists."])
                    )
                raw = f"key-{w.next_id()}"
                w.api_keys[w.next_id()] = {
                    "name": form["name"],
                    "hash": hashlib.sha256(raw.encode()).hexdigest(),
                    "active": True,
                }
                return self._reply(
                    200, f'<code class="font-mono" id="api-key-value">{raw}</code>'
                )
            if path == "/settings/servers/create" or re.fullmatch(
                r"/settings/servers/\d+/edit", path
            ):
                key = form.get("api_key") or (
                    form.get("server_username"),
                    form.get("server_password"),
                )
                if form.get("server_url") not in w.reachable_urls or not all(key):
                    return self._reply(
                        200,
                        '<p class="mt-2 pb-2 text-sm text-red-600"><span class="font-medium">'
                        "Connection failed</span></p>",
                        headers={"HX-Retarget": "#create-server-modal"},
                    )
                if path.endswith("/create"):
                    server_id = w.next_id()
                else:
                    server_id = int(path.split("/")[3])
                scanned = w.servers.get(server_id, {}).get("scanned", False)
                w.servers[server_id] = {**form, "scanned": scanned}
                return self._redirect("/settings/servers")
            if re.fullmatch(r"/settings/servers/\d+/scan-libraries", path):
                if w.fail_scans:
                    return self._reply(500, "scan failed")
                w.servers[int(path.split("/")[3])]["scanned"] = True
                return self._reply(200, "<div>libraries</div>")
            if m := re.fullmatch(r"/settings/wizard/export/(\w+)", path):
                steps = w.steps_of(m[1])
                if not steps:
                    return self._redirect("/settings/wizard/")
                return self._json({"export_type": "steps", "steps": steps})
            if path == "/settings/wizard/import":
                if not self._csrf_ok(form) or "file" not in files:
                    return self._reply(200, "<form></form>")
                data = json.loads(files["file"])
                types = {s["server_type"] for s in data["steps"]}
                if form.get("replace_existing"):
                    for step_id in [
                        i for i, s in w.steps.items() if s["server_type"] in types
                    ]:
                        del w.steps[step_id]
                for step in data["steps"]:
                    w.add_step(**step)
                return self._redirect("/settings/wizard/")
            if path == "/settings/wizard/bundles":
                return self._reply(200, self._bundles_page())
            if m := re.fullmatch(r"/settings/wizard/export/bundle/(\d+)", path):
                b = w.bundles[int(m[1])]
                steps = [w.steps[i] for i in b["steps"]]
                return self._json(
                    {
                        "export_type": "bundle",
                        "bundle": {
                            "name": b["name"],
                            "description": b["description"],
                            "steps": steps,
                        },
                    }
                )
            if path == "/settings/wizard/bundle/create":
                assert self._csrf_ok(form)
                w.bundles[w.next_id()] = {
                    "name": form["name"],
                    "description": form.get("description") or None,
                    "steps": [],
                }
                return self._reply(200, self._bundles_page())
            if m := re.fullmatch(r"/settings/wizard/bundle/(\d+)/edit", path):
                assert self._csrf_ok(form)
                b = w.bundles[int(m[1])]
                b["name"], b["description"] = (
                    form["name"],
                    form.get("description") or None,
                )
                return self._reply(200, self._bundles_page())
            if m := re.fullmatch(r"/settings/wizard/(\d+)/delete", path):
                step_id = int(m[1])
                del w.steps[step_id]
                for b in w.bundles.values():
                    b["steps"] = [i for i in b["steps"] if i != step_id]
                return self._reply(200, self._bundles_page())
            if path == "/settings/wizard/create":
                assert self._csrf_ok(form)
                bundle_id = int(query["bundle_id"][0])
                step_id = w.add_step(
                    server_type="custom",
                    position=len(w.steps),
                    category=form["category"],
                    title=form.get("title") or None,
                    markdown=form["markdown"],
                    require_interaction="require_interaction" in form,
                )
                w.bundles[bundle_id]["steps"].append(step_id)
                return self._reply(200, self._bundles_page())
            return self._reply(404, "not found")

    return Handler


@pytest.fixture
def wizarr_server():
    fake = FakeWizarr()
    server = ThreadingHTTPServer(("127.0.0.1", 0), make_handler(fake))
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    fake.url = f"http://127.0.0.1:{server.server_port}"
    yield fake
    server.shutdown()
    server.server_close()
