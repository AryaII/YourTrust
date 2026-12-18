"""Model providers behind one interface (AGENTS.md §4). `from_settings` is the only place that picks one."""

from __future__ import annotations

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


def from_settings(s: Settings) -> Provider:
    if s.provider == "qwen":
        return QwenProvider(model=s.model, api_key=s.qwen_api_key, base_url=s.qwen_base_url)
    if s.provider == "anthropic":
        return AnthropicProvider(model=s.model, api_key=s.anthropic_api_key)
    return FakeProvider()
