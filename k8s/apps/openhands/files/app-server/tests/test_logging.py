import logging
import sys

import httpx

from app_server.main import RedactingFormatter

WEBHOOK = "https://discord.com/api/webhooks/123/t0k-en_X"


def _format(msg: str, *args, exc_info=None) -> str:
    record = logging.LogRecord(
        "x", logging.INFO, __file__, 1, msg, args or None, exc_info
    )
    return RedactingFormatter("%(name)s %(message)s").format(record)


def test_session_keys_are_redacted_from_logged_urls():
    message = _format(
        '%s - "WebSocket %s" [accepted]',
        "127.0.0.1:1",
        "/runtime/sbx-1/sockets/events/c?session_api_key=s3cr3t&x=1",
    )
    assert "s3cr3t" not in message
    assert "session_api_key=<redacted>&x=1" in message


def test_webhook_tokens_are_redacted_from_logged_urls():
    message = _format(
        'HTTP Request: %s %s "%s"', "POST", httpx.URL(WEBHOOK), "HTTP/1.1 204"
    )
    assert "t0k-en_X" not in message
    assert '/api/webhooks/123/<redacted> "HTTP/1.1 204"' in message


def test_tracebacks_are_redacted():
    response = httpx.Response(404, request=httpx.Request("POST", WEBHOOK))
    try:
        response.raise_for_status()
    except httpx.HTTPStatusError:
        message = _format("could not report", exc_info=sys.exc_info())
    assert "HTTPStatusError" in message and "/webhooks/123/<redacted>" in message
    assert "t0k-en_X" not in message


def test_records_without_secrets_are_untouched():
    assert _format("a %s", "b") == "x a b"
    path = "/api/automation/v1/webhooks?limit=100"
    assert _format(path) == f"x {path}"
