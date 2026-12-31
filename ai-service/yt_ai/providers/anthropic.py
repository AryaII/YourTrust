"""Anthropic (Claude) provider. Phase 0 stub: it never calls the network; agent D implements `complete`.

The model id comes from config (YT_AI_MODEL / config_params `ai.model.*`), never from code (AGENTS.md §4).
"""

from __future__ import annotations

from collections.abc import Mapping

from .base import CompletionRequest, CompletionResult, Provider, ProviderError


class AnthropicProvider(Provider):
    name = "anthropic"

    def __init__(self, model: str, api_key: str, *, task_models: Mapping[str, str] | None = None) -> None:
        self._model = model
        self._api_key = api_key
        self._task_models = {t: m for t, m in (task_models or {}).items() if m}  # CI-D-020 (3)

    def model_for(self, task: str) -> str:
        """The model a call of `task` will send (CI-D-020 (3)): the task's own, else YT_AI_MODEL."""
        return self._task_models.get(task) or self._model

    def ready(self) -> bool:
        return bool(self._model and self._api_key)

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        raise ProviderError("anthropic provider is not implemented yet (phase 0 stub)")
