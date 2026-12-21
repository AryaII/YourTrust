from __future__ import annotations

from fastapi.testclient import TestClient

from yt_ai.config import Settings
from yt_ai.main import create_app
from yt_ai.providers import AnthropicProvider

from .conftest import SCHEMAS, TOKEN

JUDGE_BODY = {"title": "t", "candidates": [{"id": "01HZ8K3M5Q7R9T1V3X5Z7B9D2F", "title": "c"}]}


def test_healthz(client: TestClient) -> None:
    r = client.get("/healthz")
    assert r.status_code == 200
    assert r.json() == {"ok": True}


def test_readyz_with_fake_provider_and_consumer_disabled(client: TestClient) -> None:
    r = client.get("/readyz")
    assert r.status_code == 200
    assert r.json()["ok"] is True


def test_readyz_unready_when_provider_unconfigured() -> None:
    s = Settings(internal_token=TOKEN, consumer_enabled=False, schema_dir=SCHEMAS, provider="anthropic")
    c = TestClient(create_app(s, provider=AnthropicProvider(model="", api_key="")))
    r = c.get("/readyz")
    assert r.status_code == 503
    assert r.json()["checks"]["provider"] is False


def test_internal_token_missing_is_401(client: TestClient) -> None:
    assert client.post("/v1/judge-same-claim", json=JUDGE_BODY).status_code == 401


def test_internal_token_wrong_is_401(client: TestClient) -> None:
    r = client.post("/v1/judge-same-claim", json=JUDGE_BODY, headers={"X-Internal-Token": "nope"})
    assert r.status_code == 401


def test_internal_token_unset_fails_closed() -> None:
    c = TestClient(create_app(Settings(internal_token="", consumer_enabled=False, schema_dir=SCHEMAS)))
    r = c.post("/v1/judge-same-claim", json=JUDGE_BODY, headers={"X-Internal-Token": ""})
    assert r.status_code == 401


def test_judge_stub_answers_model_unavailable(client: TestClient) -> None:
    r = client.post("/v1/judge-same-claim", json=JUDGE_BODY, headers={"X-Internal-Token": TOKEN})
    assert r.status_code == 503
    assert r.json() == {"code": "MODEL_UNAVAILABLE"}


def test_judge_validates_body(client: TestClient) -> None:
    bad = {"title": "t", "candidates": []}
    r = client.post("/v1/judge-same-claim", json=bad, headers={"X-Internal-Token": TOKEN})
    assert r.status_code == 422


def test_fr_bt_5_app_wires_engine_without_fake_content(client: TestClient) -> None:
    """No real content client exists yet (CI-D-001): the app must not feed fake text into real tasks."""
    from yt_ai.content import UnconfiguredContentSource
    from yt_ai.engine import TaskEngine
    from yt_ai.publisher import KafkaPublisher

    engine = client.app.state.engine  # type: ignore[attr-defined]
    assert isinstance(engine, TaskEngine)
    assert isinstance(engine._content, UnconfiguredContentSource)
    assert isinstance(engine._publisher, KafkaPublisher)
    assert engine._handlers == {}  # PR 2 and PR 3 register the pre-check and summary handlers
