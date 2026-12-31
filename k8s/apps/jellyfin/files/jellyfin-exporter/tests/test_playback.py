"""Playback speed from client check-ins (jellyfin_stream_playback_speed_ratio)."""

from __future__ import annotations

from datetime import UTC, datetime

import pytest

import exporter

START = 1_800_000_000.0


def iso(seconds: float) -> str:
    # .NET writes seven fractional digits.
    return datetime.fromtimestamp(seconds, UTC).strftime("%Y-%m-%dT%H:%M:%S.%f0Z")


class Player:
    """A client, and the session Jellyfin would show for it.

    Like real clients it only checks in while playing, and like Jellyfin the
    position advances by itself after every check-in.
    """

    def __init__(self, interval: float = 3.0):
        self.now = START
        self.interval = interval
        self.position = 0.0
        self.paused = False
        self.item = "movie"
        self.state = exporter.State(clock=lambda: self.now)
        self.check_in()

    def check_in(self) -> None:
        self.checked_in = (self.now, self.position)
        self.poll()

    def poll(self) -> None:
        at, position = self.checked_in
        automatic = 0 if self.paused else int(self.now - at)
        self.state.update(
            [
                {
                    "Id": "s1",
                    "UserName": "alice",
                    "Client": "Android TV",
                    "DeviceName": "TV",
                    "NowPlayingItem": {"Id": self.item},
                    "PlayState": {
                        "IsPaused": self.paused,
                        "PositionTicks": int((position + automatic) * 1e7),
                    },
                    "LastPlaybackCheckIn": iso(at),
                    "LastActivityDate": iso(at + automatic),
                }
            ]
        )

    def play(self, seconds: float) -> None:
        for _ in range(int(seconds / self.interval)):
            self.wait(self.interval)
            self.position += self.interval
            self.check_in()

    def wait(self, seconds: float) -> None:
        """Pass time without checking in, polled every 1.5s as the socket does."""
        end = self.now + seconds
        while self.now + 1.5 < end:
            self.now += 1.5
            self.poll()
        self.now = end

    def pause(self, seconds: float) -> None:
        self.paused = True
        self.check_in()
        self.wait(seconds)
        self.paused = False
        self.check_in()

    @property
    def ratio(self) -> float | None:
        return self.state.playback_ratios().get("s1")


@pytest.mark.parametrize("interval", [3.0, 10.0])
def test_smooth_playback_is_realtime(interval):
    player = Player(interval)
    player.play(200)
    assert player.ratio == pytest.approx(1.0)


def test_stalls_lower_the_ratio():
    player = Player()
    player.play(60)
    player.wait(60)
    player.play(60)
    assert player.ratio == pytest.approx(120 / 180, abs=0.02)


def test_automatic_progress_is_not_mistaken_for_playback():
    """A first poll long after the check-in sees a position Jellyfin made up."""
    player = Player()
    for _ in range(3):
        player.now += 30
        player.position += 10
        player.checked_in = (player.now, player.position)
        player.now += 20
        player.poll()
    player.now = player.checked_in[0]
    assert player.ratio == pytest.approx(30 / 130, abs=0.01)


def test_recovers_once_the_stall_leaves_the_window():
    player = Player()
    player.wait(60)
    player.play(200)
    assert player.ratio == pytest.approx(1.0)


def test_pauses_do_not_count():
    player = Player()
    player.play(60)
    player.pause(60)
    player.play(60)
    assert player.ratio == pytest.approx(1.0)


@pytest.mark.parametrize("offset", [-30, -300, 30, 600])
def test_seeks_do_not_count(offset):
    player = Player()
    player.play(90)
    player.position += offset
    player.play(60)
    assert player.ratio == pytest.approx(1.0, abs=0.02)


def test_a_suspended_client_is_not_a_stall():
    player = Player()
    player.play(60)
    player.wait(3600)
    player.play(90)
    assert player.ratio == pytest.approx(1.0)


def test_unknown_until_enough_is_observed():
    player = Player()
    player.wait(15)
    player.play(30)
    assert player.ratio is None


def test_expires_when_check_ins_stop():
    player = Player()
    player.play(90)
    player.wait(200)
    assert player.ratio is None


def test_a_new_item_starts_over():
    player = Player()
    player.play(60)
    player.wait(60)
    player.play(30)
    player.item, player.position = "next", 0.0
    player.play(30)
    assert player.ratio is None


def test_sessions_without_check_ins_are_ignored():
    state = exporter.State()
    for check_in in (None, "garbage", "0001-01-01T00:00:00.0000000Z"):
        state.update(
            [
                {
                    "Id": "s1",
                    "NowPlayingItem": {"Id": "i"},
                    "PlayState": {"PositionTicks": None},
                    "LastPlaybackCheckIn": check_in,
                    "LastActivityDate": check_in,
                }
            ]
        )
    assert state.playback_ratios() == {}


def test_is_rendered_with_stream_labels():
    player = Player()
    player.play(90)
    sessions, _, _ = player.state.snapshot()
    text = exporter.render(
        sessions,
        up=True,
        last_success=1.0,
        playback=player.state.playback_ratios(),
    )
    name = "jellyfin_stream_playback_speed_ratio"
    assert f'{name}{{user="alice",client="Android TV",device="TV"}} 1\n' in text
