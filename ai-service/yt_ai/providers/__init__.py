"""Model providers behind one interface (AGENTS.md §4). `from_settings` is the only place that picks one."""

from __future__ import annotations

import logging
import re
from typing import Any

from ..config import Settings
from .anthropic import AnthropicProvider
from .base import CompletionRequest, CompletionResult, Provider, ProviderError, ProviderRefused
from .fake import Canned, FakeProvider
from .masking import MaskingProvider
from .qwen import QwenProvider

__all__ = [
    "AnthropicProvider",
    "CompletionRequest",
    "CompletionResult",
    "FakeProvider",
    "MaskingProvider",
    "Provider",
    "ProviderError",
    "ProviderRefused",
    "QwenProvider",
    "fake_judge",
    "fake_summary",
    "fake_verify",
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


# The dev/ci stand-in for the FR-BT-11 verifier: a fixed policy over the tool results in `data.history`, no model.
# search the claim title once -> read up to FAKE_VERIFY_READS unread hits in order -> finish with one sentence of each
# page read (the sentence that shares most words with the claim title), quoted verbatim. Stance is "refute" when that
# sentence has a refuting word, else "support": a keyword baseline for the evaluation, not a judgement. It acts on
# what the tools returned only, so a page cannot steer it to another URL, and every item it writes is grounded.
FAKE_VERIFY_READS = 3
FAKE_REFUTE_WORDS = (
    "不实", "谣言", "辟谣", "虚假", "假的", "并非", "没有", "不是", "错误", "否认", "未发现", "不会",
    "false", "fake", "hoax", "debunk", "not true", "no evidence", "misleading",
)  # fmt: skip
# A sentence ends at 。！？!? (Chinese and English), at a full stop followed by white space, or at a line break.
_SENTENCE = re.compile(r"(?:[^。！？!?.\n]|\.(?!\s))+[。！？!?.]?")


def _best_sentence(text: str, title: str) -> str | None:
    from ..tasks.verify import tokens  # local import: tasks import providers

    want = tokens(title)
    best: tuple[int, str] | None = None
    for raw in _SENTENCE.findall(text):
        s = raw.strip()
        if not 12 <= len(s) <= 300:
            continue
        score = len(tokens(s) & want)
        if best is None or score > best[0]:
            best = (score, s)
    return best[1] if best else None


def fake_verify(req: CompletionRequest) -> dict[str, Any]:
    d = req.data
    history = [h for h in d.get("history", []) if isinstance(h, dict)]
    claim = d.get("claim")
    title = str(claim.get("title", ""))[:200] if isinstance(claim, dict) else ""
    searched = [h for h in history if h.get("action") == "search"]
    reads = [h for h in history if h.get("action") == "read_page"]
    if not d.get("must_finish"):
        if not searched and title.strip():
            return {"action": "search", "query": title}
        tried = {str(h.get("url")) for h in reads}
        pages_left = int((d.get("limits") or {}).get("pages_left", 0))
        if len(reads) < FAKE_VERIFY_READS and pages_left > 0:
            for h in searched:
                for hit in (h.get("result") or {}).get("hits", []):
                    if isinstance(hit, dict) and str(hit.get("url")) not in tried:
                        return {"action": "read_page", "url": str(hit["url"])}
    evidence = []
    for h in reads:
        r = h.get("result") or {}
        sentence = _best_sentence(str(r.get("text", "")), title) if isinstance(r, dict) else None
        if not sentence:
            continue
        low = sentence.casefold()
        stance = "refute" if any(w in low for w in FAKE_REFUTE_WORDS) else "support"
        url = str(h["url"])
        evidence.append({"stance": stance, "body": "网页原文：" + sentence, "source_url": url, "quote": sentence})
    evidence = evidence[:10]
    for h in history:  # each rejected finish: leave out the items it rejected (numbers refer to that finish's list)
        r = h.get("result")
        if h.get("action") == "finish" and isinstance(r, dict) and r.get("error") == "finish_rejected":
            gone = {x.get("no") for x in r.get("rejected", []) if isinstance(x, dict)}
            evidence = [e for n, e in enumerate(evidence, start=1) if n not in gone]
    return {"action": "finish", "evidence": evidence}


FAKE_ANSWERS: dict[str, Canned] = {
    "precheck": {"result": "pass", "reasons": []},
    "summary": fake_summary,
    "judge_same_claim": fake_judge,
    "verify": fake_verify,
}


def from_settings(s: Settings) -> Provider:
    """The configured provider, wrapped in `MaskingProvider` (every model call of the app masks personal numbers
    first, the fake provider's too, so the tests cover it)."""
    return MaskingProvider(_unmasked(s))


def _unmasked(s: Settings) -> Provider:
    if s.provider == "qwen":
        return QwenProvider(
            model=s.model, api_key=s.qwen_api_key, base_url=s.qwen_base_url, task_models=s.task_models()
        )
    if s.provider == "anthropic":
        return AnthropicProvider(model=s.model, api_key=s.anthropic_api_key, task_models=s.task_models())
    if s.deploy_env in FAKE_ANSWER_ENVS:
        log.warning("fake model in use: canned answers, no model reads any text (YT_AI_PROVIDER=fake, YT_ENV=dev|ci)")
        return FakeProvider(canned=FAKE_ANSWERS, record_calls=False)
    # Outside dev/ci a forgotten YT_AI_PROVIDER must not pass every pre-check: the bare fake fits no output schema, so
    # every task fails INVALID_OUTPUT and Go degrades to manual (B9b), visibly.
    log.warning("fake model in use outside dev/ci: every task will fail with INVALID_OUTPUT")
    return FakeProvider(record_calls=False)
