"""Model providers behind one interface (AGENTS.md §4). `from_settings` is the only place that picks one."""

from __future__ import annotations

import logging
from typing import Any

from ..config import Settings
from .anthropic import AnthropicProvider
from .base import CompletionRequest, CompletionResult, Provider, ProviderError
from .fake import Canned, FakeProvider
from .qwen import QwenProvider

__all__ = [
    "AnthropicProvider",
    "CompletionRequest",
    "CompletionResult",
    "FakeProvider",
    "Provider",
    "ProviderError",
    "QwenProvider",
    "fake_judge",
    "fake_summary",
    "from_settings",
]

log = logging.getLogger(__name__)

# YT_ENV values in which the app's fake provider gives FAKE_ANSWERS (fail closed, CI-D-005).
FAKE_ANSWER_ENVS = frozenset({"dev", "ci"})

# What the fake provider answers when the app runs with YT_AI_PROVIDER=fake and YT_ENV=dev|ci. Every answer is
# valid for its task's output check, so the whole chain can run end to end without a model: the pre-check always
# passes (the poster still accepts or rejects), the summary is a placeholder that says no model read the evidence and
# cites every item it was shown by stance (so the host stack shows [n] references, CI-C-008 (9)), the same-claim judge
# answers "same" only for a candidate whose title equals the page title, otherwise "unsure" (`fake_judge`). Keyed by
# CompletionRequest.task.
FAKE_SUMMARY_TEXT = "（测试模型）这是开发环境的占位总结，没有真实模型阅读证据。"
FAKE_SUMMARY_MAX_REFS = 20  # the contract's maximum; the text stays within the 280-character model limit


def fake_summary(req: CompletionRequest) -> dict[str, Any]:
    """Cite the shown items (`data.items[].id`, at most 20) in order: one sentence per stance, one marker per item.
    Reads only ids and stances, never the untrusted text, so no evidence body can steer it."""
    items = [i for i in req.data.get("items", []) if isinstance(i, dict)][:FAKE_SUMMARY_MAX_REFS]
    refs = [{"n": n, "evidence_id": str(i.get("id", ""))} for n, i in enumerate(items, start=1)]
    parts = [FAKE_SUMMARY_TEXT]
    for stance, label in (("support", "支持该说法的证据"), ("refute", "反对该说法的证据")):
        marks = "".join(f"[{r['n']}]" for r, i in zip(refs, items, strict=True) if i.get("stance") == stance)
        if marks:
            parts.append(f"{label}见{marks}。")
    return {"summary": "".join(parts), "references": refs}


FAKE_JUDGE_SAME = "（测试模型）网页标题与该说法标题一字不差，视为同一说法。"
FAKE_JUDGE_UNSURE = "（测试模型）开发环境只比较标题是否一字不差，无法确定是否为同一说法。"


def _plain(text: object) -> str:
    """Case-folded, without whitespace: the only normalisation the fake applies before comparing titles."""
    return "".join(str(text).casefold().split())


def fake_judge(req: CompletionRequest) -> dict[str, Any]:
    """The dev/ci stand-in for FR-PL-6: "same" for the first candidate whose title equals the page title (case and
    whitespace ignored), otherwise "unsure", never "different" (it cannot know). An exact title match is something
    any reader of the page could claim, so no text can steer it further; it is not a model and makes no judgement
    of truth. The answers fit the output check, so the stack shows both the "same" and the "no id" paths."""
    page = req.data.get("page")
    title = _plain(page.get("title", "")) if isinstance(page, dict) else ""
    for c in req.data.get("candidates", []):
        if isinstance(c, dict) and title and _plain(c.get("title", "")) == title and isinstance(c.get("no"), int):
            return {"verdict": "same", "match": c["no"], "reason": FAKE_JUDGE_SAME}
    return {"verdict": "unsure", "match": 0, "reason": FAKE_JUDGE_UNSURE}


FAKE_ANSWERS: dict[str, Canned] = {
    "precheck": {"result": "pass", "reasons": []},
    "summary": fake_summary,
    "judge_same_claim": fake_judge,
}


def from_settings(s: Settings) -> Provider:
    if s.provider == "qwen":
        return QwenProvider(model=s.model, api_key=s.qwen_api_key, base_url=s.qwen_base_url)
    if s.provider == "anthropic":
        return AnthropicProvider(model=s.model, api_key=s.anthropic_api_key)
    if s.deploy_env in FAKE_ANSWER_ENVS:
        log.warning("fake model in use: canned answers, no model reads any text (YT_AI_PROVIDER=fake, YT_ENV=dev|ci)")
        return FakeProvider(canned=FAKE_ANSWERS, record_calls=False)
    # Outside dev/ci a forgotten YT_AI_PROVIDER must not pass every pre-check: the bare fake fits no output schema, so
    # every task fails INVALID_OUTPUT and Go degrades to manual (B9b), visibly.
    log.warning("fake model in use outside dev/ci: every task will fail with INVALID_OUTPUT")
    return FakeProvider(record_calls=False)
