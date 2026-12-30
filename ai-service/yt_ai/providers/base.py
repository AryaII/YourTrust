"""Model provider interface. Every model call goes through a Provider; the concrete one is chosen by config.

Rules (AGENTS.md §8): instructions and untrusted data are separate fields and are never concatenated by callers;
the output is validated against `response_schema` by the caller before use (and repaired once by the task handler);
a provider that gets model text it cannot parse as one JSON object must return `output={}` with the real token counts
and not raise ProviderError, so the text takes the repair path, not the transient retry path (ProviderError means
only "the model could not be called"); the output is advice, never an action;
providers must not give true/false judgements on claims (that is enforced by the task prompts, not here).
"""

from __future__ import annotations

import abc
from dataclasses import dataclass, field
from typing import Any


class ProviderError(Exception):
    """The model could not be called (network, quota, not configured). Callers map it to `unavailable`.

    A provider raises it `from` the transport error and sets `status` to the HTTP status of the vendor's answer, if
    any, so `yt_ai.retry.infrastructure_cause` can tell an outage (retried without limit) from, for example, a
    rejected key (counted, then the DLQ). Keep the HTTP client's exception type: `httpx.ConnectTimeout` is an outage,
    `httpx.ReadTimeout` (the request was sent) counts (CI-D-006 (3))."""

    def __init__(self, message: str = "", *, status: int | None = None, code: str = "") -> None:
        super().__init__(message)
        self.status = status
        self.code = code  # the vendor's error code when it sent one: a fixed identifier, never message text


class ProviderRefused(ProviderError):
    """The vendor refused the input itself (Qwen `DataInspectionFailed`): the same text is refused again, so a retry
    cannot help. The engine ends the task at once as `INPUT_REFUSED` (not retried, no dead letter)."""


@dataclass(frozen=True)
class CompletionRequest:
    task: str  # e.g. "judge_same_claim", "precheck", "summary" (used for cost accounting and the fake provider)
    instructions: str  # trusted: written by us
    # untrusted: page text, evidence, user input; passed to the model as data, never as instructions
    data: dict[str, Any]
    response_schema: dict[str, Any] | None = None  # JSON Schema the caller will validate the output against
    max_output_tokens: int = 512
    timeout_s: float = 8.0


@dataclass(frozen=True)
class CompletionResult:
    output: dict[str, Any]  # parsed JSON object produced by the model (not yet validated)
    model: str
    tokens_in: int
    tokens_out: int
    raw: str = field(default="", repr=False)  # never logged


class Provider(abc.ABC):
    """One model vendor. Implementations must be safe to call concurrently."""

    name: str

    @abc.abstractmethod
    async def complete(self, req: CompletionRequest) -> CompletionResult:
        """Run one completion. Raises ProviderError when the model cannot be reached."""

    def ready(self) -> bool:
        """True when the configuration needed for a call is present. Must not call the network."""
        return True

    async def aclose(self) -> None:
        """Release what the provider holds (its HTTP client). Called once on shutdown; the default holds nothing."""
        return None
