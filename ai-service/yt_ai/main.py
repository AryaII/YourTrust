"""FastAPI app (api/ai-service.openapi.yaml). Run: `uvicorn --factory yt_ai.main:app_from_env --port 8000`."""

from __future__ import annotations

import asyncio
import contextlib
import logging
from collections.abc import AsyncIterator
from typing import Annotated

import httpx
from fastapi import Depends, FastAPI
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field

from . import config, jsonlog
from .auth import require_internal_token
from .content import ContentSource, UnconfiguredContentSource
from .content_http import HttpContentSource
from .engine import Handler, TaskEngine
from .events import EventValidator
from .harness.engines import loop_class
from .judge import Candidate as JudgeCandidate
from .judge import JudgeInput, SameClaimJudge
from .pages import HttpPageReader, PageReader
from .pages import client as page_client
from .providers import FAKE_ANSWER_ENVS, MaskingProvider, Provider, from_settings
from .publisher import KafkaPublisher, Publisher
from .search import SearchRouter
from .search import from_settings as search_from_settings
from .tasks.precheck import handle_precheck
from .tasks.summary import handle_summary
from .tasks.verify import VerifyHandler

log = logging.getLogger(__name__)
ULID = r"^[0-9A-HJKMNP-TV-Z]{26}$"


class Candidate(BaseModel):
    id: Annotated[str, Field(pattern=ULID)]
    title: Annotated[str, Field(max_length=120)]
    evidence_digest: Annotated[str | None, Field(max_length=600)] = None


class JudgeRequest(BaseModel):
    url_hash: Annotated[str | None, Field(pattern=r"^[0-9a-f]{64}$")] = None
    title: Annotated[str, Field(max_length=200)]
    snippet: Annotated[str | None, Field(max_length=500)] = None
    candidates: Annotated[list[Candidate], Field(min_length=1, max_length=3)]


# Task handlers by event type. A type without a handler gets `ai.task_failed` UNSUPPORTED_TASK, never a silent drop.
# screen stays unsupported (P2). There is no HTTP route for summaries: they travel only over Kafka (E58). The verify
# handler (FR-BT-11) holds the search router and the page reader, so it is built per app in `verify_tools`.
HANDLERS: dict[str, Handler] = {
    "ai.precheck_requested": handle_precheck,
    "ai.summary_requested": handle_summary,
}


def verify_tools(s: config.Settings) -> tuple[SearchRouter, PageReader, httpx.AsyncClient | None]:
    """The verifier's search and page reader. A fake search can only find fake pages: with `YT_AI_SEARCH_PRIMARY=fake`
    the reader is the fake too (the dev corpus in dev/ci, nothing otherwise), and no page is ever fetched. With a real
    search the reader is `HttpPageReader` (public addresses only); the returned client is closed on shutdown."""
    if s.search_primary == "fake":
        from .devcorpus import dev_pages, dev_search  # dev/ci only
        from .pages import FakePageReader

        if s.deploy_env in FAKE_ANSWER_ENVS:
            router = SearchRouter(
                dev_search(), None, max_results=s.search_max_results, max_per_task=s.search_max_per_task
            )
            return router, dev_pages(), None
        return search_from_settings(s), FakePageReader(), None
    http = page_client()
    return search_from_settings(s), HttpPageReader(http, timeout_s=s.page_timeout_s, max_bytes=s.page_max_bytes), http


def create_app(
    settings: config.Settings | None = None,
    provider: Provider | None = None,
    content: ContentSource | None = None,
    publisher: Publisher | None = None,
) -> FastAPI:
    s = settings or config.load()
    validator = EventValidator(s.schema_dir)  # fails at start if the contract schemas are missing
    loop_class(s.verify_engine)  # fails at start when `langgraph` is selected without its optional extra

    @contextlib.asynccontextmanager
    async def lifespan(app: FastAPI) -> AsyncIterator[None]:
        stop = asyncio.Event()
        task: asyncio.Task[None] | None = None
        if s.consumer_enabled:
            task = asyncio.create_task(app.state.engine.supervise(stop))
        try:
            yield
            stop.set()
            if task is not None:
                with contextlib.suppress(Exception):
                    await asyncio.wait_for(task, timeout=10)
        finally:
            if http is not None:
                await http.aclose()  # after the engine (in-flight tasks may still read), and even when cancelled
            if page_http is not None:
                await page_http.aclose()
            if provider is None:  # the one from_settings made (its HTTP client); an injected one is the caller's
                await app.state.provider.aclose()

    app = FastAPI(title="YourTrust ai-service", version="0.1.0", lifespan=lifespan)
    app.state.settings = s
    # Every model call masks first (CI-O-011 (2)), an injected provider's too; masking twice changes nothing.
    app.state.provider = from_settings(s) if provider is None else MaskingProvider.around(provider)
    http: httpx.AsyncClient | None = None
    if content is None:
        if s.content_base_url and s.internal_token:
            http = httpx.AsyncClient(follow_redirects=False, trust_env=False)
            content = HttpContentSource(s.content_base_url, s.internal_token, http)
        else:
            # Fail closed: without both settings every read is an outage (retried, then INPUT_UNAVAILABLE + DLQ).
            log.warning("content source not configured: tasks will fail with INPUT_UNAVAILABLE")
            content = UnconfiguredContentSource()
    app.state.content = content
    app.state.judge = SameClaimJudge(s, app.state.provider)
    router, reader, page_http = verify_tools(s)
    app.state.engine = TaskEngine(
        s,
        validator,
        provider=app.state.provider,
        content=content,
        publisher=publisher or KafkaPublisher(s),
        handlers={**HANDLERS, "ai.verify_requested": VerifyHandler(router, reader)},
    )

    @app.get("/healthz")
    async def healthz() -> dict[str, bool]:
        return {"ok": True}

    @app.get("/readyz")
    async def readyz() -> JSONResponse:
        checks = {
            "provider": app.state.provider.ready(),
            "consumer": app.state.engine.running or not s.consumer_enabled,
        }
        ok = all(checks.values())
        return JSONResponse({"ok": ok, "checks": checks}, status_code=200 if ok else 503)

    @app.post("/v1/judge-same-claim", dependencies=[Depends(require_internal_token)])
    async def judge_same_claim(req: JudgeRequest) -> JSONResponse:
        # FR-PL-6, E15: advice only, never binds. Outcomes and rules: yt_ai/judge.py.
        ans = await app.state.judge.judge(
            JudgeInput(
                title=req.title,
                snippet=req.snippet,
                url_hash=req.url_hash,
                candidates=[JudgeCandidate(c.id, c.title, c.evidence_digest) for c in req.candidates],
            )
        )
        return JSONResponse(ans.body, status_code=ans.status)

    return app


def app_from_env() -> FastAPI:
    """Factory for `uvicorn --factory yt_ai.main:app_from_env`."""
    s = config.load()
    jsonlog.setup(s.log_level)
    return create_app(s)
