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
| no handler (today: all four task types) | `ai.task_failed` `UNSUPPORTED_TASK` | no | yes |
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

## Run

```bash
python3 -m venv .venv && .venv/bin/pip install -e '.[dev]'
.venv/bin/ruff check . && .venv/bin/ruff format --check . && .venv/bin/mypy && .venv/bin/pytest
YT_AI_CONSUMER_ENABLED=false .venv/bin/uvicorn --factory yt_ai.main:app_from_env --port 8000
```

`make test` / `make lint` at the repository root run the same commands. `pytest` deselects tests marked
`integration`; `make test-int` (or `pytest -m integration`) runs them against `YT_TEST_KAFKA_BROKERS` in namespace
`YT_NS` and skips when no broker answers within 2 s.
