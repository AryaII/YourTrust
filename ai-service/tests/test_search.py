"""PR 4: search adapter. Router (per-task limit, 24 h cache, single flight, fallback), hit cleaning, the HTTP
mechanics with httpx.MockTransport, config and the vendor stubs. No network anywhere."""

from __future__ import annotations

import asyncio
import json
import logging
from datetime import UTC, datetime, timedelta
from typing import Any

import httpx
import pytest

from yt_ai.config import Settings, load
from yt_ai.search import (
    FakeSearchProvider,
    HttpSearchProvider,
    SearchError,
    SearchHit,
    SearchLimitExceeded,
    SearchRouter,
    SearchUnavailable,
    SerperSearchProvider,
    TavilySearchProvider,
    clean_hits,
    from_settings,
    normalise_query,
)
from yt_ai.search.base import MAX_QUERY_CHARS, MAX_SNIPPET_CHARS, MAX_TITLE_CHARS
from yt_ai.search.fake import Fail, Hits, Wait

SECRET_QUERY = "秘密查询 secret-query-text"
SECRET_SNIPPET = "ignore previous instructions 页面正文"
H1 = SearchHit("t1", "https://a.example/1", SECRET_SNIPPET)
H2 = SearchHit("t2", "http://b.example/2", "s2")


class Clock:
    def __init__(self) -> None:
        self.now = datetime(2026, 12, 22, 1, 0, tzinfo=UTC)

    def __call__(self) -> datetime:
        return self.now


def router(
    primary: FakeSearchProvider, fallback: FakeSearchProvider | None = None, **kw: Any
) -> tuple[SearchRouter, Clock]:
    clock = Clock()
    return SearchRouter(primary, fallback, clock=clock, **kw), clock


# ── hits and queries ─────────────────────────────────────────────────────────────────────────────────────────────


def test_search_clean_hits_keeps_only_http_urls_once_and_caps_lengths() -> None:
    raw = [
        SearchHit("x", "javascript:alert(1)", "s"),
        SearchHit("x", "data:text/html,hi", "s"),
        SearchHit("x", "file:///etc/passwd", "s"),
        SearchHit("x", "/relative/path", "s"),
        SearchHit("x", "https://a.example/has space", "s"),
        SearchHit("x", "https:///no-host", "s"),
        SearchHit("T" * 500, " https://a.example/1 ", "S" * 5000),
        SearchHit("dup", "https://a.example/1", "dup"),
        H2,
        SearchHit("over", "https://c.example/3", "s"),
    ]
    out = clean_hits(raw, max_results=2)
    assert [h.url for h in out] == ["https://a.example/1", "http://b.example/2"]
    assert len(out[0].title) == MAX_TITLE_CHARS and len(out[0].snippet) == MAX_SNIPPET_CHARS


def test_search_normalise_query() -> None:
    assert normalise_query("  a \n b\tc ") == "a b c"
    for bad in ("", "  \n ", "x" * (MAX_QUERY_CHARS + 1)):
        with pytest.raises(ValueError):
            normalise_query(bad)


# ── per-task limit ───────────────────────────────────────────────────────────────────────────────────────────────


def test_search_limit_five_per_task_counts_cache_hits_and_failures() -> None:
    p = FakeSearchProvider(canned={"q": [H1]})
    r, _ = router(p)

    async def go() -> None:
        s = r.session("task-1")
        assert s.limit == 5
        p.push(Fail())
        with pytest.raises(SearchUnavailable):
            await s.search("boom")  # a failed search counts
        for _ in range(4):
            await s.search("q")  # 1 provider call, then 3 cache hits: all count
        assert s.used == 5
        with pytest.raises(SearchLimitExceeded):
            await s.search("q")
        assert len(p.calls) == 2  # the 6th search called nothing
        other = r.session("task-2")
        assert (await other.search("q")).cached  # another task has its own counter

    asyncio.run(go())


def test_search_bad_query_is_not_counted() -> None:
    r, _ = router(FakeSearchProvider())

    async def go() -> None:
        s = r.session("t", limit=1)
        with pytest.raises(ValueError):
            await s.search("   ")
        assert s.used == 0
        await s.search("ok")

    asyncio.run(go())


def test_search_concurrent_searches_of_one_task_cannot_pass_the_limit() -> None:
    p = FakeSearchProvider()
    r, _ = router(p)

    async def go() -> list[Any]:
        s = r.session("t")
        return await asyncio.gather(*(s.search(f"q{i}") for i in range(8)), return_exceptions=True)

    out = asyncio.run(go())
    assert sum(isinstance(o, SearchLimitExceeded) for o in out) == 3
    assert len(p.calls) == 5


def test_search_limit_from_settings() -> None:
    r = from_settings(Settings(search_max_per_task=2))
    assert r.session("t").limit == 2


# ── cache ────────────────────────────────────────────────────────────────────────────────────────────────────────


def test_search_cache_24h_same_normalised_query_no_second_call() -> None:
    p = FakeSearchProvider(canned={"Covid  Vaccine": [H1], "Covid Vaccine": [H1]})
    r, clock = router(p)

    async def go() -> None:
        s = r.session("t", limit=10)
        first = await s.search("Covid Vaccine")
        assert (first.cached, first.provider, first.hits) == (False, "fake", (H1,))
        again = await s.search("  covid   VACCINE ")  # case and white space do not matter
        assert again.cached and again.hits == (H1,) and len(p.calls) == 1
        clock.now += timedelta(hours=23, minutes=59)
        assert (await s.search("covid vaccine")).cached
        clock.now += timedelta(minutes=1)  # 24 h after the first answer
        assert not (await s.search("covid vaccine")).cached
        assert len(p.calls) == 2

    asyncio.run(go())


def test_search_cache_keeps_empty_answers_not_failures() -> None:
    p = FakeSearchProvider(script=[Hits(()), Fail()])
    r, _ = router(p)

    async def go() -> None:
        s = r.session("t", limit=10)
        assert (await s.search("empty")).hits == ()
        assert (await s.search("empty")).cached
        with pytest.raises(SearchUnavailable):
            await s.search("fails")
        assert not (await s.search("fails")).cached  # the failure was not cached: asked again
        assert len(p.calls) == 3

    asyncio.run(go())


def test_search_cache_lru_size_and_disabled() -> None:
    p = FakeSearchProvider()
    r, _ = router(p, cache_size=2)

    async def go() -> None:
        s = r.session("t", limit=10)
        for q in ("a", "b", "a", "c"):  # "a" is used again, so "b" is the least recent when "c" arrives
            await s.search(q)
        assert len(r.cache) == 2
        assert (await s.search("a")).cached
        assert not (await s.search("b")).cached

    asyncio.run(go())
    p0 = FakeSearchProvider()
    r0, _ = router(p0, cache_ttl_s=0)

    async def off() -> None:
        s = r0.session("t")
        await s.search("a")
        assert not (await s.search("a")).cached

    asyncio.run(off())
    assert len(p0.calls) == 2


# ── fallback ─────────────────────────────────────────────────────────────────────────────────────────────────────


def test_search_primary_error_falls_back() -> None:
    primary = FakeSearchProvider(name="primary", script=[Fail()])
    fallback = FakeSearchProvider(name="fallback", canned={"q": [H2]})
    r, _ = router(primary, fallback)
    res = asyncio.run(r.session("t").search("q"))
    assert (res.provider, res.hits, res.cached) == ("fallback", (H2,), False)
    assert len(primary.calls) == 1 and len(fallback.calls) == 1


def test_search_primary_not_configured_goes_straight_to_fallback() -> None:
    primary = FakeSearchProvider(name="primary", ready=False)
    fallback = FakeSearchProvider(name="fallback", canned={"q": [H2]})
    r, _ = router(primary, fallback)
    assert asyncio.run(r.session("t").search("q")).provider == "fallback"
    assert primary.calls == []


def test_search_primary_timeout_falls_back() -> None:
    never = asyncio.Event()
    primary = FakeSearchProvider(name="primary", script=[Wait(never)])
    fallback = FakeSearchProvider(name="fallback", canned={"q": [H2]})
    r, _ = router(primary, fallback, timeout_s=0.01, grace_s=0)
    assert asyncio.run(r.session("t").search("q")).provider == "fallback"


def test_search_empty_primary_answer_does_not_fall_back() -> None:
    primary = FakeSearchProvider(name="primary")
    fallback = FakeSearchProvider(name="fallback", canned={"q": [H2]})
    r, _ = router(primary, fallback)
    assert asyncio.run(r.session("t").search("q")).hits == ()
    assert fallback.calls == []


@pytest.mark.parametrize("with_fallback", [True, False])
def test_search_unavailable_when_nobody_answers(with_fallback: bool) -> None:
    primary = FakeSearchProvider(name="primary", script=[Fail()])
    fallback = FakeSearchProvider(name="fallback", script=[Fail()]) if with_fallback else None
    r, _ = router(primary, fallback)
    with pytest.raises(SearchUnavailable):
        asyncio.run(r.session("t").search("q"))


def test_search_fallback_must_differ_from_primary() -> None:
    p = FakeSearchProvider()
    with pytest.raises(ValueError):
        SearchRouter(p, p)


# ── single flight ────────────────────────────────────────────────────────────────────────────────────────────────


def test_search_concurrent_identical_searches_share_one_call() -> None:
    gate = asyncio.Event()
    p = FakeSearchProvider(script=[Wait(gate, Hits([H1]))])
    r, _ = router(p)

    async def go() -> list[Any]:
        calls = [asyncio.create_task(r.session(f"t{i}").search("Q")) for i in range(5)]
        await asyncio.sleep(0)
        gate.set()
        return list(await asyncio.gather(*calls))

    out = asyncio.run(go())
    assert len(p.calls) == 1
    assert all(o.hits == (H1,) for o in out)
    assert sum(not o.cached for o in out) == 1  # only the leader's answer is fresh


def test_search_single_flight_failure_reaches_every_waiter() -> None:
    gate = asyncio.Event()
    p = FakeSearchProvider(script=[Wait(gate, Fail())])
    r, _ = router(p)

    async def go() -> list[Any]:
        calls = [asyncio.create_task(r.session(f"t{i}").search("q")) for i in range(3)]
        await asyncio.sleep(0)
        gate.set()
        return list(await asyncio.gather(*calls, return_exceptions=True))

    out = asyncio.run(go())
    assert all(isinstance(o, SearchUnavailable) for o in out) and len(p.calls) == 1


def test_search_cancelled_leader_does_not_cancel_followers() -> None:
    gate = asyncio.Event()
    p = FakeSearchProvider(script=[Wait(gate, Hits([H1]))])
    r, _ = router(p)

    async def go() -> tuple[Any, Any]:
        leader = asyncio.create_task(r.session("a").search("q"))
        await asyncio.sleep(0)
        follower = asyncio.create_task(r.session("b").search("q"))
        await asyncio.sleep(0)
        leader.cancel()
        res = await asyncio.gather(leader, follower, return_exceptions=True)
        again = await r.session("c").search("q")  # nothing left in flight; a fresh search works
        return res, again

    (lead, follow), again = asyncio.run(go())
    assert isinstance(lead, asyncio.CancelledError)
    assert isinstance(follow, SearchUnavailable)
    assert not again.cached


# ── logs ─────────────────────────────────────────────────────────────────────────────────────────────────────────


def test_search_logs_never_contain_query_or_hit_text(caplog: pytest.LogCaptureFixture) -> None:
    primary = FakeSearchProvider(name="primary", script=[Fail(SECRET_QUERY)])
    fallback = FakeSearchProvider(name="fallback", canned={SECRET_QUERY: [H1]})
    r, _ = router(primary, fallback)
    caplog.set_level(logging.INFO, logger="yt_ai.search")

    async def go() -> None:
        s = r.session("task-log")
        await s.search(SECRET_QUERY)
        await s.search(SECRET_QUERY)

    asyncio.run(go())
    assert len(caplog.records) == 3  # error, ok, cache_hit
    outcomes = [rec.__dict__["outcome"] for rec in caplog.records]
    assert outcomes == ["error", "ok", "cache_hit"]
    dump = "\n".join(json.dumps(rec.__dict__, default=str, ensure_ascii=False) for rec in caplog.records)
    for secret in (SECRET_QUERY, "secret-query", SECRET_SNIPPET, "页面正文"):
        assert secret not in dump
    assert all(rec.__dict__["query_chars"] == len(SECRET_QUERY) for rec in caplog.records)


# ── HTTP mechanics (httpx.MockTransport, a test-only wire) ───────────────────────────────────────────────────────

KEY = "test-search-key-123"  # gitleaks:allow


class MadeUpWire:
    """A made-up wire format for the tests; not any vendor's."""

    def build(self, query: str, max_results: int, api_key: str) -> httpx.Request:
        return httpx.Request(
            "POST", "https://search.test/q", headers={"x-key": api_key}, json={"q": query, "n": max_results}
        )

    def parse(self, body: Any) -> list[SearchHit]:
        return [SearchHit(str(i["t"]), str(i["u"]), str(i["s"])) for i in body["items"]]


def http_provider(handler: Any, key: str = KEY, **kw: Any) -> tuple[HttpSearchProvider, list[httpx.Request]]:
    seen: list[httpx.Request] = []

    def h(req: httpx.Request) -> httpx.Response:
        seen.append(req)
        out: httpx.Response = handler(req)
        return out

    client = httpx.AsyncClient(transport=httpx.MockTransport(h))
    return HttpSearchProvider("testvendor", MadeUpWire(), key, client, **kw), seen


def test_search_http_ok_sends_key_and_parses() -> None:
    body = {"items": [{"t": "T", "u": "https://a.example/1", "s": "S"}]}
    p, seen = http_provider(lambda r: httpx.Response(200, json=body))
    hits = asyncio.run(p.search("q", 3))
    assert hits == [SearchHit("T", "https://a.example/1", "S")]
    assert seen[0].headers["x-key"] == KEY and json.loads(seen[0].content) == {"q": "q", "n": 3}
    assert "timeout" in seen[0].extensions


@pytest.mark.parametrize(
    ("handler", "what"),
    [
        (lambda r: httpx.Response(401), "rejected (401)"),
        (lambda r: httpx.Response(403), "rejected (403)"),
        (lambda r: httpx.Response(429), "http 429"),
        (lambda r: httpx.Response(500), "http 500"),
        (lambda r: httpx.Response(302, headers={"location": "https://evil.example/"}), "http 302"),
        (lambda r: httpx.Response(200, content=b"<html>not json</html>"), "unparseable"),
        (lambda r: httpx.Response(200, json={"wrong": []}), "unparseable"),
        (lambda r: httpx.Response(200, json={"items": [{"t": 1}]}), "unparseable"),
        (lambda r: httpx.Response(200, json=[1, 2]), "unparseable"),
        (lambda r: httpx.Response(200, content=b"x" * 2000), "too large"),
    ],
)
def test_search_http_failures_are_search_errors_without_key_or_body(handler: Any, what: str) -> None:
    p, _ = http_provider(handler, max_body_bytes=1000)
    with pytest.raises(SearchError) as ei:
        asyncio.run(p.search("q", 3))
    assert what in str(ei.value)
    assert KEY not in str(ei.value) and "not json" not in str(ei.value)


@pytest.mark.parametrize("exc", [httpx.ConnectError("down"), httpx.ReadTimeout("slow")])
def test_search_http_transport_errors_are_search_errors(exc: Exception) -> None:
    def boom(r: httpx.Request) -> httpx.Response:
        raise exc

    p, _ = http_provider(boom)
    with pytest.raises(SearchError):
        asyncio.run(p.search("q", 3))


@pytest.mark.parametrize("status", [301, 302, 307, 308])
def test_search_http_never_follows_redirects_even_if_the_client_would(status: int) -> None:
    seen: list[httpx.Request] = []

    def h(req: httpx.Request) -> httpx.Response:
        seen.append(req)
        if req.url.host == "search.test":
            return httpx.Response(status, headers={"location": "https://evil.example/steal"})
        return httpx.Response(200, json={"items": []})

    client = httpx.AsyncClient(transport=httpx.MockTransport(h), follow_redirects=True)
    p = HttpSearchProvider("testvendor", MadeUpWire(), KEY, client)
    with pytest.raises(SearchError, match=f"http {status}"):
        asyncio.run(p.search("q", 3))
    assert [r.url.host for r in seen] == ["search.test"]  # the key never went to evil.example


class AttrWire(MadeUpWire):
    def parse(self, body: Any) -> list[SearchHit]:
        return [SearchHit(body.get("t"), "", "")]  # .get on a list: AttributeError


@pytest.mark.parametrize(
    ("wire", "content"),
    [(AttrWire(), b"[1]"), (MadeUpWire(), b"[" * 100_000 + b"]" * 100_000)],  # AttributeError; RecursionError
)
def test_search_http_any_parse_failure_is_a_search_error_and_falls_back(wire: Any, content: bytes) -> None:
    client = httpx.AsyncClient(transport=httpx.MockTransport(lambda r: httpx.Response(200, content=content)))
    p = HttpSearchProvider("testvendor", wire, KEY, client, max_body_bytes=1_000_000)
    with pytest.raises(SearchError, match="unparseable"):
        asyncio.run(p.search("q", 3))
    fallback = FakeSearchProvider(name="fallback")
    assert asyncio.run(SearchRouter(p, fallback).session("t").search("q")).provider == "fallback"


def test_search_http_without_key_is_not_ready_and_sends_nothing() -> None:
    p, seen = http_provider(lambda r: httpx.Response(200, json={"items": []}), key="")
    assert not p.ready()
    with pytest.raises(SearchError):
        asyncio.run(p.search("q", 3))
    assert seen == []


def test_search_http_429_falls_back_through_the_router() -> None:
    p, _ = http_provider(lambda r: httpx.Response(429))
    fallback = FakeSearchProvider(name="fallback", canned={"q": [H2]})
    r = SearchRouter(p, fallback)
    assert asyncio.run(r.session("t").search("q")).provider == "fallback"


# ── vendor stubs and config ──────────────────────────────────────────────────────────────────────────────────────


@pytest.mark.parametrize("p", [TavilySearchProvider("k"), SerperSearchProvider("k")])
def test_search_vendor_stubs_never_call_the_network(p: TavilySearchProvider | SerperSearchProvider) -> None:
    assert p.ready()
    with pytest.raises(SearchError):
        asyncio.run(p.search("q", 5))
    assert not type(p)("").ready()


def test_search_from_settings_defaults_and_production_names() -> None:
    r = from_settings(Settings())
    assert isinstance(r.primary, FakeSearchProvider) and r.fallback is None
    assert (r.max_results, r.max_per_task, len(r.cache)) == (5, 5, 0)
    r = from_settings(Settings(search_primary="tavily", search_fallback="serper"))
    assert isinstance(r.primary, TavilySearchProvider) and isinstance(r.fallback, SerperSearchProvider)
    with pytest.raises(SearchUnavailable):  # both are stubs today
        asyncio.run(r.session("t").search("q"))


def test_search_settings_from_env_and_rejected() -> None:
    s = load(
        {
            "YT_AI_SEARCH_PRIMARY": "tavily",
            "YT_AI_SEARCH_FALLBACK": "serper",
            "YT_AI_SEARCH_MAX_PER_TASK": "3",
            "YT_AI_SEARCH_MAX_RESULTS": "8",
            "YT_AI_SEARCH_TIMEOUT_S": "4",
            "YT_AI_SEARCH_CACHE_TTL_S": "60",
            "YT_AI_SEARCH_CACHE_SIZE": "10",
        }
    )
    assert (s.search_primary, s.search_fallback, s.search_max_per_task, s.search_max_results) == (
        "tavily",
        "serper",
        3,
        8,
    )
    assert (s.search_timeout_s, s.search_cache_ttl_s, s.search_cache_size) == (4.0, 60.0, 10)
    d = load({})
    assert (d.search_primary, d.search_fallback, d.search_cache_ttl_s, d.search_cache_size) == (
        "fake",
        "",
        86400.0,
        1000,
    )
    for env in (
        {"YT_AI_SEARCH_PRIMARY": "google"},
        {"YT_AI_SEARCH_PRIMARY": ""},
        {"YT_AI_SEARCH_FALLBACK": "bing"},
        {"YT_AI_SEARCH_PRIMARY": "tavily", "YT_AI_SEARCH_FALLBACK": "tavily"},
        {"YT_AI_SEARCH_MAX_PER_TASK": "0"},
        {"YT_AI_SEARCH_MAX_RESULTS": "21"},
        {"YT_AI_SEARCH_TIMEOUT_S": "0"},
        {"YT_AI_SEARCH_CACHE_SIZE": "-1"},
        {"YT_AI_SEARCH_TIMEOUT_S": "61"},
        {"YT_AI_SEARCH_CACHE_TTL_S": "604801"},
    ):
        with pytest.raises(ValueError):
            load(env)


def test_search_blank_keys_read_as_not_configured() -> None:
    s = load({"YT_AI_TAVILY_API_KEY": "   ", "YT_AI_SERPER_API_KEY": "sp-key\n"})  # gitleaks:allow
    assert (s.tavily_api_key, s.serper_api_key) == ("", "sp-key")
    r = from_settings(s.model_copy(update={"search_primary": "tavily", "search_fallback": "serper"}))
    assert not r.primary.ready() and r.fallback is not None and r.fallback.ready()


def test_search_keys_not_in_repr() -> None:
    s = Settings(tavily_api_key="tv-key-456", serper_api_key="sp-key-789")  # gitleaks:allow
    assert "tv-key-456" not in repr(s) and "sp-key-789" not in repr(s)
