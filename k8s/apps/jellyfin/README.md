# Jellyfin

This helm chart contains the jellyfin media server, as well as some supporting services to request, download, and manage the media.

## Manual configuration steps

After deploying the helm chart, you'll need to do some manual steps to setup users and sync API keys:
- Go to prowlarr and add apps for sonarr and radarr. The API keys for sonarr and radarr are in the `api-keys` secret.
- Create your administrator account on jellyfin, then go to https://jellyfin.msng.to/web/#/dashboard/keys and create API keys for seerr (`k8s/apps/seerr`), radarr, sonarr, and jellyfin-exporter.
  Add the jellyfin-exporter key as described in [its README](files/jellyfin-exporter/README.md#api-key).
  Add the other jellyfin API keys to the corresponding service.
- Qbittorrent will generate a temporary password for the admin user and log it to stdout on startup.
  Login with the temporary username / password and then reset the password. Otherwise it will be reset every time qbittorrent is restarted.
  Add the username and password to the `qbittorrent-credentials` secret.
  Assuming a username of `admin`, you can copy the password to your clipboard and use the following command to setup the secret:
  `kubectl -n jellyfin create secret generic qbittorrent-credentials --from-literal=username="admin" --from-literal=password="$(pbpaste)"`
- Create an API key named `jellyfin-exporter` on the same dashboard page and store it for the metrics exporter:

  `kubectl -n jellyfin create secret generic jellyfin-exporter-api-key --from-literal=JELLYFIN_API_KEY="$(pbpaste)"`
- Create an API key named `jellyfin-backup` for the nightly backup job:

  `kubectl -n jellyfin create secret generic jellyfin-backup-api-key --from-literal=JELLYFIN_API_KEY="$(pbpaste)"`
- Set `InactiveSessionThreshold` to `60` minutes in Jellyfin's `/data/config/config.xml` (the setting cannot be edited via the UI). It defaults to `0`,
  which disables paused-session cleanup. This could lead to 'stuck' sessions that block reboot indefinitely.
- To register the VPN's IP as a MAM dynamic seedbox IP, create an API session
  in MAM under Preferences → Security with "Allow session to set dynamic seedbox"
  enabled. Get the currently connected VPN server public IP address from the logs
  of the `mam-seedbox` container in the downloader pod and set it as the initial
  IP address for the session. Lock the session by IP, not ASN, since the latter
  cannot be dynamically updated via the API. Add a label / note for the session
  if you want, and submit. Then, add the session's `mam_id` to kubernetes:

  `kubectl -n jellyfin create secret generic mam-seedbox-session --from-literal=mam_id="$(pbpaste)"`

  The `mam-seedbox` container in the downloader pod picks it up within a few minutes, no restart needed.
  It registers a new VPN IP as soon as it sees one and leaves rate limiting to MAM: a 429 or a network error
  is retried at the next check, while other errors (such as a rejected session) are retried with exponential
  backoff, up to 6 hours. MAM's `Retry-After` is always honoured. It keeps the current (possibly rotated)
  `mam_id`, the last registered IP and the next allowed call time in `/config/mam-seedbox/state.json` on the
  qbittorrent volume. Replacing the secret with a new `mam_id` starts over with the new session.

## Anime

Sonarr and Radarr handle anime and everything else alike. configarr adds
TRaSH's `[Anime] Remux-1080p` quality profile to both, and anime root folders:
`/data/media/anime` for Sonarr and `/data/media/anime-movies` for Radarr
(Jellyfin libraries can't mix shows and movies). Seerr recognizes anime by
TMDB's "anime" keyword and sends it to the same Sonarr or Radarr with its
anime profile and root folder. Radarr has a single naming scheme, so anime
movies are named like other movies. The rest is set by hand:

- Seerr → Settings → Services → Sonarr: set the anime quality profile to
  `[Anime] Remux-1080p` and the anime root folder to `/data/media/anime`.
- Seerr → Settings → Services → Radarr → Override Rules: add a rule with
  keyword `anime`, root folder `/data/media/anime-movies` and quality profile
  `[Anime] Remux-1080p`. Radarr has no anime settings of its own; the rule is
  how Seerr routes anime movies.
- Seerr → Settings → Metadata: set Anime to TVDB. Sonarr numbers anime
  seasons by TVDB, so requested seasons then match what it downloads.
- Jellyfin: an **Anime** library (content type Shows) on `/media/anime`, and
  an **Anime Movies** library (content type Movies) on `/media/anime-movies`.
- Existing anime shows: in Sonarr's series editor, change the root folder
  (moving the files) and the quality profile, then rescan both Jellyfin
  libraries.
- Existing anime movies: in Radarr, add a custom filter for Keywords contains
  `anime`, select all the results and bulk edit them: change the root folder
  (moving the files) and the quality profile. Then rescan both Jellyfin movie
  libraries.

## Backups

Apps that can back themselves up write their backups to the NAS, one static
NFS volume per directory under `/storage/nas/backups` (`templates/nas-backups.yaml`,
directories pre-created by `nix/modules/nfs-mtls`). Each app keeps only its
latest backup. History comes from restic, which snapshots `/storage/nas/backups`
to S3 daily (`k8s/platform/restic`).

- **Prowlarr, Radarr, Sonarr**: their own scheduled backup task (config +
  database zip). Each app's default backup folder, `/config/Backups`, is its
  subdirectory of `/storage/nas/backups/arr-stack`. Backup interval and
  retention are both one day, set through each app's API by the
  `arr-backup-settings` container in the configarr CronJob
  (`files/arr-backup-settings/reconcile.py`), because those settings
  live in the app database. To restore, upload the zip from
  `/config/Backups/scheduled` on the app's System → Backup page.
- **Jellyfin**: Jellyfin can only back up on request, so the `jellyfin-backup`
  CronJob calls its backup API nightly and deletes the older archives
  (`files/jellyfin-backup/backup.py`). The archive holds the
  database, config, users, libraries, collections, playlists and subtitles,
  but not metadata, trickplay or plugins. Its backup folder,
  `/data/data/backups`, is `/storage/nas/backups/jellyfin`; restore from
  Dashboard → Backups.

  The same job also writes `jellyfin-extras-<timestamp>.tar` beside each
  archive: `/data/plugins` (installed plugins and their settings, including the
  LDAP and SSO credentials) and every plugin database in `/data/data`. It reads
  them from `jellyfin-data`, which is ReadWriteOnce, so the job only schedules
  onto the node running Jellyfin. Jellyfin loads plugins at startup, so to
  restore, extract the tar from the backup folder over `/data` and restart the
  pod.

  Metadata and trickplay are refetched or regenerated, so `jellyfin-data` is
  trim-only in Longhorn.
- **qBittorrent**: no built-in backups; its volume stays in Longhorn's backup
  group.
- **Cleanuparr**: not backed up; its settings are quick to recreate.

### Logging

Logs go to stdout, where Alloy collects them. File logging is turned off where
the app allows it (`<APP>__LOG__LEVEL=off` for the arr apps, `FileLogger` in
qBittorrent's config, a console-only `logging.json` for Jellyfin). Cleanuparr
and Jellyfin's FFmpeg and plugin logs can't be turned off, so their log
directories are emptyDirs.

## Observability

The `jellyfin-exporter` deployment exports metrics to Prometheus. Its
ServiceMonitor and alert rules ship with this chart and can be turned on or off
under `monitoring:` in `values.yaml`. See
[files/jellyfin-exporter/README.md](files/jellyfin-exporter/README.md).

## Login: SSO and username/password both backed by LDAP

Jellyfin accepts two logins and they share one password, because both ultimately
read the same LDAP server as a single source of truth:

- **SSO** (`Community SSO for Jellyfin`): used by the web UI and anything that
  can open a browser.
- **Username / password** (`LDAP-Auth`): used by the official Jellyfin client
  apps, which do not support the SSO flow.

LLDAP is the single source of truth. A user changes their password in Authelia
and both logins follow; there is no separate Jellyfin password to keep in sync.

### What is declarative vs. manual

In git (see the commit that added this section):

- `jellyfin_bind_user` in `k8s/platform/auth-system/files/lldap-bootstrap/user-configs/`,
  in the `lldap_strict_readonly` group — Jellyfin only reads from LLDAP.
- Its generated password, `lldap-jellyfin-bind-user` in `auth-system`.
- `system-ca-bundle` (`k8s/foundation/cert-system`), a trust-manager Bundle of
  public roots plus our internal CA, mounted over the image's
  `/etc/ssl/certs/ca-certificates.crt`. LLDAP's LDAPS cert is issued by
  `internal-ca` and the LDAP-Auth plugin validates against the system store.

Not in git, because plugin config lives on the jellyfin PVC and holds the bind
password in plaintext — same as the existing SSO plugin:

**LDAP-Auth plugin** (install "LDAP Authentication" from the catalog, then
Dashboard → Plugins → LDAP-Auth):

| Setting | Value |
| --- | --- |
| LDAP Server | `lldap.auth-system.svc.cluster.local` |
| LDAP Port | `6360` |
| Secure LDAP | enabled (StartTLS off, Skip SSL Verify off) |
| LDAP Bind User | `uid=jellyfin_bind_user,ou=people,dc=msng,dc=to` |
| LDAP Bind Password | `kubectl get secret -n auth-system lldap-jellyfin-bind-user -o jsonpath='{.data.password}' \| base64 -d` |
| LDAP Base DN | `ou=people,dc=msng,dc=to` |
| LDAP Search Filter | `(&(objectClass=person)(\|(memberOf=cn=jellyfin-users,ou=groups,dc=msng,dc=to)(memberOf=cn=jellyfin-admins,ou=groups,dc=msng,dc=to)))` |
| LDAP Search Attributes | `uid, mail` — username *or* email, mirroring Authelia's `users_filter`; verified that both resolve to the same account rather than creating a second one |
| LDAP Uid Attribute | `uid` |
| **LDAP Username Attribute** | **`uid`** |
| Admin Base DN / Admin Filter | *(both empty)* |
| Allow Password Change | off |

The plugin also has an `LdapRootCaPath`. Pointing it at a mount of the existing
`cluster-ca-bundle` (internal CA only) would work just as well and would let
`system-ca-bundle` be deleted — a smaller footprint, at the cost of one more
plugin setting to remember. Either is fine; the current setup uses the trust
store so nothing plugin-side has to be configured for TLS.

Two of those are load-bearing:

- **`LDAP Username Attribute` must be `uid`.** It defaults to `cn`, which in
  LLDAP is the display name (`MsFitz`, not `msfitz`). On the wrong value the
  plugin does not match the existing Jellyfin account and creates a *second*
  one, orphaning watch history and the user's link to their Seerr account,
  which keys on the Jellyfin user GUID.
- **The search filter scopes login to the jellyfin groups**, so service accounts
  like `authelia_bind_user` cannot log in.

Admin/Filter are left empty deliberately: no admin rights are *granted* by LDAP.
An account that is already an administrator keeps that flag when it moves onto
the LDAP provider, so `tkennedy` is still an admin — but a new LDAP user can
never become one by editing a group in LLDAP.

`breakglass-admin` is the local account that stays behind: it is the way back in
if LLDAP is unavailable, so it must never be moved onto the LDAP provider.
`jellyseerr` is a service account and stays local for the same reason.

**SSO plugin:** `AllowExistingAccountLink` must be **enabled**. Whichever method
a user logs in with first creates their Jellyfin account; with linking off, the
*other* method is then refused with "a pre-existing unlinked Jellyfin account
exists". It is safe here because both methods take the username from the same
LLDAP `uid` — but it does mean an LLDAP uid matching one of the remaining local
account names (`breakglass-admin`, `jellyseerr`) would link to it, so avoid
creating those uids in LLDAP. Invitees choose their own usernames, so every
local account must also be reserved in `inviteProvisioner.reservedNames` in
`k8s/platform/auth-system/values.yaml`. Names containing `admin` already are.
Reserve new local accounts **before** creating them here.

### Moving an existing user onto LDAP

`AuthenticationProviderId` is per-user and sticky: installing the plugin does
not migrate anyone. An account created before LDAP (or by SSO) stays on
`DefaultAuthenticationProvider` and will reject the user's LLDAP password with a
401 until it is flipped. There is no UI for this; it is a policy field:

```sh
# GET /Users, then POST /Users/{id}/Policy with
#   AuthenticationProviderId = Jellyfin.Plugin.LDAP_Auth.LdapAuthenticationProviderPlugin
```

If the Jellyfin username does not already equal the LLDAP uid, rename the
Jellyfin account *first* (`POST /Users/{id}` with the new `Name`) — that keeps
the account GUID and therefore the watch history. Creating a fresh account and
letting the old one rot loses both.

The rename matters for SSO too, not just LDAP: the SSO plugin finds the account
by `preferred_username`, so an admin account named `T` for LLDAP uid `tkennedy`
would have caused SSO to provision a *second* admin account instead of reusing
the existing one. `Ky` → `cleek` and `T` → `tkennedy` were both migrated for
this reason.

The plugin keeps its own link list (`LdapUsers` in its config) separate from the
policy field, but it populates that automatically on first successful login — a
flipped account does not need to be added to it by hand.
