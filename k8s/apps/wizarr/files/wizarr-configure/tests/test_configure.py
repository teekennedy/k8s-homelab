import copy

import pytest

import configure
from conftest import FakeKube

NS = "wizarr"
ADMIN_SECRET = (NS, "wizarr-admin")
API_KEY_SECRET = (NS, "wizarr-configure-api-key")
JELLYFIN_URL = "http://jellyfin:8096"
ROMM_URL = "http://romm:8080"

CONFIG = {
    "namespace": NS,
    "admin": {"username": "wizarr-admin", "secretName": "wizarr-admin"},
    "apiKeyName": "wizarr-configure",
    "apiKeySecretName": "wizarr-configure-api-key",
    "general": {
        "displayName": "msng.to",
        "joinPagePosters": "Jellyfin",
        "protectWizardAccess": True,
        "expiryAction": "delete",
    },
    "activityTracking": False,
    "mediaServers": [
        {
            "name": "Jellyfin",
            "type": "jellyfin",
            "url": JELLYFIN_URL,
            "externalUrl": "https://jellyfin.msng.to",
            "hideUsersFromLogin": True,
            "jellyfinApiKey": {
                "appName": "Wizarr",
                "bootstrapSecret": {
                    "namespace": "jellyfin",
                    "name": "jellyfin-backup-api-key",
                    "key": "JELLYFIN_API_KEY",
                },
            },
        },
        {
            "name": "RomM",
            "type": "romm",
            "url": ROMM_URL,
            "credentialsSecret": "wizarr-romm-credentials",
        },
    ],
    "wizard": {
        "steps": {
            "jellyfin": [
                {"file": "01.md", "title": "Welcome", "markdown": "# Hi\n"},
                {
                    "file": "00.md",
                    "title": "Rules",
                    "category": "pre_invite",
                    "markdown": "Be nice",
                    "require_interaction": True,
                },
                {"file": "02.md", "title": "Apps", "markdown": "Get the app"},
            ]
        },
        "bundles": [
            {
                "name": "Family",
                "description": "For family",
                "steps": [
                    {"title": "Hello", "markdown": "{{ _('Hello there') }}"},
                    {"title": None, "markdown": "Read this", "category": "pre_invite"},
                ],
            }
        ],
    },
}


@pytest.fixture
def kube():
    return FakeKube(
        {
            ("jellyfin", "jellyfin-backup-api-key"): {"JELLYFIN_API_KEY": "admin-key"},
            ADMIN_SECRET: {"username": "wizarr-admin", "password": "Admin-password-1"},
            (NS, "wizarr-romm-credentials"): {"username": "wizarr", "password": "pw"},
        }
    )


def mint(url, admin_key, app_name):
    assert (url, admin_key, app_name) == (JELLYFIN_URL, "admin-key", "Wizarr")
    return "jellyfin-wizarr-key"


def run(wizarr_server, kube, config=CONFIG):
    wizarr_server.reachable_urls = {JELLYFIN_URL, ROMM_URL}
    config = {**copy.deepcopy(config), "wizarrUrl": wizarr_server.url}
    client = configure.Wizarr(configure.Http(config["wizarrUrl"]))

    def credentials(server):
        return configure.server_credentials(server, kube, NS, mint=mint)

    return configure.run(config, client, kube, credentials)


# --- end to end ---------------------------------------------------------------


def test_first_run_sets_up_and_configures_everything(wizarr_server, kube):
    assert run(wizarr_server, kube)

    assert wizarr_server.admin == ("wizarr-admin", "Admin-password-1")
    # secret-generator owns the admin Secret.
    assert kube.writes == [API_KEY_SECRET]
    secret = kube.secrets[API_KEY_SECRET]
    assert configure.Wizarr(configure.Http(wizarr_server.url)).api_key_works(
        secret["api-key"]
    )

    servers = {s["server_name"]: s for s in wizarr_server.servers.values()}
    assert servers["Jellyfin"]["api_key"] == "jellyfin-wizarr-key"
    assert servers["Jellyfin"]["external_url"] == "https://jellyfin.msng.to"
    assert servers["Jellyfin"]["hide_users_from_login"] == "true"
    assert "allow_downloads" not in servers["Jellyfin"]
    assert servers["Jellyfin"]["scanned"]
    assert servers["RomM"]["server_username"] == "wizarr"
    assert servers["RomM"]["server_password"] == "pw"

    jellyfin_id = next(
        i for i, s in wizarr_server.servers.items() if s["server_name"] == "Jellyfin"
    )
    assert wizarr_server.settings == {
        "server_name": "msng.to",
        "wizard_acl_enabled": True,
        "expiry_action": "delete",
        "cinema_posters_source": str(jellyfin_id),
    }
    assert wizarr_server.activity_tracking is False

    steps = wizarr_server.steps_of("jellyfin")
    assert [(s["category"], s["position"], s["title"]) for s in steps] == [
        ("post_invite", 0, "Welcome"),
        ("pre_invite", 0, "Rules"),
        ("post_invite", 1, "Apps"),
    ]
    assert steps[0]["markdown"] == "# Hi"

    (bundle,) = wizarr_server.bundles.values()
    assert bundle["name"] == "Family"
    assert bundle["description"] == "For family"
    bundle_steps = [wizarr_server.steps[i] for i in bundle["steps"]]
    assert [(s["title"], s["markdown"], s["category"]) for s in bundle_steps] == [
        ("Hello", "Hello there", "post_invite"),
        (None, "Read this", "pre_invite"),
    ]


def test_second_run_only_resaves_media_servers(wizarr_server, kube):
    assert run(wizarr_server, kube)
    wizarr_server.requests.clear()
    kube.writes.clear()

    assert run(wizarr_server, kube)

    assert kube.writes == []
    assert [path for _, path in wizarr_server.writes()] == [
        f"/settings/servers/{i}/edit" for i in wizarr_server.servers
    ]


def test_run_after_the_volume_is_wiped_reuses_the_password(wizarr_server, kube):
    kube.secrets[API_KEY_SECRET] = {"api-key": "stale"}

    assert run(wizarr_server, kube)

    assert wizarr_server.admin == ("wizarr-admin", "Admin-password-1")
    assert kube.secrets[API_KEY_SECRET]["api-key"] != "stale"


def test_replaced_api_keys_are_deleted(wizarr_server, kube):
    assert run(wizarr_server, kube)
    kube.secrets[API_KEY_SECRET]["api-key"] = "lost"

    assert run(wizarr_server, kube)

    active = [k["name"] for k in wizarr_server.api_keys.values() if k["active"]]
    assert len(active) == 1
    assert active[0].startswith("wizarr-configure-")


def test_changed_settings_are_put_back(wizarr_server, kube):
    assert run(wizarr_server, kube)
    wizarr_server.settings["server_name"] = "changed"
    wizarr_server.settings["wizard_acl_enabled"] = False
    wizarr_server.activity_tracking = True

    assert run(wizarr_server, kube)

    assert wizarr_server.settings["server_name"] == "msng.to"
    assert wizarr_server.settings["wizard_acl_enabled"] is True
    assert wizarr_server.activity_tracking is False


def test_changed_bundle_keeps_its_id(wizarr_server, kube):
    assert run(wizarr_server, kube)
    (bundle_id,) = wizarr_server.bundles
    config = copy.deepcopy(CONFIG)
    config["wizard"]["bundles"][0]["description"] = "Updated"
    config["wizard"]["bundles"][0]["steps"].append({"title": "New", "markdown": "More"})

    assert run(wizarr_server, kube, config)

    assert list(wizarr_server.bundles) == [bundle_id]
    bundle = wizarr_server.bundles[bundle_id]
    assert bundle["description"] == "Updated"
    assert [wizarr_server.steps[i]["title"] for i in bundle["steps"]] == [
        "Hello",
        None,
        "New",
    ]
    # The old steps are gone, not orphaned.
    assert (
        len([s for s in wizarr_server.steps.values() if s["server_type"] == "custom"])
        == 3
    )


def test_bundle_sharing_a_server_types_step_is_refused(wizarr_server, kube):
    assert run(wizarr_server, kube)
    (bundle,) = wizarr_server.bundles.values()
    shared = wizarr_server.add_step(
        server_type="romm", position=0, title="RomM", markdown="Play"
    )
    bundle["steps"].append(shared)
    steps = list(bundle["steps"])

    assert not run(wizarr_server, kube)

    assert bundle["steps"] == steps
    assert shared in wizarr_server.steps


def test_bundle_sharing_another_bundles_step_is_refused(wizarr_server, kube):
    assert run(wizarr_server, kube)
    (bundle,) = wizarr_server.bundles.values()
    shared = wizarr_server.add_step(
        server_type="custom", position=9, title="Shared", markdown="Both"
    )
    bundle["steps"].append(shared)
    wizarr_server.bundles[600] = {
        "name": "Other",
        "description": None,
        "steps": [shared],
    }

    assert not run(wizarr_server, kube)

    assert wizarr_server.bundles[600]["steps"] == [shared]
    assert shared in bundle["steps"]


def test_failed_library_scan_is_retried(wizarr_server, kube):
    wizarr_server.fail_scans = True
    assert not run(wizarr_server, kube)
    wizarr_server.fail_scans = False

    assert run(wizarr_server, kube)

    assert all(s["scanned"] for s in wizarr_server.servers.values())
    assert len(wizarr_server.servers) == 2


def test_failed_api_key_cleanup_is_retried(wizarr_server, kube):
    assert run(wizarr_server, kube)
    kube.secrets[API_KEY_SECRET]["api-key"] = "lost"
    wizarr_server.fail_key_deletes = True
    with pytest.raises(configure.ConfigError, match="deleting API key"):
        run(wizarr_server, kube)
    wizarr_server.fail_key_deletes = False

    assert run(wizarr_server, kube)

    assert len([k for k in wizarr_server.api_keys.values() if k["active"]]) == 1


def test_unlisted_servers_and_bundles_are_left_alone(wizarr_server, kube):
    wizarr_server.reachable_urls = {"http://plex"}
    wizarr_server.admin = ("someone", "pw")
    wizarr_server.servers[500] = {
        "server_name": "Plex",
        "server_type": "plex",
        "server_url": "http://plex",
    }
    wizarr_server.bundles[600] = {"name": "Old", "description": None, "steps": []}

    assert run(wizarr_server, kube)

    assert 500 in wizarr_server.servers
    assert 600 in wizarr_server.bundles
    # An existing admin is never recreated.
    assert wizarr_server.admin == ("someone", "pw")


def test_unreachable_server_fails_the_run_but_not_the_rest(wizarr_server, kube):
    config = copy.deepcopy(CONFIG)
    config["mediaServers"][1]["url"] = "http://unreachable"

    assert not run(wizarr_server, kube, config)

    assert {s["server_name"] for s in wizarr_server.servers.values()} == {"Jellyfin"}
    assert wizarr_server.settings["server_name"] == "msng.to"
    assert wizarr_server.steps_of("jellyfin")


def test_missing_credentials_secret_fails_that_server(wizarr_server, kube):
    del kube.secrets[(NS, "wizarr-romm-credentials")]

    assert not run(wizarr_server, kube)

    assert {s["server_name"] for s in wizarr_server.servers.values()} == {"Jellyfin"}


# --- pieces -------------------------------------------------------------------


def test_form_page_reads_wtforms_markup():
    page = configure.FormPage(
        '<input id="csrf_token" name="csrf_token" type="hidden" value="t&amp;1">'
        '<input checked class="sr-only" id="a" name="a" type="checkbox" value="y">'
        '<input id="b" name="b" type="checkbox" value="y">'
        '<select name="s"><option value="">First</option><option selected value="3">X</option></select>'
        '<select name="d"><option value="delete">D</option><option value="disable">E</option></select>'
        '<textarea name="md">line\n&lt;b&gt;</textarea>'
        '<p class="text-sm text-red-600"><span class="font-medium">Connection failed</span></p>'
        '<p class="text-red-500 text-xs"></p>'
        '<p class="text-red-500 text-xs">Too long</p>'
        '<p class="font-medium text-red-600 mb-1">Delete Only:</p>'
        '<button class="bg-red-600">Clean</button>'
    )

    assert page.fields == {
        "csrf_token": "t&1",
        "a": True,
        "b": False,
        "s": "3",
        "d": "delete",
        "md": "line\n<b>",
    }
    assert page.errors == ["Connection failed", "Too long"]


def test_encode_form_sends_checkboxes_like_a_browser():
    assert configure.encode_form({"a": True, "b": False, "c": "x", "d": None}) == {
        "a": "y",
        "c": "x",
    }


def test_parse_bundles_groups_step_ids_by_bundle():
    page = (
        '<a href="/settings/wizard/bundle/1/edit">'
        '<ul data-bundle="1" data-category="pre_invite"><li data-id="5"></li></ul>'
        '<ul data-bundle="1" data-category="post_invite"><li data-id="4"></li><li data-id="6"></li></ul>'
        '<a href="/settings/wizard/bundle/2/edit"><a href="/settings/wizard/bundle/2/edit">'
        '<ul data-bundle="2"></ul>'
        '<a href="/settings/wizard/bundle/3/edit">'
    )

    assert configure.parse_bundles(page) == {1: [5, 4, 6], 2: [], 3: []}


def test_import_payload_numbers_each_category_from_zero():
    steps = [
        configure.desired_step({"markdown": "a"}),
        configure.desired_step({"markdown": "b", "category": "pre_invite"}),
        configure.desired_step({"markdown": "c"}),
    ]

    payload = configure.import_payload("jellyfin", steps)

    assert [(s["category"], s["position"]) for s in payload] == [
        ("post_invite", 0),
        ("pre_invite", 0),
        ("post_invite", 1),
    ]
    assert all(s["server_type"] == "jellyfin" for s in payload)


def test_desired_step_rejects_unknown_category():
    with pytest.raises(configure.ConfigError, match="x.md: category"):
        configure.desired_step({"file": "x.md", "markdown": "a", "category": "later"})


def test_desired_step_makes_the_title_a_string():
    assert configure.desired_step({"title": 2026, "markdown": "a"})["title"] == "2026"
    assert configure.desired_step({"markdown": "a"})["title"] is None


def test_strip_localization_matches_wizarr():
    md = '{{ _(\'It\\\'s here\') }} and {{ _("two") }} {{ widget:button text=_("x") }}'

    assert (
        configure.strip_localization(md)
        == 'It\'s here and two {{ widget:button text=_("x") }}'
    )


def test_general_fields_maps_poster_server_name_to_id():
    servers = [{"id": 7, "name": "Jellyfin"}]
    general = {"displayName": "x", "joinPagePosters": "Jellyfin"}

    assert configure.general_fields(general, servers)["cinema_posters_source"] == "7"
    assert (
        configure.general_fields({**general, "joinPagePosters": "invite"}, servers)[
            "cinema_posters_source"
        ]
        == "invite"
    )
    with pytest.raises(configure.ConfigError, match="Plex"):
        configure.general_fields({**general, "joinPagePosters": "Plex"}, servers)


def test_admin_password_waits_for_secret_generator(kube):
    kube.secrets[ADMIN_SECRET] = {"username": "wizarr-admin"}
    sleeps = []

    def sleep(seconds):
        sleeps.append(seconds)
        kube.secrets[ADMIN_SECRET]["password"] = "Generated-1"

    assert configure.admin_password(kube, *ADMIN_SECRET, sleep=sleep) == "Generated-1"
    assert len(sleeps) == 1


def test_admin_password_gives_up(kube):
    del kube.secrets[ADMIN_SECRET]

    with pytest.raises(configure.ConfigError, match="no password"):
        configure.admin_password(kube, *ADMIN_SECRET, timeout=-1)


def test_server_credentials_prefers_an_api_key(kube):
    kube.secrets[(NS, "creds")] = {"api-key": "k", "username": "u", "password": "p"}

    assert configure.server_credentials(
        {"name": "x", "credentialsSecret": "creds"}, kube, NS
    ) == {"api_key": "k"}


def test_jellyfin_api_key_creates_the_key_once():
    import json
    import threading
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

    keys = []
    seen = []

    class Jellyfin(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            seen.append((self.command, self.path, self.headers["Authorization"]))
            body = json.dumps({"Items": keys}).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_POST(self):
            seen.append((self.command, self.path, self.headers["Authorization"]))
            keys.append(
                {"AppName": "Wizarr", "AccessToken": "minted", "DateCreated": "2026"}
            )
            keys.append(
                {"AppName": "Other", "AccessToken": "other", "DateCreated": "2027"}
            )
            self.send_response(204)
            self.end_headers()

    server = ThreadingHTTPServer(("127.0.0.1", 0), Jellyfin)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    url = f"http://127.0.0.1:{server.server_port}"
    try:
        assert configure.jellyfin_api_key(url, "admin", "Wizarr") == "minted"
        assert configure.jellyfin_api_key(url, "admin", "Wizarr") == "minted"
    finally:
        server.shutdown()
        server.server_close()

    assert [(m, p) for m, p, _ in seen] == [
        ("GET", "/Auth/Keys"),
        ("POST", "/Auth/Keys?app=Wizarr"),
        ("GET", "/Auth/Keys"),
        ("GET", "/Auth/Keys"),
    ]
    assert all(auth == 'MediaBrowser Token="admin"' for _, _, auth in seen)
