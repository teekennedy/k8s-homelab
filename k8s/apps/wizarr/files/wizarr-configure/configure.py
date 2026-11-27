"""Bring Wizarr in line with the configuration rendered from the chart's values.

Wizarr's JSON API covers users and invitations only. Settings, media servers
and wizard steps are changed through the admin UI's form endpoints, sent the
way the browser sends them. With DISABLE_BUILTIN_AUTH, GET /login signs the
caller in as admin, which is why the NetworkPolicy admits this job.

Each part is read before it is written, so a run with nothing to change writes
nothing. Media servers are the exception: their API key can't be read back, so
they are saved on every run. Media servers and bundles that the config doesn't
name are left alone, since deleting them would also delete their users or
detach invitations.
"""

from __future__ import annotations

import base64
import html
import json
import os
import re
import secrets
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from dataclasses import dataclass
from datetime import UTC, datetime
from html.parser import HTMLParser
from http.cookiejar import CookieJar
from pathlib import Path

HX = {"HX-Request": "true"}
CATEGORIES = ("pre_invite", "post_invite")


class ConfigError(Exception):
    pass


# --- HTTP ---------------------------------------------------------------------


@dataclass
class Response:
    status: int
    headers: object  # email.message.Message
    body: bytes

    @property
    def text(self) -> str:
        return self.body.decode("utf-8", "replace")

    def json(self):
        return json.loads(self.body)

    @property
    def location(self) -> str:
        return self.headers.get("Location", "") if self.headers else ""

    @property
    def content_type(self) -> str:
        return self.headers.get("Content-Type", "") if self.headers else ""


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


class Http:
    """Keeps cookies, and returns redirects and error statuses as responses."""

    def __init__(self, base_url: str, *, context: ssl.SSLContext | None = None):
        self.base_url = base_url.rstrip("/")
        handlers = [urllib.request.HTTPCookieProcessor(CookieJar()), _NoRedirect()]
        if context is not None:
            handlers.append(urllib.request.HTTPSHandler(context=context))
        self._opener = urllib.request.build_opener(*handlers)

    def request(
        self,
        method: str,
        path: str,
        *,
        headers: dict[str, str] | None = None,
        form: dict[str, str] | None = None,
        body: bytes | None = None,
        content_type: str | None = None,
    ) -> Response:
        headers = dict(headers or {})
        data = body
        if form is not None:
            data = urllib.parse.urlencode(form).encode()
            content_type = "application/x-www-form-urlencoded"
        if content_type:
            headers["Content-Type"] = content_type
        req = urllib.request.Request(
            self.base_url + path, data=data, method=method, headers=headers
        )
        try:
            with self._opener.open(req, timeout=30) as resp:
                return Response(resp.status, resp.headers, resp.read())
        except urllib.error.HTTPError as e:
            with e:
                return Response(e.code, e.headers, e.read())


def expect(resp: Response, status: int, what: str) -> Response:
    if resp.status != status:
        errors = FormPage(resp.text).errors if "html" in resp.content_type else []
        detail = "; ".join(errors) or resp.text[:200]
        raise ConfigError(f"{what}: HTTP {resp.status}: {detail}")
    return resp


def multipart(
    fields: dict[str, str], files: dict[str, tuple[str, bytes, str]]
) -> tuple[bytes, str]:
    boundary = uuid.uuid4().hex
    parts = []
    for name, value in fields.items():
        parts.append(
            f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"'
            f"\r\n\r\n{value}\r\n".encode()
        )
    for name, (filename, content, ctype) in files.items():
        head = (
            f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"; '
            f'filename="{filename}"\r\nContent-Type: {ctype}\r\n\r\n'
        )
        parts.append(head.encode() + content + b"\r\n")
    parts.append(f"--{boundary}--\r\n".encode())
    return b"".join(parts), f"multipart/form-data; boundary={boundary}"


class FormPage(HTMLParser):
    """The current values of the form fields on a page, and its error messages.

    Checkboxes read as bools, selects as the selected (or first) option's value,
    other inputs and textareas as their value. Wizarr renders form errors as
    <p> elements with a text-red-* and a text size class. Red text without a
    size is a label.
    """

    def __init__(self, page: str):
        super().__init__(convert_charrefs=True)
        self.fields: dict[str, object] = {}
        self.errors: list[str] = []
        self._select: str | None = None
        self._select_chosen = False
        self._textarea: str | None = None
        self._error: list[str] | None = None
        self._error_depth = 0
        self.feed(page)
        self.close()

    def handle_starttag(self, tag, attrs):
        a = {k: v or "" for k, v in attrs}
        if tag == "p":
            if self._error is not None:
                self._error_depth += 1
            elif re.search(
                r"(?=.*\btext-red-)(?=.*\btext-(xs|sm)\b)", a.get("class", "")
            ):
                self._error, self._error_depth = [], 0
        name = a.get("name")
        if tag == "input" and name:
            kind = a.get("type", "text").lower()
            if kind == "checkbox":
                self.fields[name] = "checked" in a
            elif kind == "radio":
                if "checked" in a:
                    self.fields[name] = a.get("value", "on")
            else:
                self.fields[name] = a.get("value", "")
        elif tag == "select" and name:
            self._select, self._select_chosen = name, False
            self.fields[name] = None
        elif tag == "option" and self._select:
            value = a.get("value", "")
            if "selected" in a:
                self.fields[self._select], self._select_chosen = value, True
            elif self.fields[self._select] is None and not self._select_chosen:
                self.fields[self._select] = value
        elif tag == "textarea" and name:
            self._textarea = name
            self.fields[name] = ""

    def handle_endtag(self, tag):
        if tag == "select":
            self._select = None
        elif tag == "textarea":
            self._textarea = None
        elif tag == "p" and self._error is not None:
            if self._error_depth:
                self._error_depth -= 1
            else:
                text = " ".join("".join(self._error).split())
                if text:
                    self.errors.append(text)
                self._error = None

    def handle_data(self, data):
        if self._error is not None:
            self._error.append(data)
        if self._textarea:
            self.fields[self._textarea] += data


def encode_form(fields: dict[str, object]) -> dict[str, str]:
    """Send ticked checkboxes as "y" and leave unticked ones out, as a browser does."""
    out = {}
    for name, value in fields.items():
        if value is True:
            out[name] = "y"
        elif value is not False and value is not None:
            out[name] = str(value)
    return out


def changed_fields(wanted: dict[str, object], current: dict[str, object]) -> dict:
    return {k: v for k, v in wanted.items() if current.get(k) != v}


# --- Kubernetes -----------------------------------------------------------------


class Kube:
    """Reads and writes Secrets with the pod's service account."""

    SA_DIR = Path("/var/run/secrets/kubernetes.io/serviceaccount")

    def __init__(self, http: Http, token: str):
        self.http = http
        self.auth = {"Authorization": f"Bearer {token}"}

    @classmethod
    def in_cluster(cls) -> Kube:
        context = ssl.create_default_context(cafile=str(cls.SA_DIR / "ca.crt"))
        http = Http("https://kubernetes.default.svc", context=context)
        return cls(http, (cls.SA_DIR / "token").read_text().strip())

    def get_secret(self, namespace: str, name: str) -> dict[str, str] | None:
        path = f"/api/v1/namespaces/{namespace}/secrets/{name}"
        resp = self.http.request("GET", path, headers=self.auth)
        if resp.status == 404:
            return None
        expect(resp, 200, f"reading Secret {namespace}/{name}")
        data = resp.json().get("data") or {}
        return {k: base64.b64decode(v).decode() for k, v in data.items()}

    def write_secret(
        self, namespace: str, name: str, data: dict[str, str], *, exists: bool
    ) -> None:
        body = json.dumps(
            {
                "apiVersion": "v1",
                "kind": "Secret",
                "metadata": {
                    "name": name,
                    "namespace": namespace,
                    "labels": {"app.kubernetes.io/managed-by": "wizarr-configure"},
                },
                "type": "Opaque",
                "stringData": data,
            }
        ).encode()
        path = f"/api/v1/namespaces/{namespace}/secrets"
        method, path, status = (
            ("PUT", f"{path}/{name}", 200) if exists else ("POST", path, 201)
        )
        resp = self.http.request(
            method, path, headers=self.auth, body=body, content_type="application/json"
        )
        expect(resp, status, f"writing Secret {namespace}/{name}")


# --- Wizarr ---------------------------------------------------------------------


class Wizarr:
    def __init__(self, http: Http):
        self.http = http
        self.api_key: str | None = None
        self._csrf: str | None = None

    def wait_until_up(self, timeout: float = 300, sleep=time.sleep) -> None:
        deadline = time.monotonic() + timeout
        while True:
            try:
                if self.http.request("GET", "/health").status < 500:
                    return
            except OSError as e:
                if time.monotonic() > deadline:
                    raise ConfigError(f"Wizarr did not come up: {e}") from e
            if time.monotonic() > deadline:
                raise ConfigError("Wizarr did not come up")
            sleep(5)

    # Session and CSRF

    def needs_setup(self) -> bool:
        """Until an admin account exists, /setup/ serves its form instead of redirecting."""
        return self.http.request("GET", "/setup/").status == 200

    def create_admin(self, username: str, password: str) -> None:
        page = FormPage(expect(self.http.request("GET", "/setup/"), 200, "setup").text)
        form = {
            "csrf_token": page.fields.get("csrf_token", ""),
            "username": username,
            "password": password,
            "confirm": password,
        }
        resp = self.http.request("POST", "/setup/", form=form)
        expect(resp, 302, "creating the admin account")

    def login(self) -> None:
        resp = self.http.request("GET", "/login")
        if resp.status != 302 or "/setup" in resp.location:
            raise ConfigError(
                f"/login did not sign in (HTTP {resp.status} to {resp.location!r}); "
                "is DISABLE_BUILTIN_AUTH set?"
            )

    def page(self, path: str) -> FormPage:
        return FormPage(expect(self.get(path), 200, f"GET {path}").text)

    def get(self, path: str) -> Response:
        return self.http.request("GET", path, headers=HX)

    def post(self, path: str, fields: dict[str, object]) -> Response:
        form = encode_form({"csrf_token": self.csrf(), **fields})
        return self.http.request("POST", path, headers=HX, form=form)

    def csrf(self) -> str:
        """A CSRF token for this session. Flask-WTF accepts it on every form."""
        if self._csrf is None:
            token = self.page("/settings/general").fields.get("csrf_token")
            if not token:
                raise ConfigError("no CSRF token on /settings/general")
            self._csrf = str(token)
        return self._csrf

    # JSON API

    def api(self, method: str, path: str, key: str | None = None) -> Response:
        key = key or self.api_key
        return self.http.request(method, path, headers={"X-API-Key": key or ""})

    def api_key_works(self, key: str) -> bool:
        return self.api("GET", "/api/status", key).status == 200

    def create_api_key(self, name: str) -> str:
        resp = expect(
            self.post("/settings/api-keys/create", {"name": name}),
            200,
            "creating an API key",
        )
        match = re.search(r'id="api-key-value"[^>]*>\s*([^<\s]+)\s*<', resp.text)
        if not match:
            errors = "; ".join(FormPage(resp.text).errors) or "no key in the response"
            raise ConfigError(f"creating an API key: {errors}")
        return html.unescape(match.group(1))

    def list_api_keys(self) -> list[dict]:
        resp = expect(self.api("GET", "/api/api-keys"), 200, "listing API keys")
        return resp.json()["api_keys"]

    def delete_api_key(self, key_id: int) -> None:
        resp = self.api("DELETE", f"/api/api-keys/{key_id}")
        expect(resp, 200, f"deleting API key {key_id}")

    # Media servers

    def list_servers(self) -> list[dict]:
        resp = expect(self.api("GET", "/api/servers"), 200, "listing media servers")
        return resp.json()["servers"]

    def save_server(self, server_id: int | None, form: dict[str, str]) -> None:
        if server_id is None:
            path = "/settings/servers/create"
        else:
            path = f"/settings/servers/{server_id}/edit"
        # Not a FlaskForm: no CSRF token. A redirect means it was saved; the
        # failed connection test re-renders the modal with the error.
        resp = self.http.request("POST", path, headers=HX, form=form)
        expect(resp, 302, f"saving media server {form['server_name']}")

    def has_libraries(self, server_id: int) -> bool:
        resp = expect(self.api("GET", "/api/libraries"), 200, "listing libraries")
        return any(lib["server_id"] == server_id for lib in resp.json()["libraries"])

    def scan_libraries(self, server_id: int) -> None:
        resp = self.http.request(
            "POST", f"/settings/servers/{server_id}/scan-libraries", headers=HX
        )
        expect(resp, 200, f"scanning the libraries of media server {server_id}")

    # Wizard

    def export_steps(self, server_type: str) -> list[dict]:
        resp = self.http.request("GET", f"/settings/wizard/export/{server_type}")
        if resp.status == 302:  # Wizarr answers an empty export with a redirect.
            return []
        expect(resp, 200, f"exporting the {server_type} wizard steps")
        return resp.json().get("steps", [])

    def import_steps(self, steps: list[dict]) -> None:
        """Replace all steps of the server types in steps."""
        payload = json.dumps({"export_type": "steps", "steps": steps}).encode()
        body, content_type = multipart(
            {"csrf_token": self.csrf(), "replace_existing": "y"},
            {"file": ("wizard-steps.json", payload, "application/json")},
        )
        resp = self.http.request(
            "POST",
            "/settings/wizard/import",
            body=body,
            content_type=content_type,
        )
        # Success and failure both redirect with a flash message; the caller
        # checks the result by exporting again.
        expect(resp, 302, "importing wizard steps")

    def list_bundles(self) -> dict[int, list[int]]:
        return parse_bundles(self.page_text("/settings/wizard/bundles"))

    def page_text(self, path: str) -> str:
        return expect(self.get(path), 200, f"GET {path}").text

    def export_bundle(self, bundle_id: int) -> dict:
        path = f"/settings/wizard/export/bundle/{bundle_id}"
        resp = expect(
            self.http.request("GET", path), 200, f"exporting bundle {bundle_id}"
        )
        if "json" not in resp.content_type:
            raise ConfigError(f"exporting bundle {bundle_id}: not JSON")
        return resp.json()["bundle"]

    def create_bundle(self, name: str, description: str) -> None:
        resp = self.post(
            "/settings/wizard/bundle/create", {"name": name, "description": description}
        )
        expect(resp, 200, f"creating bundle {name}")

    def edit_bundle(self, bundle_id: int, name: str, description: str) -> None:
        resp = self.post(
            f"/settings/wizard/bundle/{bundle_id}/edit",
            {"name": name, "description": description},
        )
        expect(resp, 200, f"editing bundle {name}")

    def delete_step(self, step_id: int) -> None:
        resp = self.http.request(
            "POST", f"/settings/wizard/{step_id}/delete", headers=HX
        )
        expect(resp, 200, f"deleting wizard step {step_id}")

    def add_bundle_step(self, bundle_id: int, step: dict) -> None:
        fields = {
            "category": step["category"],
            "title": step["title"] or "",
            "markdown": step["markdown"],
            "require_interaction": step["require_interaction"],
        }
        resp = self.post(f"/settings/wizard/create?bundle_id={bundle_id}", fields)
        expect(resp, 200, f"adding a step to bundle {bundle_id}")


def parse_bundles(page: str) -> dict[int, list[int]]:
    """Map each bundle's id to the ids of its steps, from the bundles page.

    Each bundle has an edit link, then step columns marked data-bundle, whose
    entries carry the step id as data-id. The columns split the steps by
    category, so the ids are not in bundle order.
    """
    bundles: dict[int, list[int]] = {}
    current = None
    pattern = (
        r'/settings/wizard/bundle/(\d+)/edit|\sdata-bundle="(\d+)"|\sdata-id="(\d+)"'
    )
    for edit, column, step in re.findall(pattern, page):
        if edit:
            bundles.setdefault(int(edit), [])
            current = None
        elif column:
            current = int(column)
            bundles.setdefault(current, [])
        elif current is not None and int(step) not in bundles[current]:
            bundles[current].append(int(step))
    return bundles


# --- Desired state --------------------------------------------------------------

# Matches {{ _( "Some text" ) }}, as Wizarr's own _strip_localization does.
_I18N_PATTERN = re.compile(r"{{\s*_\(\s*(['\"])(.*?)\1\s*\)\s*}}", re.DOTALL)


def strip_localization(md: str) -> str:
    """Wizarr removes these gettext wrappers from markdown saved through a form."""
    return _I18N_PATTERN.sub(lambda m: m.group(2).replace("\\'", "'"), md)


def desired_step(raw: dict) -> dict:
    """A step from the config, in the shape of a Wizarr export."""
    category = raw.get("category") or "post_invite"
    if category not in CATEGORIES:
        where = raw.get("file", "a wizard step")
        raise ConfigError(f"{where}: category must be one of {', '.join(CATEGORIES)}")
    return {
        "category": category,
        # YAML reads a title like 2026 as a number, which Wizarr rejects.
        "title": str(raw.get("title") or "") or None,
        "markdown": raw["markdown"].strip(),
        "requires": list(raw.get("requires") or []),
        "require_interaction": bool(raw.get("require_interaction")),
    }


def step_identity(step: dict) -> tuple:
    return (
        step.get("category") or "post_invite",
        step.get("title") or None,
        step["markdown"],
        tuple(step.get("requires") or ()),
        bool(step.get("require_interaction")),
    )


def import_payload(server_type: str, steps: list[dict]) -> list[dict]:
    """Number the steps from 0 within each category, in config order."""
    positions: dict[str, int] = {}
    out = []
    for step in steps:
        position = positions.get(step["category"], 0)
        positions[step["category"]] = position + 1
        out.append({"server_type": server_type, "position": position, **step})
    return out


def ordered(steps: list[dict]) -> list[tuple]:
    """Steps by category, then position, for comparing an export with the config."""

    def key(step):
        category = step.get("category") or "post_invite"
        return (
            CATEGORIES.index(category) if category in CATEGORIES else 2,
            step["position"],
        )

    return [step_identity(s) for s in sorted(steps, key=key)]


def bundle_identity(steps: list[dict]) -> list[tuple]:
    return [
        (
            s.get("category") or "post_invite",
            s.get("title") or None,
            s["markdown"],
            bool(s.get("require_interaction")),
        )
        for s in steps
    ]


def general_fields(general: dict, servers: list[dict]) -> dict[str, object]:
    posters = general.get("joinPagePosters") or ""
    if posters not in ("", "invite"):
        ids = [s["id"] for s in servers if s["name"] == posters]
        if not ids:
            raise ConfigError(f"joinPagePosters: no media server named {posters!r}")
        posters = str(ids[0])
    return {
        "server_name": general["displayName"],
        "wizard_acl_enabled": bool(general.get("protectWizardAccess", True)),
        "expiry_action": general.get("expiryAction") or "delete",
        "cinema_posters_source": posters,
    }


def server_form(server: dict, credentials: dict[str, str]) -> dict[str, str]:
    form = {
        "server_name": server["name"],
        "server_type": server["type"],
        "server_url": server["url"],
        "external_url": server.get("externalUrl") or "",
    }
    flags = {
        "allow_downloads": "allowDownloads",
        "allow_live_tv": "allowLiveTv",
        "hide_users_from_login": "hideUsersFromLogin",
    }
    for field, key in flags.items():
        if server.get(key):
            form[field] = "true"
    return {**form, **credentials}


# --- Reconcilers ----------------------------------------------------------------


def jellyfin_api_key(url: str, admin_key: str, app_name: str) -> str:
    """Return Jellyfin's API key named app_name, creating it if needed.

    An API key is admin-equivalent in Jellyfin, so an existing one can list
    and create keys, and the list includes each key's token.
    """
    http = Http(url)
    auth = {"Authorization": f'MediaBrowser Token="{admin_key}"'}

    def named_keys():
        resp = expect(
            http.request("GET", "/Auth/Keys", headers=auth),
            200,
            "listing Jellyfin keys",
        )
        return [k for k in resp.json()["Items"] if k.get("AppName") == app_name]

    keys = named_keys()
    if not keys:
        query = urllib.parse.urlencode({"app": app_name})
        resp = http.request("POST", f"/Auth/Keys?{query}", headers=auth)
        if resp.status not in (200, 204):
            expect(resp, 204, "creating a Jellyfin API key")
        print(f"jellyfin: created API key {app_name!r}")
        keys = named_keys()
        if not keys:
            raise ConfigError(
                f"Jellyfin lists no API key {app_name!r} after creating it"
            )
    return max(keys, key=lambda k: k.get("DateCreated", ""))["AccessToken"]


def server_credentials(server: dict, kube, namespace: str, mint=jellyfin_api_key):
    if spec := server.get("jellyfinApiKey"):
        source = spec["bootstrapSecret"]
        secret = kube.get_secret(source["namespace"], source["name"]) or {}
        if not secret.get(source["key"]):
            raise ConfigError(
                f"no {source['key']} in Secret {source['namespace']}/{source['name']}"
            )
        return {"api_key": mint(server["url"], secret[source["key"]], spec["appName"])}
    if name := server.get("credentialsSecret"):
        secret = kube.get_secret(namespace, name)
        if secret is None:
            raise ConfigError(f"Secret {namespace}/{name} does not exist (see README)")
        if secret.get("api-key"):
            return {"api_key": secret["api-key"]}
        if secret.get("username") and secret.get("password"):
            return {
                "server_username": secret["username"],
                "server_password": secret["password"],
            }
        raise ConfigError(
            f"Secret {namespace}/{name} has no api-key or username/password"
        )
    raise ConfigError(f"media server {server['name']}: no credentials configured")


def admin_password(
    kube, namespace: str, name: str, timeout: float = 120, sleep=time.sleep
) -> str:
    """The admin password, once secret-generator has added it to the Secret."""
    deadline = time.monotonic() + timeout
    while True:
        secret = kube.get_secret(namespace, name) or {}
        if secret.get("password"):
            return secret["password"]
        if time.monotonic() > deadline:
            raise ConfigError(
                f"no password in Secret {namespace}/{name}; "
                "is secret-generator running?"
            )
        sleep(5)


def ensure_api_key(
    wizarr: Wizarr, kube, namespace: str, secret: str, prefix: str, now=None
) -> None:
    """Keep the API key in the Secret while it works; otherwise mint and store one.

    Keys are named prefix-<timestamp>-<random>, so the replaced ones can be
    found and deleted, and two runs in the same second don't collide on the
    name. Wizarr only shows a key once, when it is created.
    """
    current = kube.get_secret(namespace, secret)
    data = dict(current or {})
    if data.get("api-key") and wizarr.api_key_works(data["api-key"]):
        wizarr.api_key = data["api-key"]
        return
    stamp = (now or datetime.now(UTC)).strftime("%Y%m%dT%H%M%SZ")
    name = f"{prefix}-{stamp}-{secrets.token_hex(3)}"
    data["api-key"] = wizarr.api_key = wizarr.create_api_key(name)
    # Stored last: if a delete fails, the next run mints again and retries it.
    for key in wizarr.list_api_keys():
        if key["name"].startswith(f"{prefix}-") and key["name"] != name:
            wizarr.delete_api_key(key["id"])
            print(f"deleted the replaced API key {key['name']}")
    kube.write_secret(namespace, secret, data, exists=current is not None)
    print(f"created API key {name} and stored it in Secret {namespace}/{secret}")


def reconcile_servers(wizarr: Wizarr, servers: list[dict], credentials) -> bool:
    """Create or update each media server by name. Returns False if any failed."""
    ok = True
    existing = {s["name"]: s for s in wizarr.list_servers()}
    for server in servers:
        try:
            form = server_form(server, credentials(server))
            current = existing.get(server["name"])
            wizarr.save_server(current and current["id"], form)
            if current is None:
                listed = {s["name"]: s for s in wizarr.list_servers()}
                current = listed.get(server["name"])
                if current is None:
                    raise ConfigError("not listed after creating it")
                print(f"media server {server['name']}: created")
            else:
                print(f"media server {server['name']}: saved")
            # Not only after creating it, so a failed scan is retried.
            if not wizarr.has_libraries(current["id"]):
                wizarr.scan_libraries(current["id"])
                print(f"media server {server['name']}: scanned its libraries")
        except Exception as e:  # keep going so one server can't block the rest
            print(f"media server {server['name']}: failed: {e}", file=sys.stderr)
            ok = False
    for name in existing.keys() - {s["name"] for s in servers}:
        print(f"media server {name}: not in the config, left alone")
    return ok


def reconcile_general(wizarr: Wizarr, wanted: dict[str, object]) -> None:
    page = wizarr.page("/settings/general")
    changes = changed_fields(wanted, page.fields)
    if not changes:
        print("general settings: up to date")
        return
    resp = expect(
        wizarr.post("/settings/general", wanted), 200, "saving general settings"
    )
    after = FormPage(resp.text)
    if changed_fields(wanted, after.fields):
        raise ConfigError(f"general settings not saved: {'; '.join(after.errors)}")
    print(f"general settings: updated {sorted(changes)}")


def reconcile_activity_tracking(wizarr: Wizarr, enabled: bool) -> None:
    field = "activity_tracking_enabled"
    current = wizarr.page("/activity/settings").fields.get(field)
    if current is None:
        raise ConfigError(f"no {field} field on /activity/settings")
    if current == enabled:
        print("activity tracking: up to date")
        return
    form = {"action": "set_tracking", field: "true" if enabled else "false"}
    resp = wizarr.http.request("POST", "/activity/settings", headers=HX, form=form)
    after = FormPage(expect(resp, 200, "setting activity tracking").text)
    if after.fields.get(field) != enabled:
        raise ConfigError("activity tracking was not changed")
    print(f"activity tracking: {'enabled' if enabled else 'disabled'}")


def reconcile_steps(wizarr: Wizarr, server_type: str, raw_steps: list[dict]) -> None:
    if not raw_steps:
        raise ConfigError(
            f"{server_type}: a managed server type needs at least one step"
        )
    wanted = import_payload(server_type, [desired_step(s) for s in raw_steps])
    if ordered(wizarr.export_steps(server_type)) == ordered(wanted):
        print(f"wizard steps {server_type}: up to date")
        return
    wizarr.import_steps(wanted)
    if ordered(wizarr.export_steps(server_type)) != ordered(wanted):
        raise ConfigError(f"wizard steps {server_type}: import did not take effect")
    print(f"wizard steps {server_type}: replaced with {len(wanted)} steps")


def reconcile_bundles(wizarr: Wizarr, bundles: list[dict]) -> None:
    """Create or update each bundle by name.

    Bundles are edited in place, never replaced: invitations point at a bundle
    by id. When a bundle's steps differ, its steps are deleted and added again
    in order. Deleting a step removes it everywhere, so a bundle that shares
    one with a server type or another bundle is refused.
    """
    pages = wizarr.list_bundles()
    existing: dict[str, tuple[int, dict]] = {}
    for bundle_id in pages:
        exported = wizarr.export_bundle(bundle_id)
        existing.setdefault(exported["name"], (bundle_id, exported))

    for bundle in bundles:
        name, description = bundle["name"], bundle.get("description") or ""
        steps = [desired_step(s) for s in bundle["steps"]]
        for step in steps:
            step["markdown"] = strip_localization(step["markdown"])
        if name in existing:
            bundle_id, exported = existing[name]
        else:
            before = set(pages)
            wizarr.create_bundle(name, description)
            pages = wizarr.list_bundles()
            new = set(pages) - before
            if len(new) != 1:
                raise ConfigError(f"bundle {name}: can't find it after creating it")
            bundle_id = new.pop()
            exported = {"name": name, "description": description or None, "steps": []}
            print(f"bundle {name}: created")
        if (exported.get("description") or "") != description:
            wizarr.edit_bundle(bundle_id, name, description)
            print(f"bundle {name}: updated the description")
        if bundle_identity(exported["steps"]) == bundle_identity(steps):
            print(f"bundle {name}: steps up to date")
            continue
        step_ids = pages[bundle_id]
        if len(step_ids) != len(exported["steps"]):
            raise ConfigError(
                f"bundle {name}: the bundles page lists {len(step_ids)} steps but the "
                f"export has {len(exported['steps'])}; has the page layout changed?"
            )
        elsewhere = {i for b, ids in pages.items() if b != bundle_id for i in ids}
        if elsewhere.intersection(step_ids) or any(
            s["server_type"] != "custom" for s in exported["steps"]
        ):
            raise ConfigError(
                f"bundle {name}: it shares steps with a server type or another "
                "bundle, and replacing them would delete them there too"
            )
        for step_id in step_ids:
            wizarr.delete_step(step_id)
        for step in steps:
            wizarr.add_bundle_step(bundle_id, step)
        if bundle_identity(wizarr.export_bundle(bundle_id)["steps"]) != bundle_identity(
            steps
        ):
            raise ConfigError(f"bundle {name}: steps did not take effect")
        print(f"bundle {name}: replaced its {len(steps)} steps")

    for name in existing.keys() - {b["name"] for b in bundles}:
        print(f"bundle {name}: not in the config, left alone")


def run(config: dict, wizarr: Wizarr, kube, credentials=None) -> bool:
    """Apply the config. Returns False if any part failed."""
    namespace = config["namespace"]
    admin = config["admin"]
    if credentials is None:

        def credentials(server):
            return server_credentials(server, kube, namespace)

    wizarr.wait_until_up()
    if wizarr.needs_setup():
        password = admin_password(kube, namespace, admin["secretName"])
        wizarr.create_admin(admin["username"], password)
        print(f"setup: created the admin account {admin['username']}")
    wizarr.login()
    ensure_api_key(
        wizarr, kube, namespace, config["apiKeySecretName"], config["apiKeyName"]
    )

    ok = reconcile_servers(wizarr, config.get("mediaServers") or [], credentials)
    tasks = [
        (
            "general settings",
            lambda: reconcile_general(
                wizarr, general_fields(config["general"], wizarr.list_servers())
            ),
        ),
        (
            "activity tracking",
            lambda: reconcile_activity_tracking(
                wizarr, bool(config["activityTracking"])
            ),
        ),
    ]
    wizard = config.get("wizard") or {}
    for server_type, steps in sorted((wizard.get("steps") or {}).items()):
        tasks.append(
            (
                f"wizard steps {server_type}",
                lambda t=server_type, s=steps: reconcile_steps(wizarr, t, s),
            )
        )
    tasks.append(
        ("bundles", lambda: reconcile_bundles(wizarr, wizard.get("bundles") or []))
    )
    for what, task in tasks:
        try:
            task()
        except Exception as e:  # keep going so one part can't block the rest
            print(f"{what}: failed: {e}", file=sys.stderr)
            ok = False
    return ok


def main(env=os.environ) -> int:
    config = json.loads(Path(env.get("CONFIG_FILE", "config.json")).read_text())
    wizarr = Wizarr(Http(config["wizarrUrl"]))
    try:
        ok = run(config, wizarr, Kube.in_cluster())
    except ConfigError as e:
        print(f"error: {e}", file=sys.stderr)
        return 1
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
