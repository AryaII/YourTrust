"""Harness part 5, *context management*: what the model sees of the run so far.

What is kept and why:
- Each tool result is cut when it is produced: a page to `page_chars` characters (`cut`); only that cut text is
  carried forward and it is the text the grounding check compares against, so the model can only quote what it saw.
  Search snippets and evidence bodies are already capped by their sources (search router, internal API).
- The history (one entry per step: the action, its arguments and the result) is sent whole while it fits
  `max_chars` of JSON. When it does not, `fit_history` shortens the oldest results first, in this order: page texts
  (`text_omitted`), search snippets (`snippets_omitted`), evidence bodies (`bodies_omitted`). The actions, URLs,
  titles, error codes and rejection reasons always stay: they are small and they are what the model needs to plan
  the next step and not to repeat itself. The stored history is never changed; only the copy sent to the model.
- The claim, the requirements and the retry feedback (part 6) are capped separately and always sent.
"""

from __future__ import annotations

import json
from collections.abc import Sequence
from typing import Any


def cut(text: str, limit: int) -> tuple[str, bool]:
    """The first `limit` characters and whether anything was cut."""
    return text[:limit], len(text) > limit


def _size(value: Any) -> int:
    return len(json.dumps(value, ensure_ascii=False))


def fit_history(history: Sequence[dict[str, Any]], max_chars: int) -> list[dict[str, Any]]:
    out = [dict(h) for h in history]
    size = _size(out)

    def shrink(action: str, field_: str, list_key: str | None, mark: str) -> None:
        nonlocal size
        for h in out:
            if size <= max_chars:
                return
            r = h.get("result")
            if h.get("action") != action or not isinstance(r, dict):
                continue
            if list_key is None:
                if r.get(field_):
                    size -= _size(r[field_]) - 2
                    h["result"] = {**r, field_: "", mark: True}
                continue
            entries = r.get(list_key)
            if isinstance(entries, list) and any(isinstance(e, dict) and e.get(field_) for e in entries):
                size -= sum(_size(e.get(field_) or "") - 2 for e in entries if isinstance(e, dict))
                h["result"] = {
                    **r,
                    list_key: [{**e, field_: ""} if isinstance(e, dict) else e for e in entries],
                    mark: True,
                }

    shrink("read_page", "text", None, "text_omitted")
    shrink("search", "snippet", "hits", "snippets_omitted")
    shrink("claim_evidence", "body", "items", "bodies_omitted")
    return out
