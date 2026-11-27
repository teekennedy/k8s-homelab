# Wizarr

[Wizarr](https://docs.wizarr.dev) hands out invitation links that create
Jellyfin accounts and walk new users through setting up a client. It is public
at `https://invites.msng.to`.

## Authentication

Wizarr has no OIDC client of its own. Its SSO mode is `DISABLE_BUILTIN_AUTH`,
which turns `/login` into "sign in whoever asks as admin" and expects a proxy
in front. Here that proxy is a dedicated oauth2-proxy (`wizarr-auth`), which
owns the HTTPRoute and signs admins in through Authelia (client `wizarr`,
LLDAP groups `wizarr-admins` and `full-admin`, always two-factor).

Invitees have no account yet, so the invite pages (`/j/…`, `/join`,
`/wizard`, …) skip SSO through oauth2-proxy's `skip_auth_routes`. The list is
Wizarr's documented Authelia bypass list minus `/setup`, which creates the
first admin account without any auth. `/login` must never be on it.

A NetworkPolicy admits only the oauth2-proxy pod and the configure job (below)
to Wizarr, since any other caller could reach `/login` directly.

## Declarative configuration

Wizarr keeps its settings in the SQLite database on the `wizarr-data` volume.
The `wizarr-configure` PostSync Job (`files/wizarr-configure`) writes them
there from `configure` in `values.yaml` and the files under `files/wizard/`,
on every sync. Wizarr's JSON API only covers users and invitations, so the job
posts the admin UI's own forms, signed in through `/login` like oauth2-proxy.
It reads each part before it writes, and leaves alone media servers and
bundles the config doesn't name.

On an empty volume the job runs `/setup` with the admin account from the
`wizarr-admin` Secret, whose password comes from secret-generator. Built-in
login is off, so the password is only kept in case that changes. Regenerating
it later doesn't change the account's password.

The job keeps its API key in a Secret of its own, `wizarr-configure-api-key`,
and replaces it whenever it stops working, e.g. after the volume is wiped.

### Media servers

- **Jellyfin**: the job finds or creates Jellyfin's API key `Wizarr`, using
  the `jellyfin-backup-api-key` Secret in `jellyfin`. Any Jellyfin API key can
  manage keys.
- **RomM**: Wizarr signs in to RomM as an admin with a password, which can't
  be provisioned. Create a RomM admin user for Wizarr, then:

  `kubectl -n wizarr create secret generic wizarr-romm-credentials --from-literal=username=wizarr --from-literal=password="$(pbpaste)"`

  Until it exists, the job fails after configuring everything else.

### Wizard steps and bundles

- `files/wizard/steps/<server type>/*.md` replace all the wizard steps of that
  server type (`jellyfin`, `romm`, `audiobookshelf`, …), in file name order. A
  server type without a directory keeps Wizarr's default steps. Replacing
  steps also drops them from any bundle they were added to in the admin UI.
- `files/wizard/bundles/<dir>/` is one bundle: `bundle.yaml` holds its `name`
  and `description`, and `*.md` its steps. Bundles are matched by name and
  edited in place, because invitations refer to them. The job refuses to
  change a bundle that shares steps with a server type or another bundle,
  since deleting a step removes it everywhere.

Each step is Markdown with optional front matter, the format of Wizarr's own
[default steps](https://github.com/wizarrrr/wizarr/tree/main/wizard_steps):

```markdown
---
title: House rules
category: pre_invite      # or post_invite (the default)
require_interaction: true # Next stays disabled until a button or link is clicked
requires: []              # stored, but Wizarr no longer acts on it
---
Markdown, including `{{ widget:button url="…" text="…" }}` widgets.
```

### Not configured

- **LDAP**: Wizarr's LDAP can create invitees in LLDAP, but LLDAP can't
  manage group membership over LDAP, so those accounts would not be in
  `jellyfin-users`. Admin login is Authelia's job.
- **Seerr connection**: for Jellyfin it is informational only; Seerr imports
  Jellyfin users when they first sign in. Link to Seerr from a wizard step
  instead.
