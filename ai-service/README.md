# ai-service — owner: agent D

Python 3.12 · FastAPI · pydantic v2 · aiokafka. Contract: `api/ai-service.openapi.yaml` (HTTP) and `events/topics.yaml`
(`ai.tasks` → `ai.results`). **AI output is advice, never an action** (`AGENTS.md` §8).

| Path | What |
|---|---|
| `yt_ai/main.py` | app factory: `/healthz`, `/readyz`, `/v1/judge-same-claim` (stub: 503 `MODEL_UNAVAILABLE` until FR-PL-6) |
| `yt_ai/auth.py` | `X-Internal-Token` check (`AI_SERVICE_TOKEN`), constant-time compare, fails closed when unset |
| `yt_ai/providers/` | `Provider` interface (`base.py`), `FakeProvider` (deterministic, tests), `QwenProvider` / `AnthropicProvider` stubs (no network) |
| `yt_ai/consumer.py` | `ai.tasks` consumer skeleton: validates each message with `events/schemas/*.json`, logs it, **commits nothing** yet |
| `yt_ai/events.py` | schema validator (envelope + domain events) |
| `yt_ai/ns.py` | the only place that builds namespaced names (`docs/conventions.md` §13) |
| `yt_ai/config.py` | settings from environment variables (see `.env.example`) |

## Run

```bash
python3 -m venv .venv && .venv/bin/pip install -e '.[dev]'
.venv/bin/ruff check . && .venv/bin/ruff format --check . && .venv/bin/mypy && .venv/bin/pytest
YT_AI_CONSUMER_ENABLED=false .venv/bin/uvicorn --factory yt_ai.main:app_from_env --port 8000
```

`make test` / `make lint` at the repository root run the same commands.
