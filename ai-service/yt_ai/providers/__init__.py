"""Model providers behind one interface (AGENTS.md §4). `from_settings` is the only place that picks one."""

from __future__ import annotations

from typing import Any

from ..config import Settings
from .anthropic import AnthropicProvider
from .base import CompletionRequest, CompletionResult, Provider, ProviderError
from .fake import FakeProvider
from .qwen import QwenProvider

__all__ = [
    "AnthropicProvider",
    "CompletionRequest",
    "CompletionResult",
    "FakeProvider",
    "Provider",
    "ProviderError",
    "QwenProvider",
    "from_settings",
]

# What the fake provider answers when the app runs with YT_AI_PROVIDER=fake (the compose default). Every answer is
# valid for its task's output check, so the whole chain can run end to end without a model: the pre-check always
# passes (the poster still accepts or rejects), the summary is a fixed placeholder that says no model read the
# evidence, the same-claim judge never matches (it can never bind a page). Keyed by CompletionRequest.task.
FAKE_ANSWERS: dict[str, dict[str, Any]] = {
    "precheck": {"result": "pass", "reasons": []},
    "summary": {"summary": "（测试模型）这是开发环境的占位总结，没有真实模型阅读证据。"},
    "judge_same_claim": {"match": 0, "reason": "（测试模型）开发环境不判断是否为同一说法。"},
}


def from_settings(s: Settings) -> Provider:
    if s.provider == "qwen":
        return QwenProvider(model=s.model, api_key=s.qwen_api_key, base_url=s.qwen_base_url)
    if s.provider == "anthropic":
        return AnthropicProvider(model=s.model, api_key=s.anthropic_api_key)
    return FakeProvider(canned=FAKE_ANSWERS)
