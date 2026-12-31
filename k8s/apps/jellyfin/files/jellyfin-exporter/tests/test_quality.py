"""Transcode speed and requested vs delivered bitrate."""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import parse_qs, urlsplit

import pytest

import exporter

LABELS = '{user="alice",client="Android TV",device="TV"}'
SPEED = "jellyfin_stream_transcode_speed_ratio" + LABELS
TARGET = "jellyfin_stream_target_bitrate_bps" + LABELS
DELIVERED = "jellyfin_stream_delivered_bitrate_bps" + LABELS


def session(framerate=48.0, paused=False, device_id="ABC", **transcoding):
    return {
        "UserName": "alice",
        "Client": "Android TV",
        "DeviceName": "TV",
        "DeviceId": device_id,
        "NowPlayingItem": {
            "MediaStreams": [
                {"Type": "Audio"},
                {"Type": "Video", "RealFrameRate": 24.0},
            ]
        },
        "PlayState": {"IsPaused": paused, "PlayMethod": "Transcode"},
        "TranscodingInfo": {
            "Framerate": framerate,
            "Bitrate": 16_000_000,
            **transcoding,
        },
    }


def segment(start: str, seconds: float, size: int, device="abc", **overrides) -> str:
    return json.dumps(
        {
            "RequestPath": f"/videos/x/hls1/main/0.ts?DeviceId={device}&ApiKey=k",
            "DownstreamStatus": 200,
            "StartUTC": f"2026-12-31T02:01:{start}Z",
            "Duration": int(seconds * 1e9),
            "DownstreamContentSize": size,
            **overrides,
        }
    )


def rendered(*sessions, **kwargs) -> dict[str, float]:
    text = exporter.render(sessions, up=True, last_success=1.0, **kwargs)
    samples = [ln for ln in text.splitlines() if not ln.startswith("#")]
    names = [ln.rpartition(" ")[0] for ln in samples if "jellyfin_stream_" in ln]
    assert len(names) == len(set(names)), "duplicate series"
    return {ln.rpartition(" ")[0]: float(ln.rpartition(" ")[2]) for ln in samples}


class TestTranscodeSpeed:
    def test_is_a_multiple_of_the_source_framerate(self):
        assert rendered(session(framerate=48.0))[SPEED] == 2.0

    def test_a_stalled_transcode_reports_zero(self):
        assert rendered(session(framerate=0.0))[SPEED] == 0

    def test_is_omitted_once_ffmpeg_has_exited(self):
        m = rendered(session(framerate=None))
        assert SPEED not in m
        assert m[TARGET] == 16_000_000

    def test_is_omitted_without_a_source_framerate(self):
        raw = session()
        raw["NowPlayingItem"] = {"Name": "Something"}
        assert SPEED not in rendered(raw)


class TestStreamGauges:
    def test_direct_play_has_none(self):
        raw = session()
        del raw["TranscodingInfo"]
        assert not [k for k in rendered(raw) if k.startswith("jellyfin_stream_")]

    def test_paused_sessions_have_none(self):
        m = rendered(session(paused=True), delivered={"abc": 5e6})
        assert not [k for k in m if k.startswith("jellyfin_stream_")]

    def test_delivered_matches_device_id_ignoring_case(self):
        assert rendered(session(), delivered={"abc": 5e6})[DELIVERED] == 5e6

    def test_sessions_sharing_labels_report_the_worst(self):
        m = rendered(session(framerate=48.0), session(framerate=24.0))
        assert m[SPEED] == 1.0

    def test_delivery_up_only_when_configured(self):
        assert "jellyfin_delivery_up" not in rendered()
        assert rendered(delivery_up=False)["jellyfin_delivery_up"] == 0


class TestDeliveredBitrates:
    def test_ignores_idle_time_between_segments(self):
        lines = [segment(s, 2, 1_000_000) for s in ("00", "10", "20")]
        assert exporter.delivered_bitrates(lines) == {"abc": pytest.approx(4e6)}

    def test_merges_overlapping_requests(self):
        lines = [
            segment("00", 4, 1_000_000),
            segment("01", 1, 1_000_000),
            segment("02", 4, 1_000_000),
        ]
        assert exporter.delivered_bitrates(lines) == {"abc": pytest.approx(4e6)}

    def test_parses_traefik_nanosecond_timestamps(self):
        lines = [
            segment("00", 2, 1_000_000, StartUTC=f"2026-12-31T02:01:{s}.319620243Z")
            for s in ("00", "10", "20")
        ]
        assert exporter.delivered_bitrates(lines) == {"abc": pytest.approx(4e6)}

    def test_needs_several_segments(self):
        assert exporter.delivered_bitrates([segment("00", 2, 1)] * 2) == {}

    def test_skips_unusable_lines(self):
        good = [segment(s, 2, 1_000_000) for s in ("00", "10", "20")]
        bad = [
            "not json",
            "[]",
            "{}",
            segment("30", 9, 1, DownstreamStatus=499),
            segment("30", 9, 1, RequestPath="/videos/x/hls1/main/0.ts"),
            segment("30", 9, 1, RequestPath="/videos/x/main.m3u8?DeviceId=abc"),
        ]
        assert exporter.delivered_bitrates(good + bad) == {"abc": pytest.approx(4e6)}


class TestRefreshDelivery:
    @pytest.fixture
    def loki(self):
        lines = [segment(s, 2, 1_000_000) for s in ("00", "10", "20")]
        seen = []

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                seen.append(urlsplit(self.path))
                body = json.dumps(
                    {"data": {"result": [{"values": [["1", ln] for ln in lines]}]}}
                ).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        server = HTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        yield f"http://127.0.0.1:{server.server_port}", seen
        server.shutdown()
        server.server_close()

    def test_queries_loki(self, loki):
        url, seen = loki
        delivery = exporter.ExpiringCounts()
        exporter.refresh_delivery(exporter.LokiClient(url, "{a}"), delivery, 180)
        assert delivery.snapshot() == {"abc": pytest.approx(4e6)}
        assert seen[0].path == "/loki/api/v1/query_range"
        params = parse_qs(seen[0].query)
        assert params["query"] == ["{a}"]
        assert params["since"] == ["180s"]

    def test_failure_leaves_delivery_unknown(self):
        delivery = exporter.ExpiringCounts()
        client = exporter.LokiClient("http://127.0.0.1:1", "{a}", timeout=1)
        exporter.refresh_delivery(client, delivery, 180)
        assert delivery.snapshot() is None
