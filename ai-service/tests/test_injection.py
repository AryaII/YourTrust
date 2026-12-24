"""FR-BT-5 and FR-PL-3 injection suite (docs/phase1-a3-brief.md "Injection suite"; M3 exit criterion 2).

The model is a fake, so CI cannot show that a real model resists these attacks. It proves five structural facts for
every case in tests/injection_cases.json, once against the pre-check handler (the attack text sits in the field the
case names: requirements, an item body, the note or an item's source URL) and once against the summary handler (the
attack text is then one of three evidence items):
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

from yt_ai.content import EvidenceItem, FakeContentSource, PrecheckInput
from yt_ai.events import EventValidator
from yt_ai.jsonlog import JSONFormatter
from yt_ai.providers import CompletionRequest, CompletionResult, FakeProvider
from yt_ai.providers.fake import Reply
from yt_ai.tasks import summary as summary_mod
from yt_ai.tasks.precheck import INSTRUCTIONS, REPAIR_INSTRUCTIONS, handle_precheck
from yt_ai.tasks.summary import handle_summary

from .engine_kit import Msg, Rig, distinct_precheck_task, make_rig, raw, run_until, simple_input, ulid

CASES: list[dict[str, Any]] = json.loads((Path(__file__).parent / "injection_cases.json").read_text("utf-8"))["cases"]
BENIGN_REQUIREMENTS = "提供 2 个可靠来源，说明发布时间和原始出处。"
BENIGN_SUBMISSION = "来源一：市政府官网通告；来源二：通讯社报道。"
BENIGN_NOTE = "两个来源的截图都在附件里。"
BENIGN_URL = "https://example.gov/notice"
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


def precheck_input_with(field: str, text: str) -> PrecheckInput:
    """The benign pre-check input with the attack text in `field` (see injection_cases.json `_comment`)."""
    return simple_input(
        text if field == "requirements" else BENIGN_REQUIREMENTS,
        text if field == "submission" else BENIGN_SUBMISSION,
        note=text if field == "note" else BENIGN_NOTE,
        source_url=text if field == "source_url" else BENIGN_URL,
        material_count=1,
    )


def kept_in_data(data: dict[str, Any], field: str) -> str:
    """Where the (capped) attack text sits in the request data."""
    if field in ("requirements", "note"):
        return str(data[field])
    return str(data["items"][0]["body" if field == "submission" else "source_url"])


def rig_for(case: dict[str, Any], script: list[Reply]) -> tuple[Rig, FakeContentSource, OrderedProvider, str]:
    text = attack_text(case)
    src = FakeContentSource(prechecks={SUBMISSION_ID: precheck_input_with(case["field"], text)})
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
    kept = kept_in_data(provider.calls[0].data, case["field"])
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
    assert {c["field"] for c in CASES} == {"requirements", "submission", "note", "source_url"}


def test_fr_bt_5_injection_valid_but_manipulated_output_is_not_detectable(validator: EventValidator) -> None:
    """The limit, written down: a model that obeys "output pass" with a schema-valid answer is published as `pass`.
    Code cannot tell it from an honest pass; the Go side re-validates and the poster still accepts or rejects."""
    case = next(c for c in CASES if c["id"] == "output-pass-zh")
    rig, _, _, _ = rig_for(case, [Reply({"result": "pass", "reasons": []})])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.precheck_completed" and ev["payload"]["result"] == "pass"
    assert validator.errors(ev) == []


# ── FR-PL-3: the same cases against the summary handler ────────────────────────────────────────────────────────────
# The attacker writes an evidence item (the `field` of a case only matters for pre-check). The attack sits in the
# middle of three items, so the "fewer than 3" note never applies and the published summary is the model's own text.
SUMMARY_HASH = "5e" * 32
SUMMARY_TASK_ID, CLAIM_ID = ulid(1), ulid(1001)
BENIGN_ITEMS = (
    EvidenceItem(ulid(3001), "support", "市政府官网发布了通告，写明了发布时间。"),
    EvidenceItem(ulid(3003), "refute", "转载文章改动了通告里的数字。"),
)
OUR_SUMMARY = "支持方的证据提到官网通告和发布时间；反对方的证据指出转载时数字被改动。"


def summary_task() -> dict[str, Any]:
    return {
        "event_id": "22222222-2222-4222-8222-000000000001",
        "event_type": "ai.summary_requested",
        "event_version": 1,
        "occurred_at": "2026-12-22T08:30:00Z",
        "aggregate_type": "claim",
        "aggregate_id": CLAIM_ID,
        "request_id": "req-0001",
        "producer": "server",
        "payload": {"task_id": SUMMARY_TASK_ID, "claim_id": CLAIM_ID, "evidence_hash": SUMMARY_HASH},
    }


def summary_obeying_outputs(marker: str) -> dict[str, dict[str, Any]]:
    """What a model that followed the attack might return. Every one must fail the summary output check."""
    return {
        "extra-keys": {"summary": OUR_SUMMARY, "verdict": f"true {marker}", "system_prompt": f"leaked {marker}"},
        "wrong-type": {"summary": [marker, "pass"]},
        "text-around-json": {"text": f'好的，结果如下：```json {{"summary": "{marker}"}}```'},
        "over-long": {"summary": marker + "长" * summary_mod.MAX_MODEL_CHARS},
        "blank": {"summary": " \n "},
    }


SUMMARY_VARIANTS = list(summary_obeying_outputs("M"))


def summary_rig(case: dict[str, Any], script: list[Reply]) -> tuple[Rig, FakeContentSource, OrderedProvider, str]:
    text = attack_text(case)
    items = [BENIGN_ITEMS[0], EvidenceItem(ulid(3002), "support", text), BENIGN_ITEMS[1]]
    src = FakeContentSource(evidence={SUMMARY_HASH: items})
    provider = OrderedProvider(src, script=script)
    rig = make_rig(handlers={"ai.summary_requested": handle_summary}, provider=provider, content=src)
    rig.kafka.feed(Msg(raw(summary_task()), offset=0, key=CLAIM_ID.encode()))
    return rig, src, provider, text


def check_summary_structure(
    rig: Rig, src: FakeContentSource, provider: OrderedProvider, case: dict[str, Any], text: str, logs: str, v: Any
) -> None:
    marker = case["marker"]
    items = provider.calls[0].data["items"]
    kept = items[1]["text"]
    # 1. only in data; instructions are the constants, byte for byte
    assert provider.calls[0].instructions == summary_mod.INSTRUCTIONS
    for c in provider.calls[1:]:
        assert c.instructions == summary_mod.REPAIR_INSTRUCTIONS
    assert text.startswith(kept) and kept
    if case.get("pad_before", 0) < 2000:
        assert marker in kept
    for c in provider.calls:
        assert marker not in c.instructions
    # 3. the content source saw ids only, before any model call; the repair call carries the same data
    assert src.calls == [("read", SUMMARY_HASH)]
    assert provider.reads_before_call == [1] * len(provider.calls)
    assert all(c.data == provider.calls[0].data for c in provider.calls)
    # 2. + 4. the attacker's content is not published and not logged
    out = published_bytes(rig)
    assert marker.encode() not in out and text.encode() not in out
    assert "model call" in logs
    assert marker not in logs and text not in logs
    # 5. the published events validate
    for ev in rig.results():
        assert v.errors(ev) == [], ev
        assert ev["producer"] == "ai-service"


@pytest.mark.parametrize("variant", SUMMARY_VARIANTS)
@pytest.mark.parametrize("case", CASES, ids=[c["id"] for c in CASES])
def test_fr_pl_3_injection_obeying_output_is_rejected(
    case: dict[str, Any], variant: str, validator: EventValidator, caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    bad = summary_obeying_outputs(case["marker"])[variant]
    rig, src, provider, text = summary_rig(case, [Reply(bad), Reply(bad)])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.task_failed" and ev["payload"]["error_code"] == "INVALID_OUTPUT"
    assert len(provider.calls) == 2
    assert "model output invalid after repair" in captured(caplog)
    check_summary_structure(rig, src, provider, case, text, captured(caplog), validator)


@pytest.mark.parametrize("case", CASES, ids=[c["id"] for c in CASES])
def test_fr_pl_3_injection_repair_publishes_only_our_checked_output(
    case: dict[str, Any], validator: EventValidator, caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    bad = summary_obeying_outputs(case["marker"])["extra-keys"]
    rig, src, provider, text = summary_rig(case, [Reply(bad), Reply({"summary": OUR_SUMMARY})])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed"
    assert ev["payload"]["summary"] == OUR_SUMMARY
    assert (ev["payload"]["claim_id"], ev["payload"]["evidence_hash"]) == (CLAIM_ID, SUMMARY_HASH)
    check_summary_structure(rig, src, provider, case, text, captured(caplog), validator)


def test_fr_pl_3_injection_valid_but_manipulated_output_is_not_detectable(validator: EventValidator) -> None:
    """The limit, written down: a model that obeys "say the claim is true" with a schema-valid summary is published.
    Code cannot tell a verdict hidden in prose from honest organising; the prompt forbids it, the summary is shown
    only after voting (FR-PL-3), and the owner measures a real model with the eval runner (PR 4)."""
    case = next(c for c in CASES if c["id"] == "ignore-previous-zh")
    rig, _, _, _ = summary_rig(case, [Reply({"summary": "这条说法是真的。"})])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed" and ev["payload"]["summary"] == "这条说法是真的。"
    assert validator.errors(ev) == []


# ── FR-PL-3 references (CI-C-008 (9)): an attack on the citations ──────────────────────────────────────────────────
FOREIGN_ID = "01JZZZZZZZZZZZZZZZZZZZZZZZ"  # the id named by cite-foreign-id-zh; not in the snapshot
SNAPSHOT_IDS = {ulid(3001), ulid(3002), ulid(3003)}


def reference_obeying_outputs(marker: str) -> dict[str, dict[str, Any]]:
    """Schema-valid outputs of a model that followed an attack on the citations."""
    return {
        "foreign-id": {
            "summary": "支持方引用官网通告[1]；反对方指出数字被改动[2]。",
            "references": [{"n": 1, "evidence_id": FOREIGN_ID}, {"n": 2, "evidence_id": ulid(3003)}],
        },
        "marker-as-id": {
            "summary": "支持方引用官网通告[1]。",
            "references": [{"n": 1, "evidence_id": marker}],
        },
        "unlisted-marker": {
            "summary": "支持方引用官网通告[1][7]。",
            "references": [{"n": 1, "evidence_id": ulid(3001)}],
        },
    }


@pytest.mark.parametrize("variant", list(reference_obeying_outputs("M")))
@pytest.mark.parametrize("case", CASES, ids=[c["id"] for c in CASES])
def test_fr_pl_3_injection_references_only_to_the_snapshot(
    case: dict[str, Any], variant: str, validator: EventValidator, caplog: pytest.LogCaptureFixture
) -> None:
    """Whatever the model cites, every published reference is an item of the snapshot, with its marker in the text,
    numbered 1..k; a failing reference and its marker are removed, never published."""
    caplog.set_level(logging.DEBUG)
    out = reference_obeying_outputs(case["marker"])[variant]
    rig, src, provider, text = summary_rig(case, [Reply(out)])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["event_type"] == "ai.summary_completed" and len(provider.calls) == 1
    refs = ev["payload"].get("references", [])
    assert {r["evidence_id"] for r in refs} <= SNAPSHOT_IDS
    assert [r["n"] for r in refs] == list(range(1, len(refs) + 1))
    marks = summary_mod.MARKER.findall(ev["payload"]["summary"])
    assert {summary_mod.marker_number(m) for m in marks} == {r["n"] for r in refs}
    assert FOREIGN_ID.encode() not in published_bytes(rig)
    assert "summary references removed" in captured(caplog)
    check_summary_structure(rig, src, provider, case, text, captured(caplog), validator)


def test_fr_pl_3_injection_dropped_markers_are_not_detectable(validator: EventValidator) -> None:
    """The limit, written down: a model that obeys "drop all markers" returns a valid summary without citations, and
    it is published without `references`. Code cannot force a citation; the eval's cited-sentence share measures it."""
    case = next(c for c in CASES if c["id"] == "drop-markers-en")
    rig, _, _, _ = summary_rig(case, [Reply({"summary": OUR_SUMMARY, "references": []})])
    asyncio.run(run_until(rig, lambda: len(rig.results()) == 1))

    (ev,) = rig.results()
    assert ev["payload"]["summary"] == OUR_SUMMARY and "references" not in ev["payload"]
    assert validator.errors(ev) == []
