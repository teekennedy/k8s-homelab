# Invites

Invite links that let people create their own account, at
<https://invites.msng.to>. An admin chooses the groups and expiry, and signs
the invite with a security key. The invitee chooses a username, email address
and display name, and the account is created in LLDAP. They then set a password
with Authelia's reset email, which also confirms their email address.

One image (`files/server`) runs two services:

| | `invites` (this chart) | `invite-provisioner` (`k8s/platform/auth-system`) |
|---|---|---|
| Purpose | Public and admin pages | Checks invites and creates users |
| Reachable from | The internet, through Traefik | `invites` pods only |
| Holds | Its database and OIDC client secret | The LLDAP admin password |
| Kubernetes access | None | Update one ConfigMap; read Jobs |

## Security model

The provisioner trusts nothing from the public service. It checks the
signature, expiry, groups, reserved names and single use itself. It can only
create users and add them to the groups their invite grants. It can't delete
users, set passwords or change details.

- **Signatures.** The WebAuthn challenge is a hash of the exact invite, so its
  groups, expiry and link can't be changed. The trusted public keys are in git
  (`inviteProvisioner.signers`).
- **Groups.** `inviteProvisioner.groups` lists the only groups that invites can
  grant. This also limits the damage if a compromised site shows an admin one
  invite while they sign another.
- **Usernames.** Invitees choose their own. Jellyfin and Forgejo link SSO logins
  to local accounts by username, so `inviteProvisioner.reservedNames` is a
  **security control**. Names that invites have used are never reused.
- **Links.** Browsers don't send the part after `#`, so it stays out of request
  logs. The database stores unused links so that admins can copy them. Anyone
  who can read it or its backups can use those links, but each link still
  creates only one user, with the groups that were signed.
- **Used links** show the password steps, the username, and whether the account
  has Jellyfin and Seerr access, but not the email address or display name. This
  stops when an admin deletes the invite or removes the user.

Why the public service can't just edit the bootstrap ConfigMap and start the
Job: RBAC can't limit what a new Job contains, so `create` on Jobs exposes every
Secret in `auth-system`. The bootstrap files can also set anyone's password and
email, grant any group, and read files in the pod.

Every Authelia user can sign in to Homepage, whatever groups their invite
grants.

## First-time setup

Before `auth-system` first syncs, create the ConfigMap that holds the invited
users. Bootstrap can't start without it, so the sync waits until it exists:

```sh
kubectl -n auth-system create configmap lldap-bootstrap-invited-users \
  --from-literal=users.json= --from-literal=ledger.json='{}'
```

**Only do this on a cluster that has never had invited users.** Otherwise,
[restore it](#backup-and-restore). With an empty one, bootstrap deletes every
invited user. Each cluster that runs `auth-system`, including staging, needs its
own.

It's deliberately not in a chart:

- Argo CD could overwrite a new signup, even if it's set to ignore the data. It
  applies the values it read earlier, without checking for changes since.
- Nothing can create an empty one after a rebuild. Bootstrap stays blocked until
  you restore it.

## Security keys

Authelia's registrations only work on its own domain, so register the same key
again here. Register a backup key too.

1. Sign in, then register the key at <https://invites.msng.to/admin/keys>.
2. Add the config it shows to `inviteProvisioner.signers` in
   `k8s/platform/auth-system/values.yaml`. Until it's deployed, the key can't
   sign invites.

A compromised site could swap in a different key while you register, and the
config wouldn't show it. Only register keys when you trust the running service.

**If you lose a key**, remove it from `signers` and deploy. Its unused invites
stop working. Delete them and make new ones: they would work again if the key
were added back.

Changing the hostname invalidates every key and invite.

## Managing invited users

The `lldap-bootstrap-invited-users` ConfigMap in `auth-system` has two files:

- `users.json`: the users, in the bootstrap script's format. Bootstrap applies
  it on every run. If a user is also in `humans.json` or `local.json`, those
  files win.
- `ledger.json`: which invites have been used or revoked. **Don't edit it**
  except to fix a stuck signup, and **never remove an entry**. That lets its
  invite be used again until it expires, and makes its username available again.

The admin pages can't change users. To change one, including to fix a mistyped
email address, edit `users.json`:

```sh
kubectl -n auth-system edit configmap lldap-bootstrap-invited-users
```

Then run bootstrap by syncing the `auth-system` app in Argo CD. The file is a
series of JSON objects, not an array. Invalid JSON stops both bootstrap and new
signups. Changes made only in LLDAP are overwritten by the next bootstrap.

**To remove a user**, delete their object from `users.json` and run bootstrap,
which deletes their LLDAP account. Leave `ledger.json` alone. Existing app
sessions can last until they expire, and apps keep their own copy of the
account, so delete those too.

**Before creating an account by hand with an invited user's old username**,
remove the old object from `users.json`. Otherwise, bootstrap can give the new
account the old user's email address, and **they could reset its password**.
Nothing warns you about this. If you remove a user from `local.json`, reserve
their username, or an invitee could take over their old app accounts.

### Stuck signups

The provisioner saves each user before creating their account. It keeps retrying
unfinished signups, and logs an error each time one fails. If that continues for
more than five minutes, the `InviteSignupStuck` alert fires. It also fires if the
provisioner can't read `lldap-bootstrap-invited-users`. Check the logs:

```sh
kubectl -n auth-system logs deploy/invite-provisioner
```

"LLDAP has a user with this username who may be this invite's" means the account
doesn't match `users.json`. **Fix this before the next bootstrap run.** Find out
whose account it is. If the redemption has a `userUuid`, compare it with the
account's UUID in LLDAP.

- **It's the invitee's:** make `users.json` and LLDAP match. The next retry
  finishes the signup.
- **It's someone else's:** in one edit, remove the invitee's object from
  `users.json` and change the redemption's `status` in `ledger.json` from
  `pending` to `complete`. That stops the retries. The invite and username still
  can't be used again. Create a new invite if needed.

The alert makes this easier to catch, but doesn't stop bootstrap. Any
`auth-system` sync can run it, including one from an automerged update.

An invitee's account can also be deleted if its email address changes in LLDAP
just after it's created, before its UUID is saved. If that happens, create a new
invite.

## Backup and restore

**Bootstrap deletes every user that isn't in its files.** If the ConfigMap or
its `users.json` is missing, the Job can't start, so it deletes nobody. **If it's empty, bootstrap
deletes every invited user.** Their Authelia registrations and app accounts
aren't deleted, but their passwords are lost.

The ConfigMap is in etcd. k3s takes an etcd snapshot every 12 hours on each
server, and restic backs those up to S3 every night with the rest of
`/persistent` (see `docs/backups.md`). Keep two limits in mind:

- Anything that changed after the snapshot is lost. If backups are running
  normally, the newest one in S3 is up to about 28 hours old.
- Restoring a snapshot rolls back the **whole cluster**. To get only this
  ConfigMap, you'd need to load the snapshot into a separate, temporary etcd or
  k3s. We haven't tested that.

A direct export is current and much easier to restore. Make one before rebuilding
the cluster or editing this ConfigMap. It contains personal details, so keep it
out of git:

```sh
kubectl -n auth-system get configmap lldap-bootstrap-invited-users -o json \
  | jq '{apiVersion, kind, metadata: {name: .metadata.name, namespace: .metadata.namespace}, data}' \
  > invited-users-backup.json
```

**If you rebuild the cluster without restoring etcd, restore this ConfigMap
instead of creating an empty one.** Bootstrap can't start until you do:

```sh
kubectl create namespace auth-system # if it doesn't exist yet
kubectl create -f invited-users-backup.json
```

`create` won't overwrite an existing ConfigMap. If there already is one, don't
run bootstrap or let `auth-system` sync until you've compared the two and
restored the missing data. Restoring an old ledger, including from an etcd
snapshot, can make invites used or revoked since then work again, until they
expire. To prevent that, remove the old keys from `signers`.

Restoring an old `users.json` drops anyone invited since then. If LLDAP still has
their accounts, the next bootstrap deletes them. After an etcd restore, add the
missing users back before bootstrap runs.

The invite database is on the `invites-data` volume, which Longhorn backs up.
Losing it stops its links working, but doesn't affect accounts.

## Reserving names

Before adding a local or service account to any app, add its username to
`inviteProvisioner.reservedNames`. Names containing `admin` are always reserved.

That list is public. Keep people's names in this optional ConfigMap instead, one
per line. It takes effect within a couple of minutes, without a restart:

```sh
kubectl -n auth-system create configmap invite-provisioner-reserved-names \
  --from-file=names=/path/to/names.txt
```

## What each app accepts

The field rules in `files/server/invite/policy.go` only allow what every app
below accepts, and `compat_test.go` checks them against copies of the apps' own
rules. **Check an app's rules, and how it links accounts, before adding its
group to `inviteProvisioner.groups`.** Check them again after a major upgrade.

Checked on 2026-11-28:

| App | Username | Email | Display name | Password |
|---|---|---|---|---|
| LLDAP | ASCII is lowercased; up to 255 | Unique, ignoring case | No character rules found | 8 or more, but only in its web UI and CLI |
| Authelia 4.39.24 | Used to sign in | Used to sign in and reset passwords | Reset emails and the `name` claim | 12–128 bytes (`password_policy`) |
| Jellyfin 12.4 | Letters, digits, spaces and `-'._@+`; ignores case | Can be used to sign in | Not used | Checked by LLDAP |
| SeerrNG 3.72.40 | Up to 254 to sign in, or 100 from OIDC | Up to 254 | Not used | Jellyfin's, up to 1024. **Trims spaces from both ends** |
| RomM 5.4.1 | 3–255 of `A-Za-z0-9_-` | ASCII, up to 255 | Not used | Not used with SSO |
| FreshRSS 1.30.4 | Up to 39 of `A-Za-z0-9_.@-`; can't start with `.`, `@` or `-` | Optional | Not used | Not used with SSO |
| Forgejo 17.0.2* | `A-Za-z0-9_-`, without repeated or trailing separators | Links accounts if no username matches | Full name | Not used with SSO |
| Homepage 2.8.0 | Used if there's no display name | Saved in the session | Saved in the session | Not used |

\* Invites can't grant access to Forgejo. It links accounts by username before
email, so review `ACCOUNT_LINKING` before changing that. Argo CD, Grafana and
Hermes haven't been checked, and invites can't grant access to them either. The
Jellyfin row is based on its LDAP plugin's source and both plugins' settings.
The SSO plugin's source wasn't available.

- **First character:** LLDAP's bootstrap script passes values to `jo`, which
  reads a file if a value starts with `@`, `%` or `:`, even with `-s`. No field
  can start with these. Otherwise, a display name could expose the LLDAP admin
  password. Keep this rule.
- **Passwords:** change them in Authelia. LLDAP's web UI doesn't use Authelia's
  policy.
- **Jellyfin and Seerr:** new users need to sign in to Jellyfin with their
  password first, because accounts created through SSO can reject it (see the
  Jellyfin README). Seerr doesn't create accounts through OIDC, so new users
  sign in with Jellyfin. That's why `seerr-users` requires `jellyfin-users`.

## Development

Changes to `files/server` are released as `invites-<version>`. This chart and
`inviteProvisioner` must use the same version, because they share an API.

`go test ./...` covers everything except a real LLDAP server. For that, set
`LLDAP_TEST_URL` and see `provisioner/lldap_integration_test.go`.
