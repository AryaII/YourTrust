"""FR-BT-5 part 1: task-engine settings and the scripted fake provider."""

from __future__ import annotations

import asyncio

import pytest

from yt_ai.config import Settings, load
from yt_ai.providers import CompletionRequest, FakeProvider, ProviderError
from yt_ai.providers.fake import Fail, Reply, Wait

REQ = CompletionRequest(task="precheck", instructions="i", data={"x": 1})


def test_fr_bt_5_engine_settings_defaults() -> None:
    s = load({})
    assert (s.workers, s.retry_delays_s, s.call_timeout_s) == (4, [1.0, 5.0, 30.0], 8.0)
    assert (s.precheck_max_output_tokens, s.summary_max_output_tokens) == (512, 512)
    assert (s.item_max_chars, s.input_max_chars) == (2000, 12000)
    assert (s.daily_budget_precheck, s.daily_budget_summary) == (500_000, 500_000)


def test_fr_bt_5_engine_settings_from_env() -> None:
    s = load(
        {
            "YT_AI_WORKERS": "2",
            "YT_AI_RETRY_DELAYS_S": "0.5, 2",
            "YT_AI_CALL_TIMEOUT_S": "3",
            "YT_AI_PRECHECK_MAX_OUTPUT_TOKENS": "256",
            "YT_AI_SUMMARY_MAX_OUTPUT_TOKENS": "300",
            "YT_AI_ITEM_MAX_CHARS": "100",
            "YT_AI_INPUT_MAX_CHARS": "500",
            "YT_AI_DAILY_BUDGET_PRECHECK": "0",
            "YT_AI_DAILY_BUDGET_SUMMARY": "7",
        }
    )
    assert (s.workers, s.retry_delays_s, s.call_timeout_s) == (2, [0.5, 2.0], 3.0)
    assert (s.precheck_max_output_tokens, s.summary_max_output_tokens) == (256, 300)
    assert (s.item_max_chars, s.input_max_chars, s.daily_budget_precheck, s.daily_budget_summary) == (100, 500, 0, 7)


@pytest.mark.parametrize(
    "env",
    [
        {"YT_AI_WORKERS": "0"},
        {"YT_AI_WORKERS": "four"},
        {"YT_AI_RETRY_DELAYS_S": "1,x"},
        {"YT_AI_RETRY_DELAYS_S": "-1"},
        {"YT_AI_RETRY_DELAYS_S": ","},
        {"YT_AI_CALL_TIMEOUT_S": "0"},
        {"YT_AI_PRECHECK_MAX_OUTPUT_TOKENS": "0"},
        {"YT_AI_DAILY_BUDGET_SUMMARY": "-5"},
        {"YT_AI_ITEM_MAX_CHARS": "5000", "YT_AI_INPUT_MAX_CHARS": "4000"},
    ],
)
def test_fr_bt_5_engine_settings_rejected_at_startup(env: dict[str, str]) -> None:
    with pytest.raises(ValueError):
        load(env)


def test_fr_bt_5_fake_script_steps_in_order() -> None:
    p = FakeProvider(
        script=[Reply({}, tokens_in=1, tokens_out=2, model="m2"), Fail(), Reply({"extra": [1], "result": 3})]
    )

    async def go() -> None:
        r = await p.complete(REQ)
        assert (r.output, r.tokens_in, r.tokens_out, r.model) == ({}, 1, 2, "m2")
        with pytest.raises(ProviderError):
            await p.complete(REQ)
        assert (await p.complete(REQ)).output == {"extra": [1], "result": 3}  # any dict, wrong types, extra keys
        assert (await p.complete(REQ)).output["task"] == "precheck"  # script used up: digest fallback

    asyncio.run(go())
    assert len(p.calls) == 4


def test_fr_bt_5_fake_wait_step_blocks_until_released() -> None:
    gate = asyncio.Event()
    p = FakeProvider(model="fake-x")
    p.push(Wait(gate, Reply({"ok": True})))

    async def go() -> None:
        t = asyncio.create_task(p.complete(REQ))
        await asyncio.sleep(0.01)
        assert not t.done()
        gate.set()
        assert (await t).output == {"ok": True} and (await t).model == "fake-x"

    asyncio.run(go())


def test_fr_bt_5_fake_keeps_old_constructor() -> None:
    p = FakeProvider(canned=None, model="m")
    assert asyncio.run(p.complete(REQ)).model == "m"
    assert Settings().workers == 4
