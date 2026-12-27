from __future__ import annotations

import pytest
from fastapi.testclient import TestClient

from yt_ai.config import Settings
from yt_ai.main import create_app
from yt_ai.providers import AnthropicProvider, FakeProvider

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


def test_fr_pl_6_app_wires_the_judge_to_the_configured_provider(client: TestClient) -> None:
    from yt_ai.judge import SameClaimJudge

    judge = client.app.state.judge  # type: ignore[attr-defined]
    assert isinstance(judge, SameClaimJudge)
    assert judge._provider is client.app.state.provider  # type: ignore[attr-defined]


def test_judge_validates_body(client: TestClient) -> None:
    bad = {"title": "t", "candidates": []}
    r = client.post("/v1/judge-same-claim", json=bad, headers={"X-Internal-Token": TOKEN})
    assert r.status_code == 422


def test_fr_bt_5_app_wires_engine_to_the_internal_api(client: TestClient) -> None:
    """Token and base URL set (the default base URL is http://server:8080): the real client, never fake text."""
    from yt_ai.content_http import HttpContentSource
    from yt_ai.engine import TaskEngine
    from yt_ai.publisher import KafkaPublisher

    engine = client.app.state.engine  # type: ignore[attr-defined]
    assert isinstance(engine, TaskEngine)
    assert isinstance(engine._content, HttpContentSource)
    assert engine._content._base == "http://server:8080"
    assert isinstance(engine._publisher, KafkaPublisher)
    assert set(engine._handlers) == {"ai.precheck_requested", "ai.summary_requested", "ai.verify_requested"}


@pytest.mark.parametrize("kw", [{"internal_token": ""}, {"content_base_url": ""}], ids=["no-token", "no-base-url"])
def test_fr_bt_5_app_without_token_or_base_url_fails_closed(kw: dict[str, str]) -> None:
    from yt_ai.content import UnconfiguredContentSource

    s = Settings(internal_token=TOKEN, consumer_enabled=False, schema_dir=SCHEMAS).model_copy(update=kw)
    app = create_app(s, provider=FakeProvider())
    assert isinstance(app.state.engine._content, UnconfiguredContentSource)


def test_fr_bt_5_app_closes_its_http_client_on_shutdown(settings: Settings) -> None:
    app = create_app(settings, provider=FakeProvider())
    with TestClient(app):
        http = app.state.content._client
        assert not http.is_closed
    assert http.is_closed
