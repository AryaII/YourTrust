from __future__ import annotations

import asyncio

import pytest

from yt_ai.config import Settings, load
from yt_ai.judge import output_check
from yt_ai.providers import (
    FAKE_ANSWERS,
    AnthropicProvider,
    CompletionRequest,
    FakeProvider,
    ProviderError,
    QwenProvider,
    from_settings,
)
from yt_ai.tasks import precheck, summary

REQ = CompletionRequest(task="summary", instructions="organise the evidence", data={"evidence": ["a", "b"]})


def test_fake_is_deterministic() -> None:
    a = asyncio.run(FakeProvider().complete(REQ))
    b = asyncio.run(FakeProvider().complete(REQ))
    assert a.output == b.output
    assert a.output["task"] == "summary"
    assert a.tokens_in > 0 and a.tokens_out > 0


def test_fake_canned_output_and_call_log() -> None:
    p = FakeProvider(canned={"summary": {"points": []}})
    r = asyncio.run(p.complete(REQ))
    assert r.output == {"points": []}
    assert p.calls == [REQ]


def test_fake_output_depends_on_data_not_only_instructions() -> None:
    other = CompletionRequest(task="summary", instructions=REQ.instructions, data={"evidence": ["c"]})
    assert asyncio.run(FakeProvider().complete(REQ)).output != asyncio.run(FakeProvider().complete(other)).output


@pytest.mark.parametrize("p", [QwenProvider("m", "k", "u"), AnthropicProvider("m", "k")])
def test_stubs_never_call_the_network(p: QwenProvider | AnthropicProvider) -> None:
    with pytest.raises(ProviderError):
        asyncio.run(p.complete(REQ))


def test_from_settings_picks_by_config() -> None:
    assert isinstance(from_settings(Settings()), FakeProvider)
    assert isinstance(from_settings(Settings(provider="qwen")), QwenProvider)
    assert isinstance(from_settings(Settings(provider="anthropic")), AnthropicProvider)


def test_load_rejects_bad_values() -> None:
    with pytest.raises(ValueError):
        load({"YT_AI_PROVIDER": "openai"})
    with pytest.raises(ValueError):
        load({"YT_NS": "Bad-NS"})
    s = load({"YT_NS": "a1", "YT_KAFKA_BROKERS": "k1:9092, k2:9092", "YT_AI_CONSUMER_ENABLED": "false"})
    assert s.kafka_brokers == ["k1:9092", "k2:9092"]
    assert s.consumer_enabled is False


def test_secrets_not_in_repr() -> None:
    s = Settings(internal_token="tok-123", anthropic_api_key="key-456")
    assert "tok-123" not in repr(s) and "key-456" not in repr(s)


def test_load_reads_yt_env_fail_closed() -> None:
    assert load({}).deploy_env == "prod"
    assert load({"YT_ENV": "dev"}).deploy_env == "dev"


@pytest.mark.parametrize("task", sorted(FAKE_ANSWERS))
def test_fake_answers_pass_their_check_on_the_first_call(task: str) -> None:
    """The app's instance records no calls, so prove here that each canned answer needs no repair call."""
    checks = {"precheck": precheck.CHECK, "summary": summary.CHECK, "judge_same_claim": output_check(1)}
    assert checks.keys() == FAKE_ANSWERS.keys()
    assert checks[task].problems(FAKE_ANSWERS[task]) == []


def test_fake_can_skip_recording_calls() -> None:
    p = FakeProvider(record_calls=False)
    asyncio.run(p.complete(REQ))
    assert p.calls == []
