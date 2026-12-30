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
    MaskingProvider,
    ProviderError,
    QwenProvider,
    fake_summary,
    from_settings,
)
from yt_ai.tasks import precheck, summary, verify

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


@pytest.mark.parametrize("p", [QwenProvider("", "k", "u"), AnthropicProvider("m", "k")])
def test_stubs_never_call_the_network(p: QwenProvider | AnthropicProvider) -> None:
    """The Anthropic stub, and Qwen while it is not configured (here: no model), raise before any network use."""
    with pytest.raises(ProviderError):
        asyncio.run(p.complete(REQ))


def test_from_settings_picks_by_config() -> None:
    for s, want in (
        (Settings(), FakeProvider),
        (Settings(provider="qwen"), QwenProvider),
        (Settings(provider="anthropic"), AnthropicProvider),
    ):
        p = from_settings(s)
        assert isinstance(p, MaskingProvider), "every provider the app builds masks first (CI-O-011 (2))"
        assert isinstance(p.inner, want)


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
    checks = {
        "precheck": precheck.CHECK,
        "summary": summary.CHECK,
        "judge_same_claim": output_check(1),
        "verify": verify.CHECK,
    }
    assert checks.keys() == FAKE_ANSWERS.keys()
    provider = FakeProvider(canned=FAKE_ANSWERS)
    for n in (0, 1, 3, 25):  # the summary answer depends on the shown items; 25 is above the 20-reference cap
        items = [{"id": f"01HZZZZZZZZZZZZZZZZZZZZ{k:03d}", "stance": ("support", "refute")[k % 2]} for k in range(n)]
        req = CompletionRequest(task=task, instructions="", data={"items": items})
        out = asyncio.run(provider.complete(req)).output
        assert checks[task].problems(out) == []


def test_fake_summary_cites_the_shown_items_and_passes_the_reference_check() -> None:
    """CI-C-008 (9): the dev/ci fake cites every shown item (at most 20) so the host stack shows [n] references; the
    code check keeps all of them."""
    ids = [f"01HZZZZZZZZZZZZZZZZZZZZ{k:03d}" for k in range(25)]
    items = [{"id": i, "stance": ("support", "refute")[k % 2], "text": "x"} for k, i in enumerate(ids)]
    out = fake_summary(CompletionRequest(task="summary", instructions="", data={"items": items}))
    assert out["references"] == [{"n": n, "evidence_id": ids[n - 1]} for n in range(1, 21)]
    cleaned = summary.clean_references(out["summary"], out["references"], set(ids))
    assert (cleaned.text, cleaned.references, cleaned.removed) == (out["summary"], out["references"], 0)
    assert len(out["summary"]) <= summary.MAX_MODEL_CHARS


def test_fake_can_skip_recording_calls() -> None:
    p = FakeProvider(record_calls=False)
    asyncio.run(p.complete(REQ))
    assert p.calls == []
