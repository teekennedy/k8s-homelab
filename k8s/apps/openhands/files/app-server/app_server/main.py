"""Entry point: the API on one port, the sandbox webhook receiver on another,
metrics on a third, and Alertmanager's webhook on a fourth."""

import asyncio
import contextlib
import logging
import os
import re

import httpx
import uvicorn
from fastapi import APIRouter, FastAPI

from . import (
    alerts,
    metrics,
    proxy,
    routes_account,
    routes_conversations,
    routes_llm_profiles,
    routes_runtime,
    routes_sandboxes,
    routes_settings,
    webhooks,
)
from .automations import Automations
from .conversations import ConversationService
from .db import Database
from .forge import Forge
from .kube import Kube
from .sandboxes import Limits, SandboxManager, load_specs
from .settings import Settings
from .secrets_store import SecretsStore
from .settings_store import SettingsStore

log = logging.getLogger("app_server")

# URLs that carry a credential. Both uvicorn and httpx log request URLs, and
# httpx puts them in its errors:
# - browsers authenticate the runtime WebSocket with ?session_api_key=
# - a Discord webhook's token is the last part of its path
_SECRET_IN_URL = re.compile(r"(session_api_key=|/webhooks/\d+/)[^&\s\"']+")


class RedactingFormatter(logging.Formatter):
    """Redacts the finished text, so tracebacks are covered too."""

    def format(self, record: logging.LogRecord) -> str:
        return _SECRET_IN_URL.sub(r"\1<redacted>", super().format(record))


class State:
    """Everything the routes share, attached to both apps' `state`."""

    def __init__(self, settings: Settings, kube: Kube, db: Database):
        self.settings = settings
        self.kube = kube
        self.db = db
        self.sandboxes = SandboxManager(
            db=db,
            kube=kube,
            namespace=settings.namespace,
            specs=load_specs(settings.specs_dir),
            webhook_url=settings.webhook_url,
            agent_server_port=settings.agent_server_port,
            limits=Limits(
                max_running=settings.max_running_sandboxes,
                idle_suspend=settings.idle_suspend_seconds,
                suspended_delete=settings.suspended_delete_seconds,
                service_orphan=settings.service_orphan_seconds,
                service_max=settings.service_max_seconds,
            ),
        )
        # Streams can stay open for a whole agent turn.
        self.http = httpx.AsyncClient(timeout=httpx.Timeout(30, read=None))
        self.settings_store = SettingsStore(db, settings.settings_seed_file)
        self.settings_store.ensure_declared_profiles()
        # The profile picker is how a conversation chooses a spec, so every
        # spec but the default needs a profile named after it.
        self.settings_store.ensure_profiles(
            [s for s in self.sandboxes.specs if s != settings.default_spec]
        )
        self.settings_store.apply_declared_models()
        self.secrets_store = SecretsStore(db, settings.secrets_key)
        self.forge = Forge(self.http, settings.forge_url, settings.forge_token)
        self.conversations = ConversationService(
            db=db,
            sandboxes=self.sandboxes,
            settings=self.settings_store,
            secrets=self.secrets_store,
            forge=self.forge,
            http=self.http,
            public_url=settings.public_url,
            default_spec=settings.default_spec,
            start_timeout=settings.start_timeout,
            max_events=settings.max_events,
            usage_limit_wait=settings.usage_limit_wait_seconds,
        )
        self.automations = Automations(self.http, settings)
        self.alerts = alerts.AlertIntake(db, self.http, settings)
        # Where sandbox webhooks land.
        self.event_sink = self.conversations

    def attach(self, app: FastAPI) -> FastAPI:
        for k, v in vars(self).items():
            setattr(app.state, k, v)
        return app


def build_api(state: State) -> FastAPI:
    app = FastAPI(title="openhands-app-server", docs_url=None, redoc_url=None)
    app.include_router(routes_sandboxes.router)
    app.include_router(routes_conversations.router)
    app.include_router(routes_runtime.router)
    app.include_router(routes_settings.router)
    app.include_router(routes_llm_profiles.router, prefix="/api/v1/settings/profiles")
    app.include_router(
        routes_llm_profiles.router, prefix="/api/organizations/{org_id}/profiles"
    )
    app.include_router(routes_account.router)
    app.include_router(proxy.router)

    @app.get("/healthz", include_in_schema=False)
    async def healthz() -> dict[str, bool]:
        return {"ok": True}

    return state.attach(app)


def _internal(state: State, router: APIRouter) -> FastAPI:
    """An app for one of the ports only another component calls: no docs."""
    app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)
    app.include_router(router)
    return state.attach(app)


def build_webhooks(state: State) -> FastAPI:
    return _internal(state, webhooks.router)


def build_alerts(state: State) -> FastAPI:
    return _internal(state, alerts.router)


def build_metrics(state: State) -> FastAPI:
    return _internal(state, metrics.router)


async def reconcile_forever(state: State) -> None:
    while True:
        try:
            await state.sandboxes.reconcile()
            await state.conversations.refresh()
            await state.conversations.resume_due()
            await state.sandboxes.collect(*state.conversations.sandbox_use())
        except Exception:
            log.exception("reconcile failed")
        try:
            await state.automations.sync()
        except Exception as e:
            # The automation service is in another pod and may not be up yet.
            log.warning("automation sync failed: %s", e)
        await asyncio.sleep(state.settings.reconcile_interval)


async def serve() -> None:
    settings = Settings.from_env()
    settings.data_dir.mkdir(parents=True, exist_ok=True)
    state = State(settings, Kube.in_cluster(), Database(settings.data_dir / "app.db"))
    log.info(
        "sandbox specs: %s (default %s)",
        ", ".join(state.sandboxes.specs) or "none",
        settings.default_spec,
    )
    await state.conversations.abandon_unfinished_tasks()
    state.conversations.backfill()
    ports = [
        (build_api(state), settings.http_port, {"proxy_headers": False}),
        (build_webhooks(state), settings.webhook_port, {}),
        (build_alerts(state), settings.alerts_port, {}),
        (build_metrics(state), settings.metrics_port, {"access_log": False}),
    ]
    servers = [
        uvicorn.Server(
            uvicorn.Config(app, host="0.0.0.0", port=port, log_config=None, **kw)
        )
        for app, port, kw in ports
        # 0: not served.
        if port
    ]
    reconciler = asyncio.create_task(reconcile_forever(state))
    try:
        # Only one of them receives the signal; whichever stops first takes
        # the others down with it.
        tasks = [asyncio.create_task(s.serve()) for s in servers]
        await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
        for s in servers:
            s.should_exit = True
        await asyncio.gather(*tasks, return_exceptions=True)
    finally:
        reconciler.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await reconciler
        await state.http.aclose()
        await state.kube.close()
        state.db.close()


def main() -> None:
    # On the handler, so it covers every logger that propagates to root.
    handler = logging.StreamHandler()
    handler.setFormatter(
        RedactingFormatter("%(asctime)s %(levelname)s %(name)s %(message)s")
    )
    logging.basicConfig(
        level=os.environ.get("LOG_LEVEL", "INFO").upper(), handlers=[handler]
    )
    asyncio.run(serve())


if __name__ == "__main__":
    main()
