# jellyfin-exporter

Prometheus exporter for Jellyfin.

## Goals

1. Track jellyfin streaming usage and transcoding performance.
2. Block kured node reboots while there are active streams.
3. Inform configuration and maintenance decisions.

## Metrics

| Metric | Notes |
| --- | --- |
| `jellyfin_active_streams` | playing and **not paused** |
| `jellyfin_paused_streams` | media loaded but paused |
| `jellyfin_active_video_transcodes` | unpaused sessions re-encoding video |
| `jellyfin_active_audio_transcodes` | unpaused sessions re-encoding audio |
| `jellyfin_session_info` | per-session labels, always `1` |
| `jellyfin_stream_playback_speed_ratio` | playback speed over the last 3 minutes, as a fraction of realtime |
| `jellyfin_stream_transcode_speed_ratio` | ffmpeg speed as a multiple of realtime, while it runs |
| `jellyfin_stream_target_bitrate_bps` | total bitrate requested of the transcode |
| `jellyfin_stream_delivered_bitrate_bps` | throughput to the client over the last 3 minutes, HLS only |
| `jellyfin_delivery_up` | whether delivered bitrates are current |
| `jellyfin_library_items` | library size by `type` (`movie`, `series`, `episode`, …) |
| `jellyfin_media_size_bytes` | apparent size of the media directory, by top-level `folder` |
| `jellyfin_up` | whether the last Jellyfin query succeeded |
| `jellyfin_exporter_last_success_timestamp_seconds` | freshness |

`jellyfin_session_info` carries `user`, `client`, `device`, `play_method`,
`paused`, `video_transcode`, `audio_transcode`, `hardware_acceleration` and
`transcode_reasons`. It deliberately omits the item name: titles churn
constantly and would make the series unbounded.

The `jellyfin_stream_*` gauges cover unpaused sessions, labelled `user`,
`client` and `device`, and are omitted when unknown.

## Stream quality

`JellyfinPlaybackStalling` fires when a client buffers, whatever the cause and
whether or not it is transcoding. It compares how far the playback position
moved between the client's check-ins with how long that took. Pauses and seeks
are excluded. Clients stop checking in while they buffer, so a stall shows up
when playback resumes, and one that never resumes does not show up at all.
Playing slower than 1x on purpose reads as stalling, and faster hides it.

Two things make a transcoded stream buffer, and each has an alert:

- `JellyfinTranscodeSlow`: ffmpeg is encoding slower than playback. The speed
  is the fps in Jellyfin's `TranscodingInfo`, which it parses from ffmpeg's
  progress output, over the source frame rate. It averages over the whole
  transcode, and reads low if Jellyfin's transcode throttling is enabled or if
  the client caps the frame rate below the source's.
- `JellyfinDeliverySlow`: the client receives less than the target bitrate.

Jellyfin does not track what clients receive, so the delivered bitrate comes
from Traefik's access logs, queried from Loki every 30 seconds and matched to
sessions by device ID. It is bits sent over time spent sending, so a client
that has filled its buffer and is idling between segments is not penalised.
Very small segments fit in socket buffers and read as faster than they were.

Direct play has no delivered bitrate: it is usually one long request, which
Traefik only logs once it ends. Neither do clients that bypass Traefik.

`JellyfinDeliveryUnknown` fires once the Loki query has failed for 24 hours,
since `JellyfinDeliverySlow` cannot fire without it. kured ignores it.

Thresholds are under `monitoring.exporter.prometheusRule` in `values.yaml`.

## Reboot gating

`jellyfin_active_streams` backs the `JellyfinStreamActive` alert which blocks
kured from rebooting a node.

That alert notifies nobody, by design: it is a gate, and somebody watching a
film is not news. Alertmanager routes it to the `null` receiver alongside
`ResticBackupRunning` (see `alertmanager.config.route` in
`k8s/platform/monitoring-system/values.yaml`). kured reads firing alerts from
Prometheus directly, not from Alertmanager, so dropping the notification does
not weaken the gate — and unlike a silence, it stays in git and never expires.

Paused sessions are excluded on purpose. If a stream is paused it will remain
active until the user closes the app and Jellyfin's idle-reaper reaps the
session, or until the stream has been paused for `InactiveSessionThreshold`
minutes. `InactiveSessionThreshold` defaults to 0, which would keep paused
sessions active indefinitely.

If the exporter cannot reach Jellyfin it reports zeroes with `jellyfin_up 0`,
so an exporter outage lets reboots proceed rather than blocking them forever.

## How it gets its data

A WebSocket to Jellyfin's `/socket`, subscribed with `SessionsStart`, plus a
60-second `GET /Sessions` reconcile for drift correction and as a fallback when
the socket flaps. State expires after `STALE_AFTER` seconds so a silently dead
socket cannot pin the reboot gate open.

Library counts come from a separate, slower `GET /Items/Counts` poll. They are
for dashboards (homepage's Jellyfin tile reads them from Prometheus, so homepage
needs no Jellyfin API key). They never affect `jellyfin_up` or the stream
gauges, and they are omitted, not zeroed, after three failed polls.

Media size comes from walking `MEDIA_PATH`, the `media` subPath of the
`jellyfin-data` SMB volume mounted read-only. No existing metric covers it: the
smallest ZFS dataset holding it is `storage/nas`, which also holds every other
share. It sums apparent file sizes like `du -sb`, so ZFS compression is not
reflected. The mount means the exporter cannot start while the SMB share is
unavailable, which is also when Jellyfin has nothing to stream.

## How it runs

`exporter.py`, `pyproject.toml`, `uv.lock` and `.python-version` are shipped
as a ConfigMap and run with `uv run --frozen` on the uv image whose Python
matches `.python-version`, so the pod installs exactly the locked dependencies
the tests ran against. `dagger check helmfile` enforces that pairing.

Because `uv` reads the project once at startup, a ConfigMap change on its own
would leave the running interpreter on the old code. The Deployment therefore
carries a `checksum/config` annotation over the ConfigMap, which is why it lives in
`templates/jellyfin-exporter-deployment.yaml` rather than being an app-template
controller: a subchart cannot read the parent chart's `files/`, so
app-template's own `checksum/configMaps` can never see this script.

The consequence worth knowing: a pod start fetches `websockets` from PyPI, so
the exporter cannot start while PyPI is unreachable. That degrades to
`jellyfin_up` absent, which *permits* node reboots rather than blocking them —
see `JellyfinExporterDown` below.

## Deploying it, or not

| Value | Effect |
| --- | --- |
| `exporter.enabled` | The exporter itself — Deployment, Service, ConfigMap, ServiceMonitor and alert rules all follow this one flag. |
| `monitoring.exporter.serviceMonitor.enabled` | Prometheus scrapes the exporter. |
| `monitoring.exporter.prometheusRule.enabled` | `JellyfinStreamActive` / `JellyfinStuckSession` / `JellyfinPlaybackStalling` / `JellyfinTranscodeSlow` / `JellyfinDeliverySlow` / `JellyfinDeliveryUnknown` / `JellyfinExporterDown`. Turning this off leaves node reboots ungated. |

## Configuration

| Env var | Default | Purpose |
| --- | --- | --- |
| `JELLYFIN_URL` | *(required)* | e.g. `http://jellyfin-main:8096` |
| `JELLYFIN_API_KEY` | *(required)* | Jellyfin API key |
| `LISTEN_PORT` | `9101` | metrics port |
| `RECONCILE_INTERVAL` | `60` | REST poll interval, seconds |
| `STALE_AFTER` | `max(90, interval × 2.5)` | state expiry, seconds |
| `LIBRARY_INTERVAL` | `300` | library count poll interval, seconds |
| `MEDIA_PATH` | *(unset: disabled)* | directory to measure for `jellyfin_media_size_bytes` |
| `MEDIA_INTERVAL` | `900` | media scan interval, seconds |
| `LOKI_URL` | *(unset: disabled)* | Loki to read Traefik access logs from |
| `DELIVERY_LOG_QUERY` | *(required with `LOKI_URL`)* | LogQL selecting HLS segment requests |
| `DEVICE_ID` | `jellyfin-exporter` | shown in Jellyfin's device list |
| `LOG_LEVEL` | `INFO` | |

### API key

Jellyfin API keys live in Jellyfin's own database and can only be created
through the admin UI, so this one cannot be generated declaratively the way
`api-keys` is. Create it once, by hand:

1. Jellyfin → Dashboard → API Keys → **+**, name it `jellyfin-exporter`.
2. ```sh
   kubectl -n jellyfin create secret generic jellyfin-exporter-api-key \
     --from-literal=JELLYFIN_API_KEY=<the key>
   ```

## Running tests

```sh
cd k8s/apps/jellyfin/files/jellyfin-exporter
uv sync --dev
uv run pytest
```

That runs everything, integration tests included. They exercise the exporter
against the stub Jellyfin server in `tests/conftest.py`, which serves both
`GET /Sessions` and the `/socket` WebSocket, so they need no cluster and run in
CI unattended.

To point the same tests at a real server instead:

```sh
kubectl -n jellyfin port-forward svc/jellyfin-main 8096:8096

export JELLYFIN_URL=http://localhost:8096
export JELLYFIN_API_KEY=<key>
uv run pytest -m integration
```

Setting both variables switches the `jellyfin_target` fixture over; unset, it
falls back to the stub. The integration tests are read-only — they query
sessions and open a WebSocket, and never touch playback — so they are safe to
run against a live Jellyfin deployment.
