"""Register the VPN exit IP as the account's MyAnonamouse dynamic seedbox IP.

Runs beside gluetun in its network namespace, so the request to MAM leaves
through the tunnel and MAM sees the IP it is asked to register. Every check
reads the public IP from gluetun's control server and calls MAM only when it
differs from the IP MAM last confirmed.

A new IP is registered straight away rather than waiting out MAM's rate
limit, so that peers aren't served from an IP MAM doesn't know. MAM enforces
the limit itself with 429 responses, which are retried at the next check, as
are network errors. Other errors, such as a rejected session, are retried
with exponential backoff. MAM's Retry-After, if sent, is always honoured.

MAM may rotate mam_id in a response, so the current value lives in the state
file. The secret's value is only reloaded when the secret itself changes,
which also resets the rest of the state for the new session.

Until the secret holds a mam_id, this only logs the public IP, to be used as
the new session's initial IP.
"""

import hashlib
import http.client
import json
import os
import signal
import sys
import threading
import time
import traceback
import urllib.error
import urllib.request
from dataclasses import asdict, dataclass, fields
from email.utils import parsedate_to_datetime
from http.cookies import CookieError, SimpleCookie
from pathlib import Path

API_URL = "https://t.myanonamouse.net/json/dynamicSeedbox.php"
GLUETUN_URL = "http://127.0.0.1:8000/v1/publicip/ip"
SESSION_FILE = Path("/secrets/mam-seedbox/mam_id")
STATE_FILE = Path("/config/mam-seedbox/state.json")
CHECK_INTERVAL = 300
# Cap on the backoff after errors other than 429.
MAX_BACKOFF = 6 * 3600
# Leaves room to save the response within the pod's 30s termination grace.
API_TIMEOUT = 20
USER_AGENT = "mam-seedbox/1.0"


def log(msg: str) -> None:
    print(msg, flush=True)


@dataclass
class State:
    # Digest of the secret's mam_id this state was started from.
    session_sha256: str = ""
    # The current mam_id, which MAM may have rotated.
    mam_id: str = ""
    # The IP MAM last confirmed.
    ip: str = ""
    # No calls before this time, in epoch seconds, from MAM's Retry-After or
    # the backoff.
    not_before: float = 0.0
    # Consecutive errors other than 429 and network errors, for the backoff.
    failures: int = 0


def load_state(path: Path) -> State:
    try:
        data = json.loads(path.read_text())
        # Ignore fields from other versions rather than losing the mam_id.
        return State(**{f.name: data[f.name] for f in fields(State) if f.name in data})
    except FileNotFoundError:
        return State()
    except (ValueError, TypeError) as e:
        log(f"ignoring unreadable state in {path}: {e}")
        return State()


def save_state(path: Path, state: State) -> None:
    """Replace path with state, so that it is never partly written."""
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(f".{path.name}.tmp")
    with tmp.open("w") as f:
        json.dump(asdict(state), f)
        f.flush()
        os.fsync(f.fileno())
    tmp.replace(path)
    dir_fd = os.open(path.parent, os.O_RDONLY)
    try:
        os.fsync(dir_fd)
    finally:
        os.close(dir_fd)


def read_session(path: Path) -> str:
    """The secret's mam_id, or "" when the secret, key or value is missing."""
    try:
        return path.read_text().strip()
    except FileNotFoundError:
        return ""


def public_ip(url: str) -> str:
    """The public IP gluetun reports, or "" if it has none yet."""
    try:
        with urllib.request.urlopen(url, timeout=10) as resp:
            ip = json.loads(resp.read())["public_ip"]
    except (OSError, ValueError, TypeError, KeyError) as e:
        log(f"could not read the public IP from gluetun: {e!r}")
        return ""
    return ip if isinstance(ip, str) else ""


@dataclass
class Response:
    # None when no response arrived.
    status: int | None
    body: str
    success: bool = False
    # A new mam_id from Set-Cookie, if MAM sent one.
    mam_id: str = ""
    # Seconds to wait before the next call, if MAM said.
    retry_after: float | None = None
    # The IP MAM saw the request from, if the body says.
    ip: str = ""


class NoRedirect(urllib.request.HTTPRedirectHandler):
    """Treat a redirect as the response, so the cookie isn't sent elsewhere."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


OPENER = urllib.request.build_opener(NoRedirect)


def expired(morsel, now: float) -> bool:
    """Whether a Set-Cookie deletes the cookie rather than setting it."""
    max_age = morsel["max-age"].strip()
    if max_age:
        try:
            return int(max_age) <= 0
        except ValueError:
            pass
    if morsel["expires"]:
        try:
            return parsedate_to_datetime(morsel["expires"]).timestamp() <= now
        except (TypeError, ValueError):
            pass
    return False


def rotated_mam_id(headers, now: float) -> str:
    """A new mam_id from Set-Cookie, ignoring one that deletes the cookie."""
    cookie = SimpleCookie()
    for header in headers.get_all("Set-Cookie") or []:
        try:
            cookie.load(header)
        except CookieError:
            continue
    morsel = cookie.get("mam_id")
    if not morsel or not morsel.value or expired(morsel, now):
        return ""
    return morsel.value


def retry_after(headers, now: float) -> float | None:
    """Retry-After in seconds from now, given as seconds or as an HTTP date."""
    value = (headers.get("Retry-After") or "").strip()
    if not value:
        return None
    if value.isascii() and value.isdigit():
        return float(value)
    try:
        return max(0.0, parsedate_to_datetime(value).timestamp() - now)
    except (TypeError, ValueError):
        return None


def call_api(url: str, mam_id: str, now: float) -> Response:
    req = urllib.request.Request(
        url, headers={"Cookie": f"mam_id={mam_id}", "User-Agent": USER_AGENT}
    )
    try:
        resp = OPENER.open(req, timeout=API_TIMEOUT)
    except urllib.error.HTTPError as e:
        # MAM answers errors such as an invalid session (403) or a change
        # within the hour (429) with a JSON body too.
        resp = e
    except urllib.error.URLError as e:
        return Response(None, str(e.reason))
    except OSError as e:
        return Response(None, str(e))
    with resp:
        # Headers first, so that a rotated mam_id survives a broken body.
        mam_id = rotated_mam_id(resp.headers, now)
        wait = retry_after(resp.headers, now)
        try:
            body = resp.read().decode(errors="replace").strip()
        except (OSError, http.client.HTTPException) as e:
            body = f"(could not read response: {e!r})"
        response = Response(resp.status, body, mam_id=mam_id, retry_after=wait)
    try:
        data = json.loads(body)
        response.success = data.get("Success") is True
        if isinstance(data.get("ip"), str):
            response.ip = data["ip"]
    except (ValueError, AttributeError):
        pass
    return response


class Seedbox:
    def __init__(
        self,
        session_file: Path = SESSION_FILE,
        state_file: Path = STATE_FILE,
        api_url: str = API_URL,
        gluetun_url: str = GLUETUN_URL,
        stop: threading.Event | None = None,
    ):
        self.stop = stop or threading.Event()
        self.session_file = session_file
        self.state_file = state_file
        self.api_url = api_url
        self.gluetun_url = gluetun_url
        # What was last logged, to log each change once.
        self.logged_ip = ""
        self.logged_waiting = False
        self.logged_deferred = ""

    def check(self, now: float) -> None:
        ip = public_ip(self.gluetun_url)
        if ip and ip != self.logged_ip:
            log(f"VPN public IP: {ip}")
            self.logged_ip = ip

        mam_id = read_session(self.session_file)
        if not mam_id:
            if not self.logged_waiting:
                log(
                    "no mam_id in secret mam-seedbox-session; waiting for it. "
                    "Use the VPN public IP as the MAM session's initial IP."
                )
                self.logged_waiting = True
            return
        self.logged_waiting = False

        state = load_state(self.state_file)
        digest = hashlib.sha256(mam_id.encode()).hexdigest()
        if state.session_sha256 != digest:
            state = State(session_sha256=digest, mam_id=mam_id)
            save_state(self.state_file, state)
            log("loaded mam_id from secret mam-seedbox-session")

        if not ip or ip == state.ip:
            return
        if now < state.not_before:
            if self.logged_deferred != ip:
                wait = (state.not_before - now) / 60
                why = (
                    f"backing off after {state.failures} errors"
                    if state.failures
                    else "after MAM's Retry-After"
                )
                log(f"registering {ip} in {wait:.0f}m, {why}")
                self.logged_deferred = ip
            return

        self.logged_deferred = ""
        # Don't start a call that might not finish within the termination
        # grace period, and so lose a rotated mam_id.
        if self.stop.is_set():
            return
        resp = call_api(self.api_url, state.mam_id, now)
        rotated = resp.mam_id not in ("", state.mam_id)
        if rotated:
            state.mam_id = resp.mam_id
        retry_after = resp.retry_after or 0.0
        if resp.success or resp.status in (None, 429):
            # A 429 is MAM's hourly limit on a session it accepted, and a
            # network error never reached MAM: retry both at the next check.
            if resp.status is not None:
                state.failures = 0
            state.not_before = now + retry_after if retry_after else 0.0
        else:
            state.failures += 1
            backoff = min(CHECK_INTERVAL * 2**state.failures, MAX_BACKOFF)
            state.not_before = now + max(backoff, retry_after)
        if resp.success:
            state.ip = ip
        save_state(self.state_file, state)

        status = resp.status if resp.status is not None else "no response"
        log(f"registering {ip}: {status} {resp.body}")
        if rotated:
            log("MAM rotated mam_id")
        if resp.success and resp.ip and resp.ip != ip:
            # MAM registers the IP it sees, which is what the tracker sees too.
            log(f"MAM registered {resp.ip}, not gluetun's public IP {ip}")


def tree_digest(path: Path | None) -> str:
    """Digest of a file, or of the regular files in a directory."""
    if not path:
        return ""
    if not path.is_dir():
        return hashlib.sha256(path.read_bytes()).hexdigest()
    digest = hashlib.sha256()
    # Skips the kubelet's ..data and timestamped directories.
    for f in sorted(p for p in path.iterdir() if p.is_file()):
        digest.update(f.name.encode() + b"\0" + f.read_bytes())
    return digest.hexdigest()


def main() -> None:
    os.umask(0o077)
    stop = threading.Event()
    # Stop only between checks, so that a call in flight saves its response.
    signal.signal(signal.SIGTERM, lambda *_: stop.set())
    signal.signal(signal.SIGINT, lambda *_: stop.set())

    # Exit when WATCH_PATH changes, so the kubelet restarts the container on
    # the new version.
    watch = Path(os.environ["WATCH_PATH"]) if os.environ.get("WATCH_PATH") else None
    digest = tree_digest(watch)
    # Touched after every check, for the liveness probe.
    heartbeat = (
        Path(os.environ["HEARTBEAT_FILE"]) if os.environ.get("HEARTBEAT_FILE") else None
    )
    seedbox = Seedbox(stop=stop)
    while not stop.is_set():
        try:
            seedbox.check(time.time())
        except Exception:  # noqa: BLE001 - keep checking
            traceback.print_exc()
            sys.stderr.flush()
        if heartbeat:
            heartbeat.touch()
        stop.wait(CHECK_INTERVAL)
        if tree_digest(watch) != digest:
            log(f"{watch} changed; restarting")
            return


if __name__ == "__main__":
    main()
