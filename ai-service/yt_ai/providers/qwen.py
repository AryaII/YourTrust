"""Qwen (Alibaba Cloud) provider. Phase 0 stub: it never calls the network; agent D implements `complete`."""

from __future__ import annotations

from .base import CompletionRequest, CompletionResult, Provider, ProviderError


class QwenProvider(Provider):
    name = "qwen"

    def __init__(self, model: str, api_key: str, base_url: str) -> None:
        self._model = model
        self._api_key = api_key
        self._base_url = base_url

    def ready(self) -> bool:
        return bool(self._model and self._api_key and self._base_url)

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        raise ProviderError("qwen provider is not implemented yet (phase 0 stub)")
