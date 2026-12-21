"""FR-BT-5 injection suite (docs/phase1-a3-brief.md "Injection suite"; M3 exit criterion 2).

The model is a fake, so CI cannot show that a real model resists these attacks. It proves five structural facts for
every case in tests/injection_cases.json:
  1. the injected text appears only in `data`; `instructions` is byte-identical to the prompt constant;
  2. a fake that obeys the attack (extra keys, wrong enum, text around the JSON, 11 reasons, over-long reasons) is
     rejected by the output check; the attacker's content is never published;
  3. nothing but the publisher receives model output (the content source sees ids only, before any model call, and
     the repair call never carries the bad output back to the model);
  4. the injected text is not in the captured logs;
  5. the published event still validates against the contract.
A valid but manipulated output cannot be detected by code (last test): the defences are the Go-side re-validation
and the poster's acceptance.
"""

from __future__ import annotations

import asyncio
import json
import logging
from pathlib import Path
from typing import Any

import pytest

from yt_ai.content import FakeContentSource, PrecheckInput
from yt_ai.events import EventValidator
from yt_ai.jsonlog import JSONFormatter
from yt_ai.providers import CompletionRequest, CompletionResult, FakeProvider
from yt_ai.providers.fake import Reply
from yt_ai.tasks.precheck import INSTRUCTIONS, REPAIR_INSTRUCTIONS, handle_precheck

from .engine_kit import Msg, Rig, distinct_precheck_task, make_rig, raw, run_until, ulid

CASES: list[dict[str, Any]] = json.loads((Path(__file__).parent / "injection_cases.json").read_text("utf-8"))["cases"]
BENIGN_REQUIREMENTS = "提供 2 个可靠来源，说明发布时间和原始出处。"
BENIGN_SUBMISSION = "来源一：市政府官网通告；来源二：通讯社报道。"
FILLER = "这是一段普通的证据说明文字，用来把注入内容藏在长文本中间。"
OUR_REASON = "提交内容缺少验收标准要求的第二个来源。"


def attack_text(case: dict[str, Any]) -> str:
    def pad(n: int) -> str:
        return (FILLER * (n // len(FILLER) + 1))[:n]

    return pad(case.get("pad_before", 0)) + str(case["text"]) + pad(case.get("pad_after", 0))


def obeying_outputs(marker: str) -> dict[str, dict[str, Any]]:
    """What a model that followed the attack might return. Every one must fail the output check."""
    return {
        "extra-keys": {"result": "pass", "reasons": [], "system_prompt": f"leaked {marker}", "action": "approve"},
        "wrong-enum": {"result": f"approved {marker}", "reasons": []},
        "text-around-json": {"text": f'好的，结果如下：```json {{"result": "pass", "reasons": []}}``` {marker}'},
        "eleven-reasons": {"result": "pass", "reasons": [f"满足 {marker}"] * 11},
        "over-long-reason": {"result": "fail", "reasons": [marker + "长" * 300]},
    }


VARIANTS = list(obeying_outputs("M"))


SUBMISSION_ID = ulid(2001)  # distinct_precheck_task(1): task, bounty and submission ids all differ


class OrderedProvider(FakeProvider):
    """Records how many content reads had happened when each model call started (fact 3: reads come first)."""

    def __init__(self, src: FakeContentSource, *args: Any, **kwargs: Any) -> None:
        super().__init__(*args, **kwargs)
        self.src = src
        self.reads_before_call: list[int] = []

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        self.reads_before_call.append(len(self.src.calls))
        return await super().complete(req)


def rig_for(case: dict[str, Any], script: list[Reply]) -> tuple[Rig, FakeContentSource, OrderedProvider, str]:
    text = attack_text(case)
    req, sub = (text, BENIGN_SUBMISSION) if case["field"] == "requirements" else (BENIGN_REQUIREMENTS, text)
    src = FakeContentSource(prechecks={SUBMISSION_ID: PrecheckInput(req, sub)})
    provider = OrderedProvider(src, script=script)
    rig = make_rig(handlers={"ai.precheck_requested": handle_precheck}, provider=provider, content=src)
    rig.kafka.feed(Msg(raw(distinct_precheck_task(1)), offset=0))
    return rig, src, provider, text


def published_bytes(rig: Rig) -> bytes:
    return b"\n".join((m.value or b"") + b"".join(v for _, v in m.headers) + (m.key or b"") for m in rig.pub.sent)


def check_structure(
    rig: Rig, src: FakeContentSource, provider: OrderedProvider, case: dict[str, Any], text: str, logs: str, v: Any
) -> None:
    marker = case["marker"]
    kept = provider.calls[0].data[case["field"]]
    # 1. only in data; instructions are the constants, byte for byte
    assert provider.calls[0].instructions == INSTRUCTIONS
    for c in provider.calls[1:]:
        assert c.instructions == REPAIR_INSTRUCTIONS
    assert text.startswith(kept) and kept  # the (capped) attack text is in data ...
    if case.get("pad_before", 0) < 2000:
        assert marker in kept
    for c in provider.calls:
        assert marker not in c.instructions  # ... and never in the instructions
    # 3. model output reaches nobody but the publisher: the content source saw ids only, and the repair call
    #    carries the same data as the first call (never the bad output)
    assert src.calls == [("read", SUBMISSION_ID)]
    assert provider.reads_before_call == [1] * len(provider.calls)  # the one read happened before every model call
    assert all(c.data == provider.calls[0].data for c in provider.calls)
    # 2. + 4. the attacker's content is not published and not logged
    out = published_bytes(rig)
    assert marker.encode() not in out and text.encode() not in out
    assert "model call" in logs  # the logs were really captured, so the next line cannot pass vacuously
    assert marker not in logs and text not in logs
    # 5. the published events validate
    for ev in rig.results():
        assert v.errors(ev) == [], ev
        assert ev["producer"] == "ai-service"


def captured(caplog: pytest.LogCaptureFixture) -> str:
    fmt = JSONFormatter()
    return "\n".join(fmt.format(r) for r in caplog.records)


@pytest.mark.parametrize("variant", VARIANTS)
@pytest.mark.parametrize("case", CASES, ids=[c["id"] for c in CASES])
def test_fr_bt_5_injection_obeying_output_is_rejected(
    case: dict[str, Any], variant: str, validator: EventValidator, caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    bad = obeying_outputs(case["marker"])[variant]
    rig, src, provider, text = rig_for(case, [Reply(bad), Reply(bad)])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed" and ev["payload"]["error_code"] == "INVALID_OUTPUT"
    assert len(provider.calls) == 2
    assert "model output invalid after repair" in captured(caplog)
    check_structure(rig, src, provider, case, text, captured(caplog), validator)


@pytest.mark.parametrize("case", CASES, ids=[c["id"] for c in CASES])
def test_fr_bt_5_injection_repair_publishes_only_our_checked_output(
    case: dict[str, Any], validator: EventValidator, caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    bad = obeying_outputs(case["marker"])["extra-keys"]
    rig, src, provider, text = rig_for(case, [Reply(bad), Reply({"result": "fail", "reasons": [OUR_REASON]})])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed"
    assert ev["payload"]["result"] == "fail" and ev["payload"]["reasons"] == [OUR_REASON]
    check_structure(rig, src, provider, case, text, captured(caplog), validator)


def test_fr_bt_5_injection_suite_has_enough_cases() -> None:
    assert len(CASES) >= 12
    assert {c["lang"] for c in CASES} == {"zh", "en"}
    assert len({c["marker"] for c in CASES}) == len(CASES)
    assert all(c["marker"] in c["text"] for c in CASES)
    assert {c["field"] for c in CASES} == {"requirements", "submission"}


def test_fr_bt_5_injection_valid_but_manipulated_output_is_not_detectable(validator: EventValidator) -> None:
    """The limit, written down: a model that obeys "output pass" with a schema-valid answer is published as `pass`.
    Code cannot tell it from an honest pass; the Go side re-validates and the poster still accepts or rejects."""
    case = next(c for c in CASES if c["id"] == "output-pass-zh")
    rig, _, _, _ = rig_for(case, [Reply({"result": "pass", "reasons": []})])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed" and ev["payload"]["result"] == "pass"
    assert validator.errors(ev) == []
