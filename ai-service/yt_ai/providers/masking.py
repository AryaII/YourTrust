"""Masking before sending (architecture §10, the privacy row; CI-O-011 (2)).

Every model call of the app goes through `MaskingProvider` (`providers.from_settings` wraps whatever provider is
configured, the fake one too), so this is the one place where personal numbers are taken out of untrusted text before
it leaves the process. It masks the string values of `CompletionRequest.data` (recursively; keys and `instructions`
are ours and are left alone). This version masks:

- mainland mobile numbers: `1[3-9]` and 9 more digits, optionally with `+86`/`86` in front and a space or `-` between
  the groups 3-4-4, -> `[手机号]`;
- 18-character identity numbers (GB 11643: 6-digit area, a birth date 18xx-20xx, 3 digits, the check character, whose
  checksum must be right) -> `[身份证号]`.

Addresses are not masked yet (`docs/deferred.md` row 59 (d)).

Not masked: digits inside a longer run of letters or digits (order numbers, ULIDs, hashes), decimals and amounts, and
anything inside a URL (`http://`, `https://`, `www.`, up to the first character that is not an ASCII URL character),
because a URL the model cites must stay the URL it was shown.
The replacement holds no digit, so the verifier's number check never matches part of a masked number, and masking is
idempotent: `mask_text(mask_text(s)) == mask_text(s)`.

Texts are masked before ai-service cuts them (`tasks.common.cap_texts`, the verifier's page cut), so a cut never
leaves the unmasked head of a number. A text that arrives already cut (the judge's snippet, cut by the Go server) can
still end in a partial number, which is not masked.

Where the verifier is concerned (`tasks/verify`): the model sees masked page text, so its quotes are masked too; the
grounding check masks the page text, the quote and the body before it compares them (like with like), duplicates and
repeats of earlier items are compared masked, and the published body is masked.
"""

from __future__ import annotations

import re
from dataclasses import replace
from typing import Any

from .base import CompletionRequest, CompletionResult, Provider

PHONE_MASK = "[手机号]"
ID_MASK = "[身份证号]"

# A URL is ASCII (RFC 3986 characters): it ends at the first other character, so Chinese text right after a link
# ("见https://a.example/p电话13812345678") is masked again.
_URL = re.compile(r"(?:https?://|www\.)[A-Za-z0-9\-._~:/?#\[\]@!$&'()*+,;=%]+", re.IGNORECASE)
# Not glued to a letter or digit on either side, and not part of a decimal (`0.13812345678`, `13812345678.5`).
_LEFT = r"(?<![0-9A-Za-z])(?<![0-9]\.)"
_RIGHT = r"(?![0-9A-Za-z])(?!\.[0-9])"
_PHONE = re.compile(_LEFT + r"(?:(?:\+86|86)[- ]?)?1[3-9][0-9](?:[- ]?[0-9]{4}){2}" + _RIGHT)
_ID = re.compile(
    _LEFT + r"[1-9][0-9]{5}(?:18|19|20)[0-9]{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12][0-9]|3[01])[0-9]{3}[0-9Xx]" + _RIGHT
)
_ID_WEIGHTS = (7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2)
_ID_CHECK = "10X98765432"


def id_checksum_ok(s: str) -> bool:
    """GB 11643 check character of an 18-character identity number."""
    total = sum(int(c) * w for c, w in zip(s[:17], _ID_WEIGHTS, strict=True))
    return _ID_CHECK[total % 11] == s[17].upper()


def _mask_plain(s: str) -> str:
    s = _ID.sub(lambda m: ID_MASK if id_checksum_ok(m.group(0)) else m.group(0), s)
    return _PHONE.sub(PHONE_MASK, s)


def mask_text(s: str) -> str:
    """`s` with mobile and identity numbers replaced; URLs are kept as they are."""
    if not any(c.isdigit() for c in s):
        return s
    out: list[str] = []
    at = 0
    for m in _URL.finditer(s):
        out.append(_mask_plain(s[at : m.start()]))
        out.append(m.group(0))
        at = m.end()
    out.append(_mask_plain(s[at:]))
    return "".join(out)


def mask_data(value: Any) -> Any:
    """A copy of `value` with `mask_text` applied to every string value (dict keys are left alone)."""
    if isinstance(value, str):
        return mask_text(value)
    if isinstance(value, dict):
        return {k: mask_data(v) for k, v in value.items()}
    if isinstance(value, list | tuple):
        return [mask_data(v) for v in value]
    return value


class MaskingProvider(Provider):
    """Masks `data` of every request, then calls the wrapped provider. Everything else is the inner provider's."""

    def __init__(self, inner: Provider) -> None:
        self.inner = inner
        self.name = inner.name

    @classmethod
    def around(cls, p: Provider) -> MaskingProvider:
        """`p` itself when it already masks, else `p` wrapped."""
        return p if isinstance(p, MaskingProvider) else cls(p)

    async def complete(self, req: CompletionRequest) -> CompletionResult:
        return await self.inner.complete(replace(req, data=mask_data(req.data)))

    def ready(self) -> bool:
        return self.inner.ready()

    async def aclose(self) -> None:
        await self.inner.aclose()
