"""The two verifier loops for parametrised tests (`docs/deferred.md` row 43): a test module that uses the fixture
`engine` (tests/conftest.py) runs each of its tests once per engine; `Kit` and `Toy` read `current` to build theirs.
`langgraph` is skipped where the optional extra is not installed (CI installs it)."""

from __future__ import annotations

import importlib.util

import pytest

HAS_LANGGRAPH = importlib.util.find_spec("langgraph") is not None
ENGINES = ["own", pytest.param("langgraph", marks=pytest.mark.skipif(not HAS_LANGGRAPH, reason="extra not installed"))]

current = "own"
