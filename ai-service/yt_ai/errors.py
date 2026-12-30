"""`ai.task_failed.error_code` vocabulary (docs/contract-issues.md CI-D-001; open until the owner decides).

| error_code          | when                                                      | retryable | original to DLQ |
|---------------------|-----------------------------------------------------------|-----------|-----------------|
| MODEL_UNAVAILABLE   | model unreachable or timed out after the retries (E54/57) | true      | yes             |
| BUDGET_EXHAUSTED    | daily token budget of that task type used up              | true      | no              |
| INVALID_OUTPUT      | output failed the schema after one repair attempt         | false     | no              |
| INPUT_REFUSED       | the vendor refused the input itself (Qwen DataInspection) | false     | no              |
| INPUT_UNAVAILABLE   | content source down after the retries                     | true      | yes             |
| INPUT_UNAVAILABLE   | content changed (the hashed snapshot cannot be served)    | false     | no              |
| UNSUPPORTED_TASK    | no handler for this task type (yet)                       | false     | no              |
| INTERNAL            | our bug, for example our own event failed validation      | false     | yes             |
"""

from __future__ import annotations

from enum import StrEnum


class ErrorCode(StrEnum):
    MODEL_UNAVAILABLE = "MODEL_UNAVAILABLE"
    BUDGET_EXHAUSTED = "BUDGET_EXHAUSTED"
    INVALID_OUTPUT = "INVALID_OUTPUT"
    INPUT_UNAVAILABLE = "INPUT_UNAVAILABLE"
    INPUT_REFUSED = "INPUT_REFUSED"
    UNSUPPORTED_TASK = "UNSUPPORTED_TASK"
    INTERNAL = "INTERNAL"


class TaskFailed(Exception):
    """A task ends without a result. The engine publishes `ai.task_failed` and, when `dlq`, the original message.

    `reason` is a short fixed category for logs and the `x-error` header. It must never contain task content.
    """

    def __init__(self, code: ErrorCode, *, retryable: bool, dlq: bool, reason: str = "") -> None:
        super().__init__(code.value)
        self.code = code
        self.retryable = retryable
        self.dlq = dlq
        self.reason = reason or code.value.lower()


def model_unavailable() -> TaskFailed:
    return TaskFailed(ErrorCode.MODEL_UNAVAILABLE, retryable=True, dlq=True, reason="model_unavailable")


def budget_exhausted() -> TaskFailed:
    return TaskFailed(ErrorCode.BUDGET_EXHAUSTED, retryable=True, dlq=False, reason="budget_exhausted")


def invalid_output() -> TaskFailed:
    return TaskFailed(ErrorCode.INVALID_OUTPUT, retryable=False, dlq=False, reason="invalid_output")


def input_unavailable() -> TaskFailed:
    return TaskFailed(ErrorCode.INPUT_UNAVAILABLE, retryable=True, dlq=True, reason="input_unavailable")


def input_changed() -> TaskFailed:
    return TaskFailed(ErrorCode.INPUT_UNAVAILABLE, retryable=False, dlq=False, reason="input_changed")


def input_refused() -> TaskFailed:
    """The vendor refused the text (content inspection): the same text is refused again, so no retry and no dead
    letter (a replay could not help). Go skips the pre-check (B9b) as for any ai.task_failed; a summary waits the
    1 h of an unknown code (server/internal/claim/README.md). CI-D-020 (2) asks the owner to confirm the code."""
    return TaskFailed(ErrorCode.INPUT_REFUSED, retryable=False, dlq=False, reason="input_refused")


def unsupported_task() -> TaskFailed:
    return TaskFailed(ErrorCode.UNSUPPORTED_TASK, retryable=False, dlq=False, reason="unsupported_task")


def internal(reason: str = "internal") -> TaskFailed:
    return TaskFailed(ErrorCode.INTERNAL, retryable=False, dlq=True, reason=reason)
