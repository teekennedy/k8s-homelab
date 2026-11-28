"""The handful of Kubernetes API calls this server makes, over plain HTTP.

The official client is synchronous and pulls in a large dependency tree for
four verbs on three resource types; this keeps the event loop unblocked.
"""

import asyncio
import logging
from pathlib import Path
from typing import Any

import httpx

log = logging.getLogger(__name__)

SA_DIR = Path("/var/run/secrets/kubernetes.io/serviceaccount")


# A 429 means the request was not carried out, so any verb is safe to repeat.
# The API server answers with one while it (re)initializes its storage.
MAX_ATTEMPTS = 8
MAX_RETRY_SECONDS = 2.0


def _retry_after(r: httpx.Response) -> float:
    try:
        seconds = float(r.headers.get("Retry-After", 1))
    except ValueError:
        seconds = 1.0
    return min(max(seconds, 0.0), MAX_RETRY_SECONDS)


class KubeError(Exception):
    def __init__(self, status: int, body: str):
        super().__init__(f"Kubernetes API {status}: {body[:500]}")
        self.status = status


class Resource:
    """An API path prefix for one resource type in one namespace."""

    def __init__(self, group: str, version: str, plural: str, namespace: str):
        base = f"/apis/{group}/{version}" if group else f"/api/{version}"
        self.path = f"{base}/namespaces/{namespace}/{plural}"


class Kube:
    def __init__(self, client: httpx.AsyncClient):
        self._client = client

    @classmethod
    def in_cluster(cls) -> "Kube":
        token = (SA_DIR / "token").read_text().strip()
        client = httpx.AsyncClient(
            base_url="https://kubernetes.default.svc",
            verify=str(SA_DIR / "ca.crt"),
            headers={"Authorization": f"Bearer {token}"},
            timeout=30,
        )
        return cls(client)

    async def _call(self, method: str, url: str, **kw: Any) -> dict[str, Any]:
        for attempt in range(1, MAX_ATTEMPTS + 1):
            r = await self._client.request(method, url, **kw)
            if r.status_code != 429 or attempt == MAX_ATTEMPTS:
                break
            delay = _retry_after(r)
            log.warning("%s %s -> 429; retrying in %gs", method, url, delay)
            await asyncio.sleep(delay)
        if r.status_code >= 400:
            raise KubeError(r.status_code, r.text)
        return r.json()

    async def list(self, res: Resource, label_selector: str) -> list[dict[str, Any]]:
        body = await self._call(
            "GET", res.path, params={"labelSelector": label_selector}
        )
        return body.get("items", [])

    async def create(self, res: Resource, obj: dict[str, Any]) -> dict[str, Any]:
        return await self._call("POST", res.path, json=obj)

    async def patch(
        self, res: Resource, name: str, patch: dict[str, Any]
    ) -> dict[str, Any]:
        return await self._call(
            "PATCH",
            f"{res.path}/{name}",
            json=patch,
            headers={"Content-Type": "application/merge-patch+json"},
        )

    async def delete(self, res: Resource, name: str) -> bool:
        """Delete, letting the garbage collector reap dependents (pod, PVC,
        config Secret); False if it was already gone."""
        try:
            await self._call(
                "DELETE",
                f"{res.path}/{name}",
                json={"propagationPolicy": "Background"},
            )
            return True
        except KubeError as e:
            if e.status == 404:
                return False
            raise

    async def close(self) -> None:
        await self._client.aclose()
