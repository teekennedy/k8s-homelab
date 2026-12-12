import json
import socket
from email.utils import formatdate

import pytest

from mam_seedbox import USER_AGENT, load_state, save_state

HOUR = 3600
T0 = 1_800_000_000.0


def write_session(session, value):
    session.parent.mkdir(parents=True, exist_ok=True)
    session.write_text(value)


def closed_port_url():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    return f"http://127.0.0.1:{port}/"


@pytest.mark.parametrize("value", [None, "", " \n"])
def test_without_mam_id_only_logs_the_ip(make_seedbox, session, mam, capsys, value):
    if value is not None:
        write_session(session, value)
    seedbox = make_seedbox()
    seedbox.check(T0)
    seedbox.check(T0 + 300)

    assert mam.cookies == []
    out = capsys.readouterr().out
    assert out.count("VPN public IP: 203.0.113.1") == 1
    assert out.count("waiting for it") == 1
    assert not seedbox.state_file.exists()


def test_registers_once_the_secret_appears(make_seedbox, session, mam):
    seedbox = make_seedbox()
    seedbox.check(T0)
    write_session(session, "abc123\n")
    seedbox.check(T0 + 300)

    assert mam.cookies == ["mam_id=abc123"]
    assert load_state(seedbox.state_file).ip == "203.0.113.1"


def test_unchanged_ip_is_not_registered_again(make_seedbox, session, mam):
    write_session(session, "abc123")
    seedbox = make_seedbox()
    seedbox.check(T0)
    seedbox.check(T0 + 2 * HOUR)
    make_seedbox().check(T0 + 3 * HOUR)

    assert len(mam.cookies) == 1


def test_new_ip_is_registered_straight_away(make_seedbox, session, gluetun, mam):
    write_session(session, "abc123")
    seedbox = make_seedbox()
    seedbox.check(T0)
    gluetun.body = {"public_ip": "203.0.113.2"}
    make_seedbox().check(T0 + 300)

    assert len(mam.cookies) == 2
    assert load_state(seedbox.state_file).ip == "203.0.113.2"


def test_restart_mid_call_registers_again(make_seedbox, session, mam):
    """The call was made but the process died before saving the response."""
    write_session(session, "abc123")
    seedbox = make_seedbox()
    seedbox.check(T0)
    state = load_state(seedbox.state_file)
    state.ip = ""
    save_state(seedbox.state_file, state)

    mam.body = {"Success": True, "msg": "No change"}
    make_seedbox().check(T0 + 300)
    assert len(mam.cookies) == 2
    assert load_state(seedbox.state_file).ip == "203.0.113.1"


def test_rotated_mam_id_is_used_next(make_seedbox, session, gluetun, mam):
    write_session(session, "abc123")
    mam.headers = {"Set-Cookie": "mam_id=def456; Domain=.myanonamouse.net; Path=/"}
    seedbox = make_seedbox()
    seedbox.check(T0)
    assert load_state(seedbox.state_file).mam_id == "def456"

    mam.headers = {}
    gluetun.body = {"public_ip": "203.0.113.2"}
    make_seedbox().check(T0 + 300)
    assert mam.cookies == ["mam_id=abc123", "mam_id=def456"]


def test_429_is_retried_at_the_next_check(make_seedbox, session, mam):
    write_session(session, "abc123")
    mam.status, mam.body = 429, {"Success": False, "msg": "Last change too recent"}
    seedbox = make_seedbox()
    seedbox.check(T0)
    assert load_state(seedbox.state_file).ip == ""

    mam.status, mam.body = 200, {"Success": True, "msg": "Completed"}
    seedbox.check(T0 + 300)
    assert len(mam.cookies) == 2
    assert load_state(seedbox.state_file).ip == "203.0.113.1"


@pytest.mark.parametrize(
    ("status", "body"),
    [
        (403, {"Success": False, "msg": "Invalid session"}),
        (200, {"Success": False, "msg": "Something else"}),
        (502, "Bad gateway"),
        (302, ""),
    ],
)
def test_other_errors_back_off(make_seedbox, session, mam, status, body):
    write_session(session, "abc123")
    mam.status, mam.body = status, body
    seedbox = make_seedbox()
    # Each failure doubles the wait, across restarts: 10m, 20m, then 40m.
    seedbox.check(T0)
    for calls, t in enumerate((T0 + 600, T0 + 1800), start=1):
        make_seedbox().check(t - 1)
        assert len(mam.cookies) == calls
        make_seedbox().check(t)
        assert len(mam.cookies) == calls + 1
    assert load_state(seedbox.state_file).failures == 3

    mam.status, mam.body = 200, {"Success": True, "msg": "Completed"}
    make_seedbox().check(T0 + 1800 + 2400 - 1)
    assert len(mam.cookies) == 3
    make_seedbox().check(T0 + 1800 + 2400)
    assert len(mam.cookies) == 4
    state = load_state(seedbox.state_file)
    assert (state.ip, state.failures, state.not_before) == ("203.0.113.1", 0, 0)


def test_backoff_is_capped(make_seedbox, session, mam):
    write_session(session, "abc123")
    mam.status, mam.body = 403, {"Success": False, "msg": "Invalid session"}
    seedbox = make_seedbox()
    seedbox.check(T0)
    state = load_state(seedbox.state_file)
    state.failures = 50
    save_state(seedbox.state_file, state)
    seedbox.check(T0 + 7 * 24 * HOUR)

    assert load_state(seedbox.state_file).not_before == T0 + 7 * 24 * HOUR + 6 * HOUR


def test_redirect_is_not_followed(make_seedbox, session, mam):
    write_session(session, "abc123")
    mam.status, mam.body = 302, ""
    mam.headers = {"Location": mam.url + "login"}
    make_seedbox().check(T0)

    assert mam.cookies == ["mam_id=abc123"]


@pytest.mark.parametrize(
    "header", ["1800", formatdate(T0 + 1800, usegmt=True)], ids=["seconds", "date"]
)
def test_retry_after_is_honoured_across_restarts(make_seedbox, session, mam, header):
    write_session(session, "abc123")
    mam.status = 429
    mam.body = {"Success": False, "msg": "Last change too recent"}
    mam.headers = {"Retry-After": header}
    make_seedbox().check(T0)

    mam.status, mam.body, mam.headers = 200, {"Success": True}, {}
    make_seedbox().check(T0 + 1799)
    assert len(mam.cookies) == 1
    make_seedbox().check(T0 + 1800)
    assert len(mam.cookies) == 2
    assert load_state(make_seedbox().state_file).not_before == 0


def test_network_error_is_retried_at_the_next_check(make_seedbox, session, mam):
    write_session(session, "abc123")
    make_seedbox(api_url=closed_port_url()).check(T0)
    assert load_state(make_seedbox().state_file).ip == ""

    make_seedbox().check(T0 + 300)
    assert len(mam.cookies) == 1
    assert load_state(make_seedbox().state_file).failures == 0


def test_new_secret_starts_a_new_session(make_seedbox, session, mam):
    write_session(session, "abc123")
    mam.headers = {"Set-Cookie": "mam_id=rotated"}
    seedbox = make_seedbox()
    seedbox.check(T0)

    write_session(session, "fresh")
    seedbox.check(T0 + 300)
    assert mam.cookies == ["mam_id=abc123", "mam_id=fresh"]


def test_same_secret_keeps_the_rotated_mam_id(make_seedbox, session, gluetun, mam):
    """A secret recreated with the same value doesn't undo a rotation."""
    write_session(session, "abc123")
    mam.headers = {"Set-Cookie": "mam_id=rotated"}
    make_seedbox().check(T0)
    session.unlink()
    make_seedbox().check(T0 + 300)
    write_session(session, "abc123\n")
    gluetun.body = {"public_ip": "203.0.113.2"}
    make_seedbox().check(T0 + 600)

    assert mam.cookies == ["mam_id=abc123", "mam_id=rotated"]


@pytest.mark.parametrize("body", [{"public_ip": ""}, "not json"])
def test_no_call_without_a_public_ip(make_seedbox, session, gluetun, mam, body):
    write_session(session, "abc123")
    gluetun.body = body
    make_seedbox().check(T0)

    assert mam.cookies == []


def test_no_call_when_gluetun_is_down(make_seedbox, session, gluetun, mam):
    write_session(session, "abc123")
    gluetun.close()
    make_seedbox().check(T0)

    assert mam.cookies == []


def test_unreadable_state_starts_over(make_seedbox, session, mam):
    write_session(session, "abc123")
    seedbox = make_seedbox()
    seedbox.state_file.parent.mkdir(parents=True)
    seedbox.state_file.write_text("{trunc")
    seedbox.check(T0)

    assert mam.cookies == ["mam_id=abc123"]
    assert load_state(seedbox.state_file).ip == "203.0.113.1"


def test_state_from_another_version_keeps_the_mam_id(make_seedbox, session, mam):
    write_session(session, "abc123")
    seedbox = make_seedbox()
    seedbox.check(T0)
    state = json.loads(seedbox.state_file.read_text())
    state |= {"mam_id": "rotated", "ip": "", "last_call": T0}
    seedbox.state_file.write_text(json.dumps(state))
    make_seedbox().check(T0 + 300)

    assert mam.cookies == ["mam_id=abc123", "mam_id=rotated"]


@pytest.mark.parametrize(
    "header",
    [
        "mam_id=deleted; Max-Age=0; Path=/",
        "mam_id=deleted; expires=Thu, 01 Jan 1970 00:00:01 GMT; Path=/",
    ],
    ids=["max-age", "expires"],
)
def test_deleted_cookie_is_not_a_rotation(make_seedbox, session, mam, header):
    write_session(session, "abc123")
    mam.status, mam.body = 403, {"Success": False, "msg": "Invalid session"}
    mam.headers = {"Set-Cookie": header}
    seedbox = make_seedbox()
    seedbox.check(T0)

    assert load_state(seedbox.state_file).mam_id == "abc123"


def test_no_call_once_stopping(make_seedbox, session, mam):
    write_session(session, "abc123")
    seedbox = make_seedbox()
    seedbox.stop.set()
    seedbox.check(T0)

    assert mam.cookies == []


def test_identifies_itself(make_seedbox, session, mam):
    write_session(session, "abc123")
    make_seedbox().check(T0)

    assert mam.user_agents == [USER_AGENT]
