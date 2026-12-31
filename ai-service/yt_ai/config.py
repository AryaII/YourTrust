"""Process configuration from environment variables (AGENTS.md rule 8). Model names live here, never in code."""

from __future__ import annotations

import os
import re
from collections.abc import Mapping
from pathlib import Path

from pydantic import BaseModel, Field, ValidationInfo, field_validator, model_validator

NS_RE = re.compile(r"^[a-z][a-z0-9]{1,15}$")
_DEFAULT_SCHEMAS = Path(__file__).resolve().parent.parent.parent / "events" / "schemas"


# `CompletionRequest.task` -> the variable that sets its own model (CI-D-020 (3)); empty means YT_AI_MODEL.
# One table: task, its variable, its Settings field.
_TASK_MODELS: tuple[tuple[str, str, str], ...] = (
    ("precheck", "YT_AI_MODEL_PRECHECK", "model_precheck"),
    ("summary", "YT_AI_MODEL_SUMMARY", "model_summary"),
    ("judge_same_claim", "YT_AI_MODEL_JUDGE", "model_judge"),
    ("verify", "YT_AI_MODEL_VERIFY", "model_verify"),
)
TASK_MODEL_VARS: dict[str, str] = {task: var for task, var, _ in _TASK_MODELS}


class Settings(BaseModel):
    """Every field maps to one variable in .env.example."""

    ns: str = ""  # YT_NS
    internal_token: str = Field(default="", repr=False)  # AI_SERVICE_TOKEN (api/ai-service.openapi.yaml)
    # YT_AI_CONTENT_BASE_URL: the Go server's internal API (api/internal.openapi.yaml). "" = no content source: every
    # task read is an outage (fail closed). The app uses the real client only when this and AI_SERVICE_TOKEN are set.
    content_base_url: str = "http://server:8080"
    provider: str = "fake"  # YT_AI_PROVIDER: fake | qwen | anthropic
    # YT_ENV: the fake model answers validly (providers.FAKE_ANSWERS) only when this is exactly "dev" or "ci";
    # anything else, unset included, keeps the fail-closed fake (INVALID_OUTPUT -> Go B9b), like the Go mock payment.
    deploy_env: str = "prod"
    model: str = ""  # YT_AI_MODEL: model id for the selected provider (owner sets it, CI-016)
    # A model per task (CI-D-020 (3)); each falls back to YT_AI_MODEL when empty. `ready()` looks at YT_AI_MODEL only.
    model_precheck: str = ""  # YT_AI_MODEL_PRECHECK
    model_summary: str = ""  # YT_AI_MODEL_SUMMARY
    model_judge: str = ""  # YT_AI_MODEL_JUDGE
    model_verify: str = ""  # YT_AI_MODEL_VERIFY
    qwen_api_key: str = Field(default="", repr=False)  # YT_AI_QWEN_API_KEY
    qwen_base_url: str = ""  # YT_AI_QWEN_BASE_URL
    anthropic_api_key: str = Field(default="", repr=False)  # YT_AI_ANTHROPIC_API_KEY
    kafka_brokers: list[str] = Field(default_factory=lambda: ["localhost:9092"])  # YT_KAFKA_BROKERS
    consumer_enabled: bool = True  # YT_AI_CONSUMER_ENABLED
    schema_dir: Path = _DEFAULT_SCHEMAS  # YT_EVENTS_SCHEMA_DIR
    log_level: str = "info"  # YT_LOG_LEVEL
    # Task engine (docs/phase1-a3-brief.md; values are placeholders for the owner, docs/contract-issues.md CI-D-001).
    workers: int = Field(default=4, ge=1, le=64)  # YT_AI_WORKERS: tasks in flight
    retry_delays_s: list[float] = Field(default_factory=lambda: [1.0, 5.0, 30.0])  # YT_AI_RETRY_DELAYS_S
    call_timeout_s: float = Field(default=8.0, gt=0)  # YT_AI_CALL_TIMEOUT_S: one model call
    precheck_max_output_tokens: int = Field(default=512, ge=1)  # YT_AI_PRECHECK_MAX_OUTPUT_TOKENS
    summary_max_output_tokens: int = Field(default=512, ge=1)  # YT_AI_SUMMARY_MAX_OUTPUT_TOKENS
    item_max_chars: int = Field(default=2000, ge=1)  # YT_AI_ITEM_MAX_CHARS: cap per untrusted text item
    input_max_chars: int = Field(default=12000, ge=1)  # YT_AI_INPUT_MAX_CHARS: cap for all untrusted text of a task
    daily_budget_precheck: int = Field(default=500_000, ge=0)  # YT_AI_DAILY_BUDGET_PRECHECK: tokens in+out per day
    daily_budget_summary: int = Field(default=500_000, ge=0)  # YT_AI_DAILY_BUDGET_SUMMARY: tokens in+out per day
    # FR-PL-6 "AI 帮我判断" (synchronous HTTP, yt_ai/judge.py). The Go server calls this route with a 3 s client
    # timeout (api/ai-service.openapi.yaml, CI-D-004 (1)): our own limit must end first so `timeout` still arrives.
    judge_timeout_s: float = Field(default=2.5, gt=0, lt=3)  # YT_AI_JUDGE_TIMEOUT_S: call + repair, wall time
    judge_max_output_tokens: int = Field(default=256, ge=1)  # YT_AI_JUDGE_MAX_OUTPUT_TOKENS
    daily_budget_judge: int = Field(default=500_000, ge=0)  # YT_AI_DAILY_BUDGET_JUDGE: tokens in+out per day
    judge_cache_ttl_s: float = Field(default=86_400.0, ge=0, le=604_800)  # YT_AI_JUDGE_CACHE_TTL_S: 24 h; 0 = off
    judge_cache_size: int = Field(default=10_000, ge=0)  # YT_AI_JUDGE_CACHE_SIZE: entries; 0 = no cache
    # Search (architecture §10.4; PR 4). Used by the verify agent (FR-BT-11, `search` tool).
    search_primary: str = "fake"  # YT_AI_SEARCH_PRIMARY: fake | tavily | serper (production: tavily)
    search_fallback: str = ""  # YT_AI_SEARCH_FALLBACK: "" (none) | fake | tavily | serper (production: serper)
    tavily_api_key: str = Field(default="", repr=False)  # YT_AI_TAVILY_API_KEY
    serper_api_key: str = Field(default="", repr=False)  # YT_AI_SERPER_API_KEY
    search_max_per_task: int = Field(default=5, ge=1, le=50)  # YT_AI_SEARCH_MAX_PER_TASK
    search_max_results: int = Field(default=5, ge=1, le=20)  # YT_AI_SEARCH_MAX_RESULTS: hits per search
    search_timeout_s: float = Field(default=8.0, gt=0, le=60)  # YT_AI_SEARCH_TIMEOUT_S: one search call
    search_cache_ttl_s: float = Field(
        default=86_400.0, ge=0, le=604_800
    )  # YT_AI_SEARCH_CACHE_TTL_S: 24 h; 0 = no cache
    search_cache_size: int = Field(default=1000, ge=0)  # YT_AI_SEARCH_CACHE_SIZE: entries; 0 = no cache
    # FR-BT-11 the AI verifier (yt_ai/tasks/verify.py): the limits of one run; `process.stopped_by` names the one that
    # ended it. Searches per run are YT_AI_SEARCH_MAX_PER_TASK above. Placeholders for the owner.
    verify_max_steps: int = Field(default=8, ge=2, le=30)  # YT_AI_VERIFY_MAX_STEPS: model steps (repairs not counted)
    verify_max_pages: int = Field(default=6, ge=1, le=30)  # YT_AI_VERIFY_MAX_PAGES: read_page calls per run
    verify_max_tokens: int = Field(default=120_000, ge=1)  # YT_AI_VERIFY_MAX_TOKENS: tokens in+out per run
    verify_max_wall_s: float = Field(default=180.0, gt=0, le=1800)  # YT_AI_VERIFY_MAX_WALL_S: wall time per run
    verify_max_output_tokens: int = Field(default=1024, ge=1)  # YT_AI_VERIFY_MAX_OUTPUT_TOKENS: per model call
    verify_page_chars: int = Field(default=6000, ge=500, le=50_000)  # YT_AI_VERIFY_PAGE_CHARS: page text shown
    verify_input_max_chars: int = Field(default=40_000, ge=2000)  # YT_AI_VERIFY_INPUT_MAX_CHARS: all tool results
    daily_budget_verify: int = Field(default=2_000_000, ge=0)  # YT_AI_DAILY_BUDGET_VERIFY: tokens in+out per day
    # YT_AI_VERIFY_ENGINE: the verifier's loop, `own` (default, production) or `langgraph` (the comparison of
    # docs/deferred.md row 43; needs the optional extra `langgraph`, checked at start by yt_ai/harness/engines.py)
    verify_engine: str = "own"
    # read_page (yt_ai/pages.py): public http(s) addresses only, checked again after every redirect.
    page_timeout_s: float = Field(default=8.0, gt=0, le=60)  # YT_AI_PAGE_TIMEOUT_S: one page, all redirects
    page_max_bytes: int = Field(default=2_000_000, ge=10_000, le=20_000_000)  # YT_AI_PAGE_MAX_BYTES: body cap

    @field_validator("ns")
    @classmethod
    def _ns(cls, v: str) -> str:
        if v and not NS_RE.match(v):
            raise ValueError("YT_NS must match [a-z][a-z0-9]{1,15}")
        return v

    @field_validator("content_base_url")
    @classmethod
    def _content_url(cls, v: str) -> str:
        if v and not re.match(r"^https?://[^/?#@\s]+(/[^?#\s]*)?$", v):
            raise ValueError("YT_AI_CONTENT_BASE_URL must be an http(s) URL without query, fragment or credentials")
        return v

    @field_validator("verify_engine")
    @classmethod
    def _verify_engine(cls, v: str) -> str:
        if v not in ("own", "langgraph"):
            raise ValueError("YT_AI_VERIFY_ENGINE must be own or langgraph")
        return v

    @field_validator("provider")
    @classmethod
    def _provider(cls, v: str) -> str:
        if v not in ("fake", "qwen", "anthropic"):
            raise ValueError("YT_AI_PROVIDER must be fake, qwen or anthropic")
        return v

    @field_validator("search_primary", "search_fallback")
    @classmethod
    def _search(cls, v: str, info: ValidationInfo) -> str:
        allowed = ("fake", "tavily", "serper") + (("",) if info.field_name == "search_fallback" else ())
        if v not in allowed:
            raise ValueError("YT_AI_SEARCH_PRIMARY/YT_AI_SEARCH_FALLBACK must be fake, tavily or serper")
        return v

    @field_validator("retry_delays_s")
    @classmethod
    def _delays(cls, v: list[float]) -> list[float]:
        if not v or len(v) > 10 or any(d < 0 or d > 600 for d in v):
            raise ValueError("YT_AI_RETRY_DELAYS_S must be 1 to 10 delays between 0 and 600 seconds")
        return v

    def task_models(self) -> dict[str, str]:
        """`CompletionRequest.task` -> the model set for that task alone (non-empty overrides only)."""
        own = {task: getattr(self, field) for task, _, field in _TASK_MODELS}
        return {task: str(m) for task, m in own.items() if m}

    def model_for(self, task: str) -> str:
        """The model a call of `task` uses: its own variable, else YT_AI_MODEL."""
        return self.task_models().get(task) or self.model

    @model_validator(mode="after")
    def _caps(self) -> Settings:
        if self.input_max_chars < self.item_max_chars:
            raise ValueError("YT_AI_INPUT_MAX_CHARS must be at least YT_AI_ITEM_MAX_CHARS")
        if self.verify_input_max_chars < self.verify_page_chars:
            raise ValueError("YT_AI_VERIFY_INPUT_MAX_CHARS must be at least YT_AI_VERIFY_PAGE_CHARS")
        if self.search_fallback and self.search_fallback == self.search_primary:
            raise ValueError("YT_AI_SEARCH_FALLBACK must differ from YT_AI_SEARCH_PRIMARY")
        return self


def _int(e: Mapping[str, str], name: str, default: int) -> int:
    raw = e.get(name, "").strip()
    if not raw:
        return default
    try:
        return int(raw)
    except ValueError:
        raise ValueError(f"{name} must be an integer") from None


def _float(e: Mapping[str, str], name: str, default: float) -> float:
    raw = e.get(name, "").strip()
    if not raw:
        return default
    try:
        return float(raw)
    except ValueError:
        raise ValueError(f"{name} must be a number") from None


def _floats(e: Mapping[str, str], name: str, default: list[float]) -> list[float]:
    raw = e.get(name, "").strip()
    if not raw:
        return list(default)
    try:
        return [float(x) for x in raw.split(",")]
    except ValueError:
        raise ValueError(f"{name} must be a comma-separated list of numbers") from None


def load(env: Mapping[str, str] | None = None) -> Settings:
    e = os.environ if env is None else env
    brokers = [b.strip() for b in e.get("YT_KAFKA_BROKERS", "localhost:9092").split(",") if b.strip()]
    return Settings(
        ns=e.get("YT_NS", ""),
        internal_token=e.get("AI_SERVICE_TOKEN", ""),
        content_base_url=e.get("YT_AI_CONTENT_BASE_URL", "http://server:8080").strip(),
        provider=e.get("YT_AI_PROVIDER", "fake"),
        deploy_env=e.get("YT_ENV", "prod"),
        model=e.get("YT_AI_MODEL", ""),
        model_precheck=e.get("YT_AI_MODEL_PRECHECK", "").strip(),
        model_summary=e.get("YT_AI_MODEL_SUMMARY", "").strip(),
        model_judge=e.get("YT_AI_MODEL_JUDGE", "").strip(),
        model_verify=e.get("YT_AI_MODEL_VERIFY", "").strip(),
        qwen_api_key=e.get("YT_AI_QWEN_API_KEY", ""),
        qwen_base_url=e.get("YT_AI_QWEN_BASE_URL", ""),
        anthropic_api_key=e.get("YT_AI_ANTHROPIC_API_KEY", ""),
        kafka_brokers=brokers,
        consumer_enabled=e.get("YT_AI_CONSUMER_ENABLED", "true").lower() in ("1", "true", "yes"),
        schema_dir=Path(e.get("YT_EVENTS_SCHEMA_DIR", str(_DEFAULT_SCHEMAS))),
        log_level=e.get("YT_LOG_LEVEL", "info"),
        workers=_int(e, "YT_AI_WORKERS", 4),
        retry_delays_s=_floats(e, "YT_AI_RETRY_DELAYS_S", [1.0, 5.0, 30.0]),
        call_timeout_s=_float(e, "YT_AI_CALL_TIMEOUT_S", 8.0),
        precheck_max_output_tokens=_int(e, "YT_AI_PRECHECK_MAX_OUTPUT_TOKENS", 512),
        summary_max_output_tokens=_int(e, "YT_AI_SUMMARY_MAX_OUTPUT_TOKENS", 512),
        item_max_chars=_int(e, "YT_AI_ITEM_MAX_CHARS", 2000),
        input_max_chars=_int(e, "YT_AI_INPUT_MAX_CHARS", 12000),
        daily_budget_precheck=_int(e, "YT_AI_DAILY_BUDGET_PRECHECK", 500_000),
        daily_budget_summary=_int(e, "YT_AI_DAILY_BUDGET_SUMMARY", 500_000),
        judge_timeout_s=_float(e, "YT_AI_JUDGE_TIMEOUT_S", 2.5),
        judge_max_output_tokens=_int(e, "YT_AI_JUDGE_MAX_OUTPUT_TOKENS", 256),
        daily_budget_judge=_int(e, "YT_AI_DAILY_BUDGET_JUDGE", 500_000),
        judge_cache_ttl_s=_float(e, "YT_AI_JUDGE_CACHE_TTL_S", 86_400.0),
        judge_cache_size=_int(e, "YT_AI_JUDGE_CACHE_SIZE", 10_000),
        search_primary=e.get("YT_AI_SEARCH_PRIMARY", "fake").strip(),
        search_fallback=e.get("YT_AI_SEARCH_FALLBACK", "").strip(),
        # Stripped: a blank key must read as "not configured" (straight to the fallback), and a trailing newline
        # from a secret file would make an invalid header.
        tavily_api_key=e.get("YT_AI_TAVILY_API_KEY", "").strip(),
        serper_api_key=e.get("YT_AI_SERPER_API_KEY", "").strip(),
        search_max_per_task=_int(e, "YT_AI_SEARCH_MAX_PER_TASK", 5),
        search_max_results=_int(e, "YT_AI_SEARCH_MAX_RESULTS", 5),
        search_timeout_s=_float(e, "YT_AI_SEARCH_TIMEOUT_S", 8.0),
        search_cache_ttl_s=_float(e, "YT_AI_SEARCH_CACHE_TTL_S", 86_400.0),
        search_cache_size=_int(e, "YT_AI_SEARCH_CACHE_SIZE", 1000),
        verify_max_steps=_int(e, "YT_AI_VERIFY_MAX_STEPS", 8),
        verify_max_pages=_int(e, "YT_AI_VERIFY_MAX_PAGES", 6),
        verify_max_tokens=_int(e, "YT_AI_VERIFY_MAX_TOKENS", 120_000),
        verify_max_wall_s=_float(e, "YT_AI_VERIFY_MAX_WALL_S", 180.0),
        verify_max_output_tokens=_int(e, "YT_AI_VERIFY_MAX_OUTPUT_TOKENS", 1024),
        verify_page_chars=_int(e, "YT_AI_VERIFY_PAGE_CHARS", 6000),
        verify_input_max_chars=_int(e, "YT_AI_VERIFY_INPUT_MAX_CHARS", 40_000),
        daily_budget_verify=_int(e, "YT_AI_DAILY_BUDGET_VERIFY", 2_000_000),
        verify_engine=e.get("YT_AI_VERIFY_ENGINE", "own").strip() or "own",
        page_timeout_s=_float(e, "YT_AI_PAGE_TIMEOUT_S", 8.0),
        page_max_bytes=_int(e, "YT_AI_PAGE_MAX_BYTES", 2_000_000),
    )
