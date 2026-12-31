"""`python -m yt_ai.providers.check [--error-probe]`: one small real call with the configured provider, for the owner
on the host (CI-O-011 (3)). The sandbox never runs it against the vendor; tests use `httpx.MockTransport`.

Prints one `key: value` line each: provider, model, the model each task would use (`model.<task>`, with the
variable it comes from, CI-D-020 (3)), the host of the base URL, HTTP status, latency, tokens in and out,
`finish_reason`, whether the output parsed as one JSON object; on an error the status and the vendor's error code.
The call itself uses `YT_AI_MODEL` (task `check` has no variable of its own). Exit 0 only when the call answered
200 and the output parsed.

`--error-probe` sends a model name that cannot exist and prints only the *shape* of the error body (key names and
value types, never a value) and the names of the response headers, which settles where this interface puts the error
code and the request id (not documented, see `providers/qwen.py`). Exit 0 when an error answer with a JSON body came
back. Qwen only.

Never printed: the key, the request body, the answer text, the error message.
"""

from __future__ import annotations

import argparse
import asyncio
import sys
import time
from collections.abc import Callable, Sequence
from dataclasses import replace
from typing import Any, TextIO
from urllib.parse import urlsplit

import httpx

from .. import config
from .base import CompletionRequest, Provider, ProviderError
from .masking import MaskingProvider
from .qwen import QwenProvider, request_body

PROBE_MODEL = "yt-check-no-such-model-0000"
CHECK_REQUEST = CompletionRequest(
    task="check",
    instructions='Reply with exactly this JSON object and nothing else: {"ok": true}',
    data={"ping": "check"},
    max_output_tokens=16,
)


def shape(v: Any, depth: int = 0) -> Any:
    """Key names and value types of a JSON value, no values."""
    if depth > 6:
        return "..."
    if isinstance(v, dict):
        return {str(k)[:64]: shape(x, depth + 1) for k, x in list(v.items())[:32]}
    if isinstance(v, list):
        return [shape(v[0], depth + 1)] if v else []
    if v is None:
        return "null"
    return {bool: "bool", int: "int", float: "float", str: "str"}.get(type(v), type(v).__name__)


def _printer(out: TextIO) -> Callable[[str, object], None]:
    def p(key: str, value: object) -> None:
        print(f"{key}: {value}", file=out)

    return p


def _host(base_url: str) -> str:
    try:
        return urlsplit(base_url).hostname or ""
    except ValueError:
        return ""


def build(s: config.Settings, transport: httpx.AsyncBaseTransport | None) -> Provider:
    if s.provider == "qwen":
        client = httpx.AsyncClient(follow_redirects=False, trust_env=False, transport=transport)
        return MaskingProvider(
            QwenProvider(s.model, s.qwen_api_key, s.qwen_base_url, task_models=s.task_models(), client=client)
        )
    from . import from_settings

    return from_settings(s)


async def check(
    s: config.Settings,
    out: TextIO,
    transport: httpx.AsyncBaseTransport | None = None,
    clock: Callable[[], float] = time.monotonic,
) -> int:
    provider = build(s, transport)
    p = _printer(out)
    p("provider", s.provider)
    p("model", s.model or "(not set)")
    for task, var in config.TASK_MODEL_VARS.items():
        own = s.task_models().get(task)
        p(f"model.{task}", f"{own} ({var})" if own else f"{s.model or '(not set)'} (YT_AI_MODEL)")
    p("base_url_host", _host(s.qwen_base_url) if s.provider == "qwen" else "")
    if not provider.ready():
        p("error", "not configured (YT_AI_MODEL and the provider's key and base URL)")
        await provider.aclose()
        return 1
    req = replace(CHECK_REQUEST, timeout_s=s.call_timeout_s)
    started = clock()
    try:
        res = await provider.complete(req)
    except ProviderError as e:
        p("latency_ms", int((clock() - started) * 1000))
        p("http_status", e.status if e.status is not None else "")
        p("error_code", e.code)
        cause = e.__cause__
        p("error_type", type(cause).__name__ if cause is not None else type(e).__name__)
        return 1
    finally:
        await provider.aclose()
    inner = provider.inner if isinstance(provider, MaskingProvider) else provider
    p("latency_ms", int((clock() - started) * 1000))
    p("http_status", 200 if isinstance(inner, QwenProvider) else "")
    p("answer_model", res.model)
    p("tokens_in", res.tokens_in)
    p("tokens_out", res.tokens_out)
    p("finish_reason", inner.last_finish_reason if isinstance(inner, QwenProvider) else "")
    p("output_parsed", bool(res.output))
    return 0 if res.output else 1


async def error_probe(s: config.Settings, out: TextIO, transport: httpx.AsyncBaseTransport | None = None) -> int:
    p = _printer(out)
    p("provider", s.provider)
    if s.provider != "qwen":
        p("error", "--error-probe supports YT_AI_PROVIDER=qwen only")
        return 2
    if not (s.qwen_api_key and s.qwen_base_url):
        p("error", "not configured (YT_AI_QWEN_API_KEY and YT_AI_QWEN_BASE_URL)")
        return 1
    p("base_url_host", _host(s.qwen_base_url))
    p("probe_model", PROBE_MODEL)
    async with httpx.AsyncClient(follow_redirects=False, trust_env=False, transport=transport) as c:
        try:
            resp = await c.post(
                s.qwen_base_url.rstrip("/") + "/chat/completions",
                json=request_body(PROBE_MODEL, CHECK_REQUEST),
                headers={"Authorization": "Bearer " + s.qwen_api_key},
                timeout=s.call_timeout_s,
            )
        except httpx.HTTPError as e:
            p("error_type", type(e).__name__)
            return 1
    p("http_status", resp.status_code)
    p("header_names", sorted(resp.headers.keys()))
    try:
        body = resp.json()
    except (ValueError, UnicodeDecodeError):
        p("body_shape", "(not JSON)")
        return 1
    p("body_shape", shape(body))
    return 0 if resp.status_code >= 400 else 1


def main(argv: Sequence[str] | None = None, out: TextIO = sys.stdout) -> int:
    ap = argparse.ArgumentParser(
        prog="python -m yt_ai.providers.check", description="One small real call with the configured model provider."
    )
    ap.add_argument("--error-probe", action="store_true", help="send a model name that cannot exist (Qwen only)")
    args = ap.parse_args(argv)
    try:
        s = config.load()
    except ValueError:  # the validation text can repeat a value; name the problem only
        print("error: invalid YT_AI_* configuration", file=sys.stderr)
        return 2
    return asyncio.run(error_probe(s, out) if args.error_probe else check(s, out))


if __name__ == "__main__":
    sys.exit(main())
