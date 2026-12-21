# ai-service — owner: agent D

Python 3.12 · FastAPI · pydantic v2 · aiokafka. Contract: `api/ai-service.openapi.yaml` (HTTP) and `events/topics.yaml`
(`ai.tasks` → `ai.results`). **AI output is advice, never an action** (`AGENTS.md` §8).

| Path | What |
|---|---|
| `yt_ai/main.py` | app factory: `/healthz`, `/readyz`, `/v1/judge-same-claim` (stub: 503 `MODEL_UNAVAILABLE` until FR-PL-6) |
| `yt_ai/auth.py` | `X-Internal-Token` check (`AI_SERVICE_TOKEN`), constant-time compare, fails closed when unset |
| `yt_ai/providers/` | `Provider` interface (`base.py`), `FakeProvider` (deterministic, tests), `QwenProvider` / `AnthropicProvider` stubs (no network) |
| `yt_ai/engine.py` | task engine: dispatch, bounded pool, retry, commit watermark, DLQ, UUIDv5 event ids, duplicate cache (below) |
| `yt_ai/consumer.py` | `ai.tasks` input: `parse` (pure classifier, reasons are fixed categories) and the aiokafka consumer factory |
| `yt_ai/publisher.py` | `Publisher` protocol, `KafkaPublisher` (acks=all, idempotent), `MemoryPublisher` (tests) |
| `yt_ai/content.py` | `ContentSource` protocol (task text; CI-D-001 open), `UnconfiguredContentSource` (prod: always an outage), fake |
| `yt_ai/tasks/precheck.py` | FR-BT-5 pre-check handler: prompt constants (`PROMPT_VERSION`), output schema, request building (below) |
| `yt_ai/tasks/common.py` | input caps (`cap_texts`), `OutputCheck` (JSON Schema + code rules), `complete_checked` (one repair call) |
| `yt_ai/budget.py` | `BudgetGuard`: tokens per task type per Asia/Shanghai day, in memory, per process |
| `yt_ai/errors.py` | `ai.task_failed.error_code` vocabulary with `retryable` and the DLQ rule |
| `yt_ai/events.py` | schema validator (envelope + domain events) |
| `yt_ai/ns.py` | the only place that builds namespaced names (`docs/conventions.md` §13) |
| `yt_ai/config.py` | settings from environment variables (see `.env.example`) |

## Task engine (`ai.tasks` → `ai.results`)

| Situation | Published on `ai.results` | Original to `ai.tasks.dlq` | Offset committed |
|---|---|---|---|
| handler result valid | `ai.precheck_completed` or `ai.summary_completed` | no | yes, after the broker ack |
| model down or timed out after `YT_AI_RETRY_DELAYS_S` (E54, E57) | `ai.task_failed` `MODEL_UNAVAILABLE`, retryable | yes | yes |
| daily budget used up (no model call) | `ai.task_failed` `BUDGET_EXHAUSTED`, retryable | no | yes |
| content source down after the retries | `ai.task_failed` `INPUT_UNAVAILABLE`, retryable | yes | yes |
| content changed (hashed snapshot gone) | `ai.task_failed` `INPUT_UNAVAILABLE`, not retryable | no | yes |
| model output invalid after one repair call | `ai.task_failed` `INVALID_OUTPUT`, not retryable | no | yes |
| no handler (today: summary, verify, screen) | `ai.task_failed` `UNSUPPORTED_TASK` | no | yes |
| handler bug, or our own event fails the contract | `ai.task_failed` `INTERNAL` (the invalid event is never sent) | yes | yes |
| message is not a valid task (empty, not JSON, schema, wrong type) | nothing | yes, at once, no retry | yes |
| broker does not ack a publish, or the consumer cannot start | nothing more; the engine stops (`/readyz` 503) and `supervise` restarts it after 1, 5, then 30 s | no | no (redelivered) |

- **Watermark**: tasks run concurrently (`YT_AI_WORKERS`); per partition the commit is the lowest unfinished offset,
  so offset N+1 finishing first never commits past N-1. Shutdown stops fetching, waits up to 8 s, commits, closes.
- **Idempotency**: `event_id` = UUIDv5(`<event_type>:<task_id>`); a duplicate delivery re-sends the cached final
  result without a model call (cache: 10 000 tasks, in memory, lost on restart). Retryable failures are not cached,
  so `make dlq-replay TOPIC=<ns>.ai.tasks.dlq` gets a fresh attempt.
- DLQ messages keep the original key and value bytes and add `x-error`, `x-attempts`, `x-original-topic`,
  `x-original-partition`, `x-original-offset`. Logs carry ids, counts, tokens, latency and categories, never text.
- Settings (placeholders, CI-D-001): `YT_AI_WORKERS`, `YT_AI_RETRY_DELAYS_S`, `YT_AI_CALL_TIMEOUT_S`,
  `YT_AI_PRECHECK_MAX_OUTPUT_TOKENS`, `YT_AI_SUMMARY_MAX_OUTPUT_TOKENS`, `YT_AI_ITEM_MAX_CHARS`,
  `YT_AI_INPUT_MAX_CHARS`, `YT_AI_DAILY_BUDGET_PRECHECK`, `YT_AI_DAILY_BUDGET_SUMMARY`.

## Pre-check (FR-BT-5, `ai.precheck_requested` → `ai.precheck_completed`)

- Question: does the submission meet the bounty's acceptance requirements (completeness, relevance, format)? Never
  whether the claim is true. `round` (1–3) is echoed; the return counter and reopen rule (E4, E61) are Go's.
- Request: `instructions` is always the constant `INSTRUCTIONS` (or `REPAIR_INSTRUCTIONS` for the repair call); the
  requirements text, submission text, `round` and `truncated` go only into `data`. Each text is cut to
  `YT_AI_ITEM_MAX_CHARS`, all of them to `YT_AI_INPUT_MAX_CHARS`; output cap `YT_AI_PRECHECK_MAX_OUTPUT_TOKENS`.
- Output: `{"result": "pass"|"fail", "reasons": [≤10 strings of 1–300 chars]}`, no other keys; `fail` needs a
  reason, blank reasons are rejected. Invalid → one repair call with the same `data` (the bad output is never sent
  back) → still invalid → `INVALID_OUTPUT`. "Reasons in Chinese" is a prompt rule only, not checked in code (a URL
  or a quoted English title is a legitimate reason). Reasons can quote submission text: show them as plain text. Tokens of both calls count in the event and the budget.
- Prompt change: bump `PROMPT_VERSION`, update the hashes in `tests/test_precheck.py` and write a journal line.
- Injection suite: `tests/injection_cases.json` (16 cases, zh/en) × `tests/test_injection.py` (five structural
  checks per case). It proves structure, not that a real model resists: a schema-valid manipulated answer cannot be
  detected by code; the Go side re-validates and the poster still accepts or rejects.

## Run

```bash
python3 -m venv .venv && .venv/bin/pip install -e '.[dev]'
.venv/bin/ruff check . && .venv/bin/ruff format --check . && .venv/bin/mypy && .venv/bin/pytest
YT_AI_CONSUMER_ENABLED=false .venv/bin/uvicorn --factory yt_ai.main:app_from_env --port 8000
```

`make test` / `make lint` at the repository root run the same commands. `pytest` deselects tests marked
`integration`; `make test-int` (or `pytest -m integration`) runs them against `YT_TEST_KAFKA_BROKERS` in namespace
`YT_NS` and skips when no broker answers within 2 s.
