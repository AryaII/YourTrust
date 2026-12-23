"""A small YAML loader for the contract files this test suite reads (api/internal.openapi.yaml).

Test-only. PyYAML is not a dependency of ai-service (AGENTS.md rule 7; asked for in docs/contract-issues.md
CI-D-003), so the tests cannot `import yaml`. This loader understands the subset the contract file uses and refuses
everything else with YamlSubsetError, so a construct it does not know can never be misread silently:

- block mappings and block sequences (indentation with spaces), `- key: value` items;
- flow mappings `{a: 1, b: {c: d}}` and flow sequences `[a, "b"]` on one line;
- plain, double-quoted (JSON escapes) and single-quoted scalars; null, true, false, integers, decimals;
- folded block scalars `>` and `>-`, literal `|` and `|-`;
- comments (`#` at line start or after whitespace, outside quotes).

Refused: anchors, aliases, tags, `?` keys, multi-line flow collections, documents (`---`), tabs, duplicate keys.
When PyYAML is approved, delete this file and use `yaml.safe_load`.
"""

from __future__ import annotations

import itertools
import json
import re
from typing import Any

_INT = re.compile(r"^[-+]?(0|[1-9][0-9]*)$")
_FLOAT = re.compile(r"^[-+]?([0-9]+\.[0-9]*|\.[0-9]+)([eE][-+]?[0-9]+)?$")


class YamlSubsetError(ValueError):
    pass


def load(text: str) -> Any:
    lines: list[tuple[int, int, str]] = []  # (line number, indent, content without comment)
    for n, raw in enumerate(text.splitlines(), start=1):
        if "\t" in raw[: len(raw) - len(raw.lstrip())]:
            raise YamlSubsetError(f"line {n}: tab indentation")
        body = _strip_comment(raw, n).rstrip()
        if body.strip() in ("---", "..."):
            raise YamlSubsetError(f"line {n}: documents are not supported")
        lines.append((n, len(raw) - len(raw.lstrip(" ")), body))
    p = _Parser(lines, text.splitlines())
    p.skip_blank()
    if p.i >= len(lines):
        return None
    value = p.block(lines[p.i][1])
    p.skip_blank()
    if p.i < len(lines):
        raise YamlSubsetError(f"line {lines[p.i][0]}: unexpected indentation")
    return value


def _strip_comment(line: str, n: int) -> str:
    quote: str | None = None
    i = 0
    while i < len(line):
        c = line[i]
        if quote == '"':
            if c == "\\":
                i += 2
                continue
            if c == '"':
                quote = None
        elif quote == "'":
            if c == "'":
                quote = None
        elif c in "\"'" and (i == 0 or line[i - 1] in " \t[{,:-"):
            quote = c
        elif c == "#" and (i == 0 or line[i - 1] in " \t"):
            return line[:i]
        i += 1
    return line


class _Parser:
    def __init__(self, lines: list[tuple[int, int, str]], raw: list[str]) -> None:
        self.lines = lines
        self.raw = raw
        self.i = 0

    def skip_blank(self) -> None:
        while self.i < len(self.lines) and not self.lines[self.i][2].strip():
            self.i += 1

    def block(self, indent: int) -> Any:
        self.skip_blank()
        n, ind, body = self.lines[self.i]
        if ind != indent:
            raise YamlSubsetError(f"line {n}: bad indentation")
        if body.lstrip().startswith("- ") or body.strip() == "-":
            return self.sequence(indent)
        return self.mapping(indent)

    def sequence(self, indent: int) -> list[Any]:
        out: list[Any] = []
        while True:
            self.skip_blank()
            if self.i >= len(self.lines):
                return out
            n, ind, body = self.lines[self.i]
            if ind < indent:
                return out
            stripped = body.strip()
            if ind != indent or not (stripped.startswith("- ") or stripped == "-"):
                raise YamlSubsetError(f"line {n}: expected a sequence item")
            rest = stripped[1:].lstrip()
            if not rest:
                self.i += 1
                out.append(self.nested(indent, n))
            elif _split_key(rest) is not None and rest[0] not in "{[\"'":
                # `- key: value` starts a mapping whose other keys are indented to the column of `key`.
                col = indent + (len(stripped) - len(rest))
                self.lines[self.i] = (n, col, " " * col + rest)
                out.append(self.mapping(col))
            else:
                self.i += 1
                out.append(_scalar_or_flow(rest, n))

    def mapping(self, indent: int) -> dict[str, Any]:
        out: dict[str, Any] = {}
        while True:
            self.skip_blank()
            if self.i >= len(self.lines):
                return out
            n, ind, body = self.lines[self.i]
            if ind < indent:
                return out
            if ind > indent:
                raise YamlSubsetError(f"line {n}: bad indentation")
            if body.strip().startswith("- "):
                return out  # a sequence at the same indent as its parent key (not used by the contract)
            kv = _split_key(body.strip())
            if kv is None:
                raise YamlSubsetError(f"line {n}: expected `key: value`")
            key, rest = kv
            if key in out:
                raise YamlSubsetError(f"line {n}: duplicate key")
            self.i += 1
            if not rest:
                out[key] = self.nested(indent, n)
            elif rest in (">", ">-", "|", "|-"):
                out[key] = self.block_scalar(indent, rest)
            else:
                out[key] = _scalar_or_flow(rest, n)

    def nested(self, indent: int, n: int) -> Any:
        self.skip_blank()
        if self.i >= len(self.lines):
            return None
        _, ind, body = self.lines[self.i]
        if ind > indent or (ind == indent and body.strip().startswith("- ")):
            return self.block(ind)
        return None

    def block_scalar(self, indent: int, style: str) -> str:
        start = self.i
        while self.i < len(self.lines):
            n, ind, _ = self.lines[self.i]
            raw = self.raw[n - 1]
            if raw.strip() and ind <= indent:
                break
            self.i += 1
        # Block scalars keep `#` (it is text there), so read the raw lines, not the comment-stripped ones.
        raw_lines = [self.raw[self.lines[k][0] - 1] for k in range(start, self.i)]
        while raw_lines and not raw_lines[-1].strip():
            raw_lines.pop()
        if not raw_lines:
            return ""
        col = min(len(r) - len(r.lstrip(" ")) for r in raw_lines if r.strip())
        texts = [r[col:] if r.strip() else "" for r in raw_lines]
        if style.startswith("|"):
            s = "\n".join(texts)
        else:
            if any(t.startswith(" ") for t in texts):
                raise YamlSubsetError(f"line {self.lines[start][0]}: more-indented lines in a folded scalar")
            # Folding: lines join with one space; each empty line between two lines becomes one line feed.
            s = texts[0]
            for prev, t in itertools.pairwise(texts):
                s += "\n" if t == "" else (t if prev == "" else " " + t)
        return s if style.endswith("-") else s + "\n"


def _split_key(s: str) -> tuple[str, str] | None:
    """`key: rest` -> (key, rest). Keys may be plain or double-quoted. None when `s` is not a mapping entry."""
    if s.startswith('"'):
        end = _end_of_double(s, 0)
        key = json.loads(s[: end + 1])
        after = s[end + 1 :]
        if after == ":" or after.startswith(": "):
            return key, after[1:].strip()
        return None
    for m in re.finditer(r":( |$)", s):
        key = s[: m.start()]
        if key and key[0] not in "{[\"',]}":  # block-context plain keys may contain `{}` (path templates)
            if key[0] in "&*!?|>%@`":
                raise YamlSubsetError("unsupported key syntax")
            return key, s[m.end() :].strip()
        return None
    return None


def _end_of_double(s: str, i: int) -> int:
    j = i + 1
    while j < len(s):
        if s[j] == "\\":
            j += 2
            continue
        if s[j] == '"':
            return j
        j += 1
    raise YamlSubsetError("unterminated string")


def _scalar_or_flow(s: str, n: int) -> Any:
    if s[0] in "{[":
        value, end = _flow(s, 0, n)
        if s[end:].strip():
            raise YamlSubsetError(f"line {n}: text after a flow collection")
        return value
    return _scalar(s, n)


def _scalar(s: str, n: int) -> Any:
    s = s.strip()
    if not s:
        return None
    if s[0] in "&*!|>%@`":
        raise YamlSubsetError(f"line {n}: unsupported syntax {s[0]!r}")
    if s[0] == '"':
        end = _end_of_double(s, 0)
        if s[end + 1 :].strip():
            raise YamlSubsetError(f"line {n}: text after a quoted string")
        return json.loads(s[: end + 1])
    if s[0] == "'":
        if not s.endswith("'") or len(s) < 2:
            raise YamlSubsetError(f"line {n}: unterminated string")
        return s[1:-1].replace("''", "'")
    if s in ("null", "~", "Null", "NULL"):
        return None
    if s in ("true", "True", "TRUE"):
        return True
    if s in ("false", "False", "FALSE"):
        return False
    if _INT.match(s):
        return int(s)
    if _FLOAT.match(s):
        return float(s)
    if ": " in s or s.endswith(":"):
        raise YamlSubsetError(f"line {n}: a plain scalar cannot contain ': '")
    return s


def _flow(s: str, i: int, n: int) -> tuple[Any, int]:
    """Parse a flow collection or scalar starting at s[i]. Returns (value, index after it)."""
    while i < len(s) and s[i] == " ":
        i += 1
    if i >= len(s):
        raise YamlSubsetError(f"line {n}: unterminated flow collection (multi-line flow is not supported)")
    c = s[i]
    if c == "{":
        out: dict[str, Any] = {}
        i += 1
        while True:
            while i < len(s) and s[i] == " ":
                i += 1
            if i < len(s) and s[i] == "}":
                return out, i + 1
            key, i = _flow(s, i, n)
            if not isinstance(key, str):
                raise YamlSubsetError(f"line {n}: non-string key")
            while i < len(s) and s[i] == " ":
                i += 1
            if i >= len(s) or s[i] != ":":
                raise YamlSubsetError(f"line {n}: expected ':' in a flow mapping")
            value, i = _flow(s, i + 1, n)
            if key in out:
                raise YamlSubsetError(f"line {n}: duplicate key")
            out[key] = value
            while i < len(s) and s[i] == " ":
                i += 1
            if i < len(s) and s[i] == ",":
                i += 1
            elif i < len(s) and s[i] == "}":
                return out, i + 1
            else:
                raise YamlSubsetError(f"line {n}: expected ',' or '}}'")
    if c == "[":
        seq: list[Any] = []
        i += 1
        while True:
            while i < len(s) and s[i] == " ":
                i += 1
            if i < len(s) and s[i] == "]":
                return seq, i + 1
            value, i = _flow(s, i, n)
            seq.append(value)
            while i < len(s) and s[i] == " ":
                i += 1
            if i < len(s) and s[i] == ",":
                i += 1
            elif i < len(s) and s[i] == "]":
                return seq, i + 1
            else:
                raise YamlSubsetError(f"line {n}: expected ',' or ']'")
    if c == '"':
        end = _end_of_double(s, i)
        return json.loads(s[i : end + 1]), end + 1
    if c == "'":
        j = i + 1
        while True:
            j = s.find("'", j)
            if j < 0:
                raise YamlSubsetError(f"line {n}: unterminated string")
            if s[j + 1 : j + 2] == "'":
                j += 2
                continue
            return s[i + 1 : j].replace("''", "'"), j + 1
    # Plain scalar inside a flow collection: ends at `,`, `]`, `}` or `: `.
    j = i
    while j < len(s) and s[j] not in ",]}" and not (s[j] == ":" and (j + 1 == len(s) or s[j + 1] in " ,]}")):
        j += 1
    return _scalar(s[i:j], n), j
