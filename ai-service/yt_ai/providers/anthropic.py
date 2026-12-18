"""Anthropic (Claude) provider. Phase 0 stub: it never calls the network; agent D implements `complete`.

The model id comes from config (YT_AI_MODEL / config_params `ai.model.*`), never from code (AGENTS.md §4).
"""

from __future__ import annotations

from .base import CompletionRequest, CompletionResult, Provider, ProviderError


class AnthropicProvider(Provider):
    name = "anthropic"

    def __init__(self, model: str, api_key: str) -> None:
        self._model = model
        self._api_key = api_key

    def ready(self) -> bool:
        return bool(self._model and self._api_key)

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        raise ProviderError("anthropic provider is not implemented yet (phase 0 stub)")
