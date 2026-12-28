"""FR-BT-11 `read_page` (yt_ai/pages.py): only public http(s) addresses, also after every redirect; the connection
goes to the checked address; bodies are capped; text is extracted without running anything. No network: the DNS
resolver and the HTTP transport are fakes."""

from __future__ import annotations

import asyncio
from collections.abc import Callable

import httpx
import pytest

from yt_ai import pages
from yt_ai.pages import FakePageReader, HttpPageReader, Page, PageError, html_to_text

PUBLIC = "93.184.216.34"
LONG = "这是一段足够长的正文，用来通过最少字数的检查。" * 12
HTML = f"<html><head><title>标题</title><script>alert('x')</script></head><body><p>{LONG}</p></body></html>"

Handler = Callable[[httpx.Request], httpx.Response]


def streamed(resp: httpx.Response) -> httpx.Response:
    """A mock answer as a real server sends it: a body stream not read yet (the reader uses `aiter_raw`)."""
    headers = [(k, v) for k, v in resp.headers.multi_items() if k.lower() != "content-length"]
    return httpx.Response(resp.status_code, headers=headers, stream=httpx.ByteStream(resp.content))


class Rig:
    def __init__(self, handler: Handler, dns: dict[str, list[str]] | None = None, **kw: float) -> None:
        self.requests: list[httpx.Request] = []
        self.lookups: list[str] = []
        self.dns = dns if dns is not None else {}

        def record(r: httpx.Request) -> httpx.Response:
            self.requests.append(r)
            return streamed(handler(r))

        async def resolve(host: str, port: int) -> list[str]:
            self.lookups.append(host)
            if host not in self.dns:
                raise OSError("no such host")
            return self.dns[host]

        self.http = pages.client(httpx.MockTransport(record))
        self.reader = HttpPageReader(self.http, resolve, **kw)  # type: ignore[arg-type]

    def read(self, url: str) -> Page:
        return asyncio.run(self.reader.read(url))

    def fails(self, url: str) -> PageError:
        with pytest.raises(PageError) as e:
            self.read(url)
        return e.value


def html(r: httpx.Request) -> httpx.Response:
    return httpx.Response(200, headers={"content-type": "text/html; charset=utf-8"}, text=HTML)


@pytest.mark.parametrize(
    "url,detail",
    [
        ("file:///etc/passwd", "scheme"),
        ("ftp://news.example/a", "scheme"),
        ("javascript:alert(1)", "scheme"),
        ("data:text/html,<p>x</p>", "scheme"),
        ("gopher://news.example/", "scheme"),
        ("http://user:pw@news.example/", "credentials"),
        ("http://news.example@127.0.0.1/", "credentials"),
        ("http://news.example:8080/", "port"),
        ("https://news.example:22/", "port"),
        ("http:///nohost", "host"),
        ("http://news.example/a b", "url"),
        ("http://news.example/\x00", "url"),
        ("https://news.example/" + "a" * 2100, "url"),
    ],
)
def test_fr_bt_11_read_page_refuses_bad_urls(url: str, detail: str) -> None:
    rig = Rig(html, {"news.example": [PUBLIC]})
    e = rig.fails(url)
    assert (e.reason, e.detail) == ("refused", detail)
    assert rig.requests == []


@pytest.mark.parametrize(
    "addr",
    [
        "127.0.0.1",
        "10.1.2.3",
        "172.16.0.5",
        "192.168.1.1",
        "169.254.169.254",  # cloud metadata
        "100.64.0.1",  # shared address space
        "0.0.0.0",  # noqa: S104 - an address that must be refused; nothing binds to it
        "224.0.0.1",
        "255.255.255.255",
        "::1",
        "fe80::1",
        "fc00::1",
        "::ffff:127.0.0.1",
        "::ffff:10.0.0.1",
        "::",
    ],
)
def test_fr_bt_11_read_page_refuses_private_loopback_and_link_local(addr: str) -> None:
    literal = f"[{addr}]" if ":" in addr else addr
    rig = Rig(html, {"inside.example": [addr]})
    assert rig.fails(f"http://{literal}/").reason == "refused"  # as a literal
    assert rig.fails("https://inside.example/").reason == "refused"  # behind a name
    assert rig.requests == []


def test_fr_bt_11_read_page_one_private_answer_refuses_the_host() -> None:
    rig = Rig(html, {"mixed.example": [PUBLIC, "10.0.0.7"]})
    assert rig.fails("https://mixed.example/").detail == "address"
    assert rig.requests == []


def test_fr_bt_11_read_page_numeric_host_is_resolved_and_checked() -> None:
    """`http://2130706433/` is 127.0.0.1 to a resolver; the answer is checked like any other."""
    rig = Rig(html, {"2130706433": ["127.0.0.1"]})
    assert rig.fails("http://2130706433/").reason == "refused"


def test_fr_bt_11_read_page_connects_to_the_checked_address() -> None:
    rig = Rig(html, {"news.example": [PUBLIC, "93.184.216.35"]})
    page = rig.read("https://News.Example/a/b?c=1#frag")
    [req] = rig.requests
    assert str(req.url) == f"https://{PUBLIC}/a/b?c=1"
    assert req.headers["host"] == "news.example"
    assert req.extensions["sni_hostname"] == "news.example"
    assert req.headers["connection"] == "close"
    assert (page.title, page.url, page.final_url) == ("标题", "https://News.Example/a/b?c=1#frag", page.url)
    assert "alert" not in page.text and LONG.strip() in page.text


def test_fr_bt_11_read_page_http_has_no_sni_and_keeps_the_port_in_host() -> None:
    rig = Rig(html, {"news.example": ["2606:4700::6810:84e5"]})
    rig.read("http://news.example:80/x")
    [req] = rig.requests
    assert req.url.host == "2606:4700::6810:84e5" and "sni_hostname" not in req.extensions
    assert req.headers["host"] == "news.example"


def test_fr_bt_11_read_page_redirect_to_private_is_refused_after_the_hop() -> None:
    def handler(r: httpx.Request) -> httpx.Response:
        return httpx.Response(302, headers={"location": "http://metadata.example/latest/"})

    rig = Rig(handler, {"news.example": [PUBLIC], "metadata.example": ["169.254.169.254"]})
    e = rig.fails("https://news.example/")
    assert (e.reason, e.detail) == ("refused", "address")
    assert [r.url.host for r in rig.requests] == [PUBLIC]  # the private address was never contacted
    assert rig.lookups == ["news.example", "metadata.example"]


@pytest.mark.parametrize("location", ["file:///etc/passwd", "http://127.0.0.1/", "http://news.example:6379/"])
def test_fr_bt_11_read_page_redirect_to_bad_url_is_refused(location: str) -> None:
    rig = Rig(lambda r: httpx.Response(301, headers={"location": location}), {"news.example": [PUBLIC]})
    assert rig.fails("https://news.example/").reason == "refused"
    assert len(rig.requests) == 1


def test_fr_bt_11_read_page_follows_a_relative_redirect_and_reports_the_final_url() -> None:
    def handler(r: httpx.Request) -> httpx.Response:
        if r.url.path == "/old":
            return httpx.Response(308, headers={"location": "/new"})
        return html(r)

    rig = Rig(handler, {"news.example": [PUBLIC]})
    page = rig.read("https://news.example/old")
    assert page.final_url == "https://news.example/new" and len(rig.requests) == 2


def test_fr_bt_11_read_page_too_many_redirects() -> None:
    rig = Rig(lambda r: httpx.Response(302, headers={"location": "/again"}), {"news.example": [PUBLIC]})
    assert (rig.fails("https://news.example/").detail, len(rig.requests)) == ("too_many_redirects", 4)


@pytest.mark.parametrize(
    "response,reason,detail",
    [
        (httpx.Response(404, text="nope"), "unreachable", "status_404"),
        (httpx.Response(500), "unreachable", "status_500"),
        (httpx.Response(302), "unreachable", "redirect_without_location"),
        (
            httpx.Response(200, headers={"content-type": "application/pdf"}, content=b"%PDF"),
            "low_quality",
            "content_type",
        ),
        (httpx.Response(200, headers={"content-type": "image/png"}, content=b"x"), "low_quality", "content_type"),
        (
            httpx.Response(200, headers={"content-type": "text/html"}, text="<p>短</p>"),
            "low_quality",
            "too_little_text",
        ),
    ],
)
def test_fr_bt_11_read_page_unusable_answers(response: httpx.Response, reason: str, detail: str) -> None:
    rig = Rig(lambda r: response, {"news.example": [PUBLIC]})
    e = rig.fails("https://news.example/")
    assert (e.reason, e.detail) == (reason, detail)


def test_fr_bt_11_read_page_dns_failure_and_transport_error_are_unreachable() -> None:
    assert Rig(html, {}).fails("https://nowhere.example/").detail == "dns"
    assert Rig(html, {"news.example": []}).fails("https://news.example/").detail == "dns"

    def boom(r: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("refused")

    assert Rig(boom, {"news.example": [PUBLIC]}).fails("https://news.example/").detail == "ConnectError"


def test_fr_bt_11_read_page_timeout_is_unreachable() -> None:
    async def slow(host: str, port: int) -> list[str]:
        await asyncio.sleep(1)
        return [PUBLIC]

    reader = HttpPageReader(pages.client(httpx.MockTransport(html)), slow, timeout_s=0.01)
    with pytest.raises(PageError) as e:
        asyncio.run(reader.read("https://news.example/"))
    assert (e.value.reason, e.value.detail) == ("unreachable", "timeout")


def test_fr_bt_11_read_page_body_is_capped_and_charset_decoded() -> None:
    big = ("<p>" + "长" * 5000 + "</p>").encode("gb18030")
    rig = Rig(
        lambda r: httpx.Response(200, headers={"content-type": "text/html; charset=gb18030"}, content=big),
        {"news.example": [PUBLIC]},
        max_bytes=10_000,
    )
    page = rig.read("https://news.example/")
    assert set(page.text) <= {"长", "\ufffd"} and 4000 <= len(page.text) <= 5000


def test_fr_bt_11_read_page_plain_text_and_unknown_charset() -> None:
    rig = Rig(
        lambda r: httpx.Response(200, headers={"content-type": "text/plain; charset=x-unknown"}, content=LONG.encode()),
        {"news.example": [PUBLIC]},
    )
    assert rig.read("https://news.example/").text == LONG


def test_fr_bt_11_read_page_never_stores_or_sends_cookies() -> None:
    def handler(r: httpx.Request) -> httpx.Response:
        resp = html(r)
        resp.headers["set-cookie"] = "sid=abc; Path=/"
        return resp

    rig = Rig(handler, {"news.example": [PUBLIC]})
    rig.read("https://news.example/one")
    rig.read("https://news.example/two")
    assert "cookie" not in rig.requests[1].headers and len(rig.http.cookies) == 0


def test_fr_bt_11_read_page_client_settings() -> None:
    c = pages.client()
    assert c.follow_redirects is False and c._trust_env is False
    asyncio.run(c.aclose())


def test_fr_bt_11_html_to_text_drops_non_text_and_survives_broken_markup() -> None:
    title, text = html_to_text(
        "<title>T</title><style>p{}</style><noscript>n</noscript><p>a&amp;b</p><div>c<svg><text>s</text></svg></div><p"
    )
    assert title == "T" and text == "a&b\nc"


def test_fr_bt_11_fake_reader_applies_the_same_address_rules() -> None:
    r = FakePageReader({"http://10.0.0.1/": Page("u", "u", "t", LONG)})
    for url in ("http://10.0.0.1/", "file:///x", "http://[::1]/"):
        with pytest.raises(PageError) as e:
            asyncio.run(r.read(url))
        assert e.value.reason == "refused"


# ── review findings (rule 10) ──────────────────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize("url", ["http://\u2603.com/", "http://news.example/\x7f"])
def test_fr_bt_11_read_page_urls_httpx_cannot_build_are_refused_not_a_crash(url: str) -> None:
    """Finding 1: a URL that passes urlsplit but not httpx (IDNA 2008, DEL) must be a PageError, never an exception
    that escapes the verify handler (it would rerun the whole run and dead-letter it)."""
    rig = Rig(html, {"news.example": [PUBLIC], "xn--n3h.com": [PUBLIC]})
    e = rig.fails(url)
    assert e.reason in ("refused", "unreachable")


def test_fr_bt_11_read_page_any_other_error_is_unreachable() -> None:
    def broken(r: httpx.Request) -> httpx.Response:
        raise ValueError("a bug somewhere below")

    e = Rig(broken, {"news.example": [PUBLIC]}).fails("https://news.example/")
    assert (e.reason, e.detail) == ("unreachable", "ValueError")


@pytest.mark.parametrize(
    "addr",
    [
        "64:ff9b::a9fe:a9fe",  # NAT64 of 169.254.169.254
        "64:ff9b:1::a00:1",  # local-use NAT64 prefix
        "2002:7f00:1::",  # 6to4 of 127.0.0.1
        "2001:0:4136:e378:8000:63bf:f5ff:fffe",  # Teredo whose client is 10.0.0.1
    ],
)
def test_fr_bt_11_read_page_ipv6_carrying_a_private_ipv4_is_refused(addr: str) -> None:
    rig = Rig(html, {"v6.example": [addr]})
    assert rig.fails("https://v6.example/").detail == "address"


def test_fr_bt_11_read_page_ipv6_literal_host_header_has_brackets() -> None:
    rig = Rig(html)
    rig.read("https://[2606:4700::6810:84e5]/x")
    assert rig.requests[0].headers["host"] == "[2606:4700::6810:84e5]"


def test_fr_bt_11_read_page_never_decompresses() -> None:
    """Finding 9: asks for identity and refuses an encoded body, so the byte cap counts what is sent."""
    gz = httpx.Response(200, headers={"content-type": "text/html", "content-encoding": "gzip"}, content=b"\x1f\x8b")
    rig = Rig(lambda r: gz, {"news.example": [PUBLIC]})
    assert rig.fails("https://news.example/").detail == "content_encoding"
    assert rig.requests[0].headers["accept-encoding"] == "identity"
