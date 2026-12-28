"""`read_page`, the verifier's page reader (FR-BT-11, owner decision 2026-12-28 (7)).

The pre-check never fetches a page (`PrecheckItem.source_url` is passed to the model as text only), so there was no
fetcher to reuse: this module is the only code in ai-service that opens a URL taken from untrusted text.

Rules, all enforced here and tested in tests/test_pages.py:
- Scheme http or https only; a host is required; no user name or password in the URL; ports 80 and 443 only.
- Every address the host resolves to must be public (`ipaddress` `is_global`, not multicast; an IPv4-mapped IPv6
  address is judged by its IPv4 address). One private, loopback, link-local, shared, reserved or unspecified answer
  refuses the whole host, so a name that resolves to a public and a private address cannot be used.
- The connection goes to the address that was checked (the URL's host is replaced by that address; `Host` and, for
  https, the TLS server name stay the real host, so the certificate is still checked against the name). A second
  DNS answer between check and connect (DNS rebinding) therefore cannot move the request.
- Redirects are followed by this code, never by httpx, at most `MAX_REDIRECTS`, and every hop is checked again as
  above. Cookies are never stored or sent; proxies from the environment are ignored (the client is built with
  `trust_env=False` by `client()`).
- One page, all hops: `timeout_s`; the body is read up to `max_bytes` (more is cut, not an error).
- Only `text/html`, `text/plain` and `application/xhtml+xml` bodies are read. The text is extracted with the standard
  library HTML parser (scripts, styles and other non-text elements dropped). Page text is untrusted data: callers put
  it in `CompletionRequest.data` only, and never log it.
"""

from __future__ import annotations

import asyncio
import contextlib
import ipaddress
import logging
import socket
from collections.abc import Awaitable, Callable, Mapping
from dataclasses import dataclass
from html.parser import HTMLParser
from http.cookiejar import DefaultCookiePolicy
from urllib.parse import urljoin, urlsplit

import httpx

log = logging.getLogger(__name__)

MAX_REDIRECTS = 3
MAX_URL_CHARS = 2048
ALLOWED_PORTS = frozenset({80, 443})
TEXT_TYPES = ("text/html", "text/plain", "application/xhtml+xml")
MIN_TEXT_CHARS = 200  # less extracted text than this: `low_quality` (an empty shell, a login wall, a redirect page)

IP = ipaddress.IPv4Address | ipaddress.IPv6Address
Resolver = Callable[[str, int], Awaitable[list[str]]]


class PageError(Exception):
    """The page could not be used. `reason` is a fixed category (`process.sources_dropped` and logs), never page
    text: `refused` (scheme, port, credentials or a non-public address), `unreachable` (DNS, connection, timeout,
    status, too many redirects) or `low_quality` (not a text type, too little text)."""

    def __init__(self, reason: str, detail: str = "") -> None:
        super().__init__(f"{reason}: {detail}" if detail else reason)
        self.reason = reason
        self.detail = detail  # a fixed word for logs (for example "dns", "status_404"), never text from the page


@dataclass(frozen=True)
class Page:
    url: str  # the URL asked for
    final_url: str  # after redirects
    title: str  # untrusted
    text: str  # untrusted, extracted, whitespace collapsed


class PageReader:
    """Interface: `await reader.read(url)` returns a Page or raises PageError."""

    async def read(self, url: str) -> Page:  # pragma: no cover - interface
        raise NotImplementedError


NAT64 = (ipaddress.ip_network("64:ff9b::/96"), ipaddress.ip_network("64:ff9b:1::/48"))


def public_ip(ip: IP) -> bool:
    """Public unicast only. An IPv6 address that carries an IPv4 address (mapped, NAT64, 6to4, Teredo) is judged by
    that IPv4 address too: on a network that translates it, it reaches the IPv4 host."""
    if isinstance(ip, ipaddress.IPv6Address):
        if ip.ipv4_mapped is not None:
            return public_ip(ip.ipv4_mapped)
        embedded: list[ipaddress.IPv4Address] = []
        if any(ip in net for net in NAT64):
            embedded.append(ipaddress.IPv4Address(int(ip) & 0xFFFFFFFF))
        if ip.sixtofour is not None:
            embedded.append(ip.sixtofour)
        if ip.teredo is not None:
            embedded.extend(ip.teredo)
        if not all(public_ip(v4) for v4 in embedded):
            return False
    return ip.is_global and not ip.is_multicast


def check_url(url: str) -> tuple[str, str, int]:
    """Returns (scheme, host, port) or raises PageError("refused"). The host is lower case and IDNA-encoded, as httpx
    encodes it (IDNA 2008), so the name that is checked is the name that is requested."""
    if (
        not isinstance(url, str)
        or len(url) > MAX_URL_CHARS
        or any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in url)
    ):
        raise PageError("refused", "url")
    try:
        parts = urlsplit(url)
        port = parts.port
        parsed = httpx.URL(url)
    except (ValueError, UnicodeError, httpx.InvalidURL):
        raise PageError("refused", "url") from None
    if parts.scheme not in ("http", "https"):
        raise PageError("refused", "scheme")
    if parts.username is not None or parts.password is not None or "@" in parts.netloc:
        raise PageError("refused", "credentials")
    host = (parts.hostname or "").rstrip(".")
    if not host:
        raise PageError("refused", "host")
    port = port or (443 if parts.scheme == "https" else 80)
    if port not in ALLOWED_PORTS:
        raise PageError("refused", "port")
    try:
        host = parsed.raw_host.decode("ascii").strip("[]").rstrip(".").lower()
    except UnicodeError:
        raise PageError("refused", "host") from None
    if not host:
        raise PageError("refused", "host")
    return parts.scheme, host, port


def ip_literal(host: str) -> IP | None:
    try:
        return ipaddress.ip_address(host.strip("[]"))
    except ValueError:
        return None


async def system_resolve(host: str, port: int) -> list[str]:
    infos = await asyncio.get_running_loop().getaddrinfo(host, port, type=socket.SOCK_STREAM)
    return [str(info[4][0]) for info in infos]


class _Text(HTMLParser):
    SKIP = frozenset({"script", "style", "noscript", "template", "svg", "head", "iframe", "object", "canvas"})
    BLOCK = frozenset(
        {"p", "div", "br", "li", "ul", "ol", "tr", "td", "th", "h1", "h2", "h3", "h4", "h5", "h6", "section",
         "article", "header", "footer", "blockquote", "pre", "table", "hr", "dd", "dt", "main", "aside", "nav"}
    )  # fmt: skip

    def __init__(self) -> None:
        super().__init__(convert_charrefs=True)
        self.parts: list[str] = []
        self.title: list[str] = []
        self._skip = 0
        self._in_title = False

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        if tag == "title":
            self._in_title = True
        elif tag in self.SKIP:
            self._skip += 1
        elif tag in self.BLOCK:
            self.parts.append("\n")

    def handle_endtag(self, tag: str) -> None:
        if tag == "title":
            self._in_title = False
        elif tag in self.SKIP:
            self._skip = max(0, self._skip - 1)
        elif tag in self.BLOCK:
            self.parts.append("\n")

    def handle_data(self, data: str) -> None:
        if self._in_title:
            self.title.append(data)
        elif not self._skip:
            self.parts.append(data)


def _collapse(text: str) -> str:
    lines = (" ".join(line.split()) for line in text.splitlines())
    return "\n".join(line for line in lines if line)


def html_to_text(html: str) -> tuple[str, str]:
    """(title, text) of an HTML document. Tolerant of broken markup; never executes anything."""
    p = _Text()
    with contextlib.suppress(Exception):  # the stdlib parser raises on a few pathological inputs; keep what we have
        p.feed(html)
        p.close()
    return _collapse(" ".join(p.title))[:300], _collapse("".join(p.parts))


def client(transport: httpx.AsyncBaseTransport | None = None) -> httpx.AsyncClient:
    """The client the reader needs: no redirects, no proxies from the environment, no cookies kept or sent.
    `transport` is for tests only (httpx.MockTransport)."""
    c = httpx.AsyncClient(follow_redirects=False, trust_env=False, transport=transport)
    c.cookies.jar.set_policy(DefaultCookiePolicy(allowed_domains=[]))
    return c


class HttpPageReader(PageReader):
    def __init__(
        self,
        http: httpx.AsyncClient,
        resolve: Resolver = system_resolve,
        timeout_s: float = 8.0,
        max_bytes: int = 2_000_000,
        max_redirects: int = MAX_REDIRECTS,
    ) -> None:
        self._http = http
        self._resolve = resolve
        self._timeout = timeout_s
        self._max_bytes = max_bytes
        self._max_redirects = max_redirects

    async def read(self, url: str) -> Page:
        try:
            async with asyncio.timeout(self._timeout):
                return await self._read(url)
        except TimeoutError:
            raise PageError("unreachable", "timeout") from None
        except PageError:
            raise
        except asyncio.CancelledError:
            raise
        except Exception as e:  # any other error (a URL httpx cannot build, a parser bug): the page is unusable,
            # never a crash of the whole verify run (review finding 1)
            log.info("read_page failed", extra={"error_type": type(e).__name__})
            raise PageError("unreachable", type(e).__name__) from None

    async def _address(self, host: str, port: int) -> str:
        lit = ip_literal(host)
        if lit is not None:
            if not public_ip(lit):
                raise PageError("refused", "address")
            return str(lit)
        try:
            answers = await self._resolve(host, port)
        except (OSError, UnicodeError):
            raise PageError("unreachable", "dns") from None
        ips: list[IP] = []
        for a in answers:
            ip = ip_literal(a.split("%", 1)[0])  # drop an IPv6 zone id
            if ip is None:
                raise PageError("refused", "address")
            ips.append(ip)
        if not ips:
            raise PageError("unreachable", "dns")
        if not all(public_ip(ip) for ip in ips):  # one private answer refuses the host
            raise PageError("refused", "address")
        return str(ips[0])

    async def _read(self, url: str) -> Page:
        current = url
        for _hop in range(self._max_redirects + 1):
            scheme, host, port = check_url(current)
            ip = await self._address(host, port)
            target = httpx.URL(current).copy_with(host=ip, port=port, fragment=None)
            default = 443 if scheme == "https" else 80
            name = f"[{host}]" if ":" in host else host  # an IPv6 literal keeps its brackets in Host
            headers = {
                "Host": name if port == default else f"{name}:{port}",
                "Accept": "text/html, text/plain;q=0.9, application/xhtml+xml;q=0.8",
                # No compression: the byte cap then counts what the server sends (no decompression bomb).
                "Accept-Encoding": "identity",
                "User-Agent": "YourTrust-verifier/1",
                # The pool is keyed by address: never reuse a TLS connection checked for one name for another name.
                "Connection": "close",
            }
            extensions = {"sni_hostname": host} if scheme == "https" else {}
            req = self._http.build_request("GET", target, headers=headers, extensions=extensions)
            try:
                resp = await self._http.send(req, stream=True, follow_redirects=False)
            except httpx.HTTPError as e:
                raise PageError("unreachable", type(e).__name__) from None
            try:
                if resp.status_code in (301, 302, 303, 307, 308):
                    loc = resp.headers.get("location", "")
                    if not loc:
                        raise PageError("unreachable", "redirect_without_location")
                    current = urljoin(current, loc)
                    continue
                if resp.status_code != 200:
                    raise PageError("unreachable", f"status_{resp.status_code}")
                ctype = resp.headers.get("content-type", "").split(";", 1)[0].strip().lower()
                if ctype not in TEXT_TYPES:
                    raise PageError("low_quality", "content_type")
                if resp.headers.get("content-encoding", "identity").strip().lower() not in ("", "identity"):
                    raise PageError("low_quality", "content_encoding")  # we asked for identity; never decompress
                raw = bytearray()
                async for chunk in resp.aiter_raw():
                    raw.extend(chunk)
                    if len(raw) >= self._max_bytes:
                        del raw[self._max_bytes :]
                        break
                encoding = resp.charset_encoding or "utf-8"
            except httpx.HTTPError as e:
                raise PageError("unreachable", type(e).__name__) from None
            finally:
                await resp.aclose()
            try:
                body = bytes(raw).decode(encoding, errors="replace")
            except LookupError:  # an unknown charset name from the page
                body = bytes(raw).decode("utf-8", errors="replace")
            title, text = html_to_text(body) if ctype != "text/plain" else ("", _collapse(body))
            if len(text) < MIN_TEXT_CHARS:
                raise PageError("low_quality", "too_little_text")
            return Page(url=url, final_url=current, title=title, text=text)
        raise PageError("unreachable", "too_many_redirects")


class FakePageReader(PageReader):
    """Test and dev double: `pages` maps a URL to a Page or to a PageError reason (`unreachable`, `refused`,
    `low_quality`); any other URL is `unreachable`. The same address rules as the real reader run first, so a
    private or non-http URL is refused here too."""

    def __init__(self, pages: Mapping[str, Page | str] | None = None) -> None:
        self._pages = dict(pages or {})
        self.calls: list[str] = []

    async def read(self, url: str) -> Page:
        self.calls.append(url)
        _scheme, host, _port = check_url(url)
        lit = ip_literal(host)
        if lit is not None and not public_ip(lit):
            raise PageError("refused", "address")
        page = self._pages.get(url)
        if page is None:
            raise PageError("unreachable", "fake_unknown")
        if isinstance(page, str):
            raise PageError(page, "fake")
        if len(page.text) < MIN_TEXT_CHARS:
            raise PageError("low_quality", "too_little_text")
        return page
