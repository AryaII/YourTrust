"""Process configuration from environment variables (AGENTS.md rule 8). Model names live here, never in code."""

from __future__ import annotations

import os
import re
from collections.abc import Mapping
from pathlib import Path

from pydantic import BaseModel, Field, field_validator

NS_RE = re.compile(r"^[a-z][a-z0-9]{1,15}$")
_DEFAULT_SCHEMAS = Path(__file__).resolve().parent.parent.parent / "events" / "schemas"


class Settings(BaseModel):
    """Every field maps to one variable in .env.example."""

    ns: str = ""  # YT_NS
    internal_token: str = Field(default="", repr=False)  # AI_SERVICE_TOKEN (api/ai-service.openapi.yaml)
    provider: str = "fake"  # YT_AI_PROVIDER: fake | qwen | anthropic
    model: str = ""  # YT_AI_MODEL: model id for the selected provider (owner sets it, CI-016)
    qwen_api_key: str = Field(default="", repr=False)  # YT_AI_QWEN_API_KEY
    qwen_base_url: str = ""  # YT_AI_QWEN_BASE_URL
    anthropic_api_key: str = Field(default="", repr=False)  # YT_AI_ANTHROPIC_API_KEY
    kafka_brokers: list[str] = Field(default_factory=lambda: ["localhost:9092"])  # YT_KAFKA_BROKERS
    consumer_enabled: bool = True  # YT_AI_CONSUMER_ENABLED
    schema_dir: Path = _DEFAULT_SCHEMAS  # YT_EVENTS_SCHEMA_DIR
    log_level: str = "info"  # YT_LOG_LEVEL

    @field_validator("ns")
    @classmethod
    def _ns(cls, v: str) -> str:
        if v and not NS_RE.match(v):
            raise ValueError("YT_NS must match [a-z][a-z0-9]{1,15}")
        return v

    @field_validator("provider")
    @classmethod
    def _provider(cls, v: str) -> str:
        if v not in ("fake", "qwen", "anthropic"):
            raise ValueError("YT_AI_PROVIDER must be fake, qwen or anthropic")
        return v


def load(env: Mapping[str, str] | None = None) -> Settings:
    e = os.environ if env is None else env
    brokers = [b.strip() for b in e.get("YT_KAFKA_BROKERS", "localhost:9092").split(",") if b.strip()]
    return Settings(
        ns=e.get("YT_NS", ""),
        internal_token=e.get("AI_SERVICE_TOKEN", ""),
        provider=e.get("YT_AI_PROVIDER", "fake"),
        model=e.get("YT_AI_MODEL", ""),
        qwen_api_key=e.get("YT_AI_QWEN_API_KEY", ""),
        qwen_base_url=e.get("YT_AI_QWEN_BASE_URL", ""),
        anthropic_api_key=e.get("YT_AI_ANTHROPIC_API_KEY", ""),
        kafka_brokers=brokers,
        consumer_enabled=e.get("YT_AI_CONSUMER_ENABLED", "true").lower() in ("1", "true", "yes"),
        schema_dir=Path(e.get("YT_EVENTS_SCHEMA_DIR", str(_DEFAULT_SCHEMAS))),
        log_level=e.get("YT_LOG_LEVEL", "info"),
    )
