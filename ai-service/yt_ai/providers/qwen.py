"""Qwen (Alibaba Cloud Model Studio) over its OpenAI-compatible chat-completions interface, with `httpx` only.

Built from the vendor documentation the owner read on 2026-12-30 (docs/phase1-a3-brief.md, update CI-O-011), not
from memory. The container cannot reach the vendor: every test uses recorded answers (`httpx.MockTransport`).

Request: `POST {base_url}/chat/completions` with `Authorization: Bearer <key>`. The base URL (it ends in
`/compatible-mode/v1`, differs by region and may hold a workspace id) and the model names are configuration only.
Body: `model` (the task's own model, `YT_AI_MODEL_<TASK>`, else `YT_AI_MODEL`; picked by `CompletionRequest.task`,
CI-D-020 (3)); one `system` message with the instructions (ours) and one `user` message with `data` as one JSON
string, so untrusted text never reaches the system message; `max_completion_tokens`; `temperature` 0; `stream` false;
`response_format` `json_object` (the vendor answers 400 when the prompt lacks the word JSON: every instruction
constant has it, tests/test_qwen.py checks); `enable_thinking` false (its default differs by model family, and
thinking tokens use up `max_completion_tokens`).

Answer: `choices[0].message.content` parsed as one JSON object. Not one object, empty, or `finish_reason` = `length`
-> `output={}` with the real token counts (providers/base.py: the text takes the repair path). `reasoning_content`
and `content` are never logged.

Errors: `ProviderError(status=<HTTP status>)` raised from the transport error (`httpx.HTTPStatusError` for an
answer, the httpx exception for a network failure, so `ConnectTimeout` stays apart from `ReadTimeout`). The vendor's
`DataInspectionFailed` (the input itself is refused) raises `ProviderRefused`, which no retry can fix. The error body
is not documented for this interface: the code is read from `error.code` when the body has an `error` object, else
from top-level `code`; a body that is not JSON gives an empty code. Only the status, the error code and a request id
are logged, never the message text (it can repeat the input) and never the key.
"""

from __future__ import annotations

import json
import logging
from collections.abc import Mapping
from typing import Any

import httpx

from .base import CompletionRequest, CompletionResult, Provider, ProviderError, ProviderRefused

log = logging.getLogger(__name__)

# The vendor's codes for "the content was refused by inspection" (listed under 400 and under 403).
REFUSED_CODES = frozenset({"DataInspectionFailed", "data_inspection_failed"})
_REQUEST_ID_HEADERS = ("x-request-id", "x-dashscope-request-id", "x-acs-request-id", "request-id")
_MAX_CODE_CHARS = 64


def request_body(model: str, req: CompletionRequest) -> dict[str, Any]:
    """The JSON body of one call (a pure function, so tests snapshot it)."""
    return {
        "model": model,
        "messages": [
            {"role": "system", "content": req.instructions},
            {"role": "user", "content": json.dumps(req.data, ensure_ascii=False)},
        ],
        "max_completion_tokens": req.max_output_tokens,
        "temperature": 0,
        "stream": False,
        "response_format": {"type": "json_object"},
        "enable_thinking": False,
    }


def _ident(v: object) -> str:
    """A code or id from a vendor body, kept only when it looks like an identifier (no free text in logs)."""
    if not isinstance(v, str | int) or isinstance(v, bool):
        return ""
    s = str(v)[:_MAX_CODE_CHARS]
    return s if s and all(c.isalnum() or c in "._-:" for c in s) else ""


def error_info(resp: httpx.Response) -> tuple[str, str]:
    """(error code, request id) of an error answer; empty strings when the body does not say."""
    request_id = next((_ident(resp.headers[h]) for h in _REQUEST_ID_HEADERS if h in resp.headers), "")
    try:
        body = resp.json()
    except (ValueError, UnicodeDecodeError):
        return "", request_id
    if not isinstance(body, dict):
        return "", request_id
    err = body.get("error")
    code = _ident(err.get("code")) if isinstance(err, dict) else _ident(body.get("code"))
    if isinstance(err, dict) and not code:
        code = _ident(err.get("type"))
    request_id = request_id or _ident(body.get("request_id")) or _ident(body.get("id"))
    return code, request_id


def parse_answer(body: Any) -> tuple[dict[str, Any], str, int, int, str]:
    """(output, model, tokens_in, tokens_out, finish_reason) of a 200 answer. `output` is {} when the text is not one
    JSON object, is empty, or was cut (`finish_reason` = `length`)."""
    if not isinstance(body, dict):
        return {}, "", 0, 0, ""
    usage = _obj(body.get("usage"))
    tokens_in = _count(usage.get("prompt_tokens"))
    tokens_out = _count(usage.get("completion_tokens"))  # includes reasoning tokens
    model = _str(body.get("model"))
    choices = body.get("choices")
    choice = _obj(choices[0]) if isinstance(choices, list) and choices else {}
    finish = _str(choice.get("finish_reason"))
    content = _obj(choice.get("message")).get("content")
    output: dict[str, Any] = {}
    if finish != "length" and isinstance(content, str) and content.strip():
        try:
            parsed = json.loads(content)
        except ValueError:
            parsed = None
        if isinstance(parsed, dict):
            output = parsed
    return output, model, tokens_in, tokens_out, finish


def _obj(v: object) -> dict[str, Any]:
    return v if isinstance(v, dict) else {}


def _str(v: object) -> str:
    return v if isinstance(v, str) else ""


def _count(v: object) -> int:
    return v if isinstance(v, int) and not isinstance(v, bool) and v >= 0 else 0


class QwenProvider(Provider):
    name = "qwen"

    def __init__(
        self,
        model: str,
        api_key: str,
        base_url: str,
        *,
        task_models: Mapping[str, str] | None = None,
        client: httpx.AsyncClient | None = None,
    ) -> None:
        self._model = model
        self._task_models = {t: m for t, m in (task_models or {}).items() if m}  # CI-D-020 (3)
        self._api_key = api_key
        self._base_url = base_url.rstrip("/")
        self._client = client  # one shared client, created on first use and closed by `aclose`
        self.last_finish_reason = ""  # for the check command; never content

    def ready(self) -> bool:
        """YT_AI_MODEL only (CI-D-020 (3)): a task without its own model must always have one to fall back to."""
        return bool(self._model and self._api_key and self._base_url)

    @property
    def model(self) -> str:
        return self._model

    def model_for(self, task: str) -> str:
        """The model a call of `task` sends: the task's own, else YT_AI_MODEL."""
        return self._task_models.get(task) or self._model

    @property
    def base_url(self) -> str:
        return self._base_url

    def _http(self) -> httpx.AsyncClient:
        if self._client is None:
            self._client = httpx.AsyncClient(follow_redirects=False, trust_env=False)
        return self._client

    async def aclose(self) -> None:
        if self._client is not None:
            await self._client.aclose()
            self._client = None

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        if not self.ready():
            raise ProviderError("qwen provider is not configured: YT_AI_MODEL, YT_AI_QWEN_API_KEY, YT_AI_QWEN_BASE_URL")
        sent_model = self.model_for(req.task)
        try:
            resp = await self._http().post(
                self._base_url + "/chat/completions",
                json=request_body(sent_model, req),
                headers={"Authorization": "Bearer " + self._api_key},
                timeout=req.timeout_s,
            )
            resp.raise_for_status()
        except httpx.HTTPStatusError as e:
            status = e.response.status_code
            code, request_id = error_info(e.response)
            log.warning("qwen call failed", extra={"status": status, "error_code": code, "request_id": request_id})
            if code in REFUSED_CODES:
                raise ProviderRefused(f"qwen refused the input ({status} {code})", status=status, code=code) from e
            raise ProviderError(f"qwen answered {status} {code}".rstrip(), status=status, code=code) from e
        except httpx.HTTPError as e:  # network: the type only, never the message (it holds the URL)
            raise ProviderError(f"qwen call failed: {type(e).__name__}") from e
        try:
            body = resp.json()
        except (ValueError, UnicodeDecodeError):
            body = None
        output, model, tokens_in, tokens_out, finish = parse_answer(body)
        self.last_finish_reason = finish
        if not output:
            log.warning("qwen answer is not one JSON object", extra={"finish_reason": finish, "tokens_out": tokens_out})
        return CompletionResult(
            output=output,
            model=model or sent_model,  # the model that answered; the one we asked for when the answer does not say
            tokens_in=tokens_in,
            tokens_out=tokens_out,
            raw=resp.text,
        )
