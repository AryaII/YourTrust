from __future__ import annotations

import json
from pathlib import Path
from typing import Any

import pytest
from fastapi.testclient import TestClient

from yt_ai.config import Settings
from yt_ai.events import EventValidator
from yt_ai.main import create_app
from yt_ai.providers import FakeProvider

ROOT = Path(__file__).resolve().parents[2]
SCHEMAS = ROOT / "events" / "schemas"
TOKEN = "test-internal-token"


@pytest.fixture
def settings() -> Settings:
    return Settings(internal_token=TOKEN, consumer_enabled=False, schema_dir=SCHEMAS)


@pytest.fixture
def client(settings: Settings) -> TestClient:
    return TestClient(create_app(settings, provider=FakeProvider()))


@pytest.fixture(scope="session")
def validator() -> EventValidator:
    return EventValidator(SCHEMAS)


@pytest.fixture(scope="session")
def domain_examples() -> dict[str, Any]:
    with (ROOT / "events" / "examples" / "domain.examples.json").open(encoding="utf-8") as f:
        data: dict[str, Any] = json.load(f)
    return data
