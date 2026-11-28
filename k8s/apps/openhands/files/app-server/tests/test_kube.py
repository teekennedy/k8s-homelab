import httpx
import pytest

from app_server import kube as kube_module
from app_server.kube import MAX_ATTEMPTS, Kube, KubeError, Resource

PODS = Resource("", "v1", "pods", "openhands")
BUSY = httpx.Response(
    429,
    headers={"Retry-After": "1"},
    json={"message": "storage is (re)initializing", "code": 429},
)


@pytest.fixture
def slept(monkeypatch) -> list[float]:
    delays: list[float] = []

    async def sleep(seconds: float) -> None:
        delays.append(seconds)

    monkeypatch.setattr(kube_module.asyncio, "sleep", sleep)
    return delays


def _kube(responses: list[httpx.Response], seen: list[httpx.Request]) -> Kube:
    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request)
        return responses[min(len(seen), len(responses)) - 1]

    return Kube(
        httpx.AsyncClient(
            base_url="https://kube.example", transport=httpx.MockTransport(handler)
        )
    )


@pytest.mark.anyio
async def test_a_429_is_retried(slept):
    seen: list[httpx.Request] = []
    ok = httpx.Response(200, json={"items": [{"metadata": {"name": "p"}}]})
    kube = _kube([BUSY, BUSY, ok], seen)
    assert await kube.list(PODS, "a=b") == [{"metadata": {"name": "p"}}]
    assert len(seen) == 3 and slept == [1.0, 1.0]


@pytest.mark.anyio
async def test_retries_are_bounded(slept):
    seen: list[httpx.Request] = []
    slow = httpx.Response(429, headers={"Retry-After": "600"}, text="busy")
    with pytest.raises(KubeError) as e:
        await _kube([slow], seen).create(PODS, {})
    assert e.value.status == 429 and len(seen) == MAX_ATTEMPTS
    assert slept == [kube_module.MAX_RETRY_SECONDS] * (MAX_ATTEMPTS - 1)


@pytest.mark.anyio
async def test_other_errors_are_not_retried(slept):
    seen: list[httpx.Request] = []
    with pytest.raises(KubeError):
        await _kube([httpx.Response(500, text="no")], seen).list(PODS, "a=b")
    assert len(seen) == 1 and slept == []
