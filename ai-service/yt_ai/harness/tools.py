"""Harness part 2, *tools*: a registry with a JSON Schema per tool.

The model answers one JSON object per turn, `{"action": "<tool>", ...arguments}`. `ToolRegistry.parse` turns it into
a `ToolCall` or a `ToolError`; it never raises on model output. An output that is not an action, an unknown tool
(anything outside the registry: the allowlist, part 3) or arguments that fail the tool's schema or code checks is a
`ToolError` that the loop feeds back to the model as the step's result, so the model can correct itself within its
step limit. A tool is run only with validated arguments.

Error results carry fixed codes and the names of the failed checks, never the model's text.
"""

from __future__ import annotations

import re
from collections.abc import Awaitable, Callable, Mapping, Sequence
from dataclasses import dataclass, field
from typing import Any

from jsonschema import Draft202012Validator

FINISH = "finish"  # the one tool that ends the run; its arguments go to the finish hook, not to a function
MAX_PROBLEMS = 10
TOOL_NAME = re.compile(r"[a-z_]{1,40}")

Run = Callable[[Mapping[str, Any]], Awaitable[dict[str, Any]]]
CodeCheck = Callable[[Mapping[str, Any]], bool]


@dataclass(frozen=True)
class Tool:
    name: str
    description: str  # for the README and the prompt writer; not sent to the model by the harness
    args_schema: dict[str, Any]  # JSON Schema of the arguments (an object without the "action" key)
    run: Run | None = None  # None only for FINISH
    checks: Mapping[str, CodeCheck] = field(default_factory=dict)  # code rules on valid arguments, by name

    def __post_init__(self) -> None:
        Draft202012Validator.check_schema(self.args_schema)
        if (self.run is None) != (self.name == FINISH):
            raise ValueError("every tool but finish needs a run function")


@dataclass(frozen=True)
class ToolCall:
    name: str
    args: dict[str, Any]


@dataclass(frozen=True)
class ToolError:
    """A model output the harness refuses: `not_an_action`, `unknown_tool` or `bad_arguments`."""

    code: str
    name: str | None = None  # the tool the model named, if any (cut, for the history and the logs)
    problems: tuple[str, ...] = ()

    def result(self, allowed: Sequence[str]) -> dict[str, Any]:
        out: dict[str, Any] = {"error": self.code}
        if self.code == "unknown_tool":
            out["allowed"] = list(allowed)
        if self.problems:
            out["problems"] = list(self.problems)
        return out


def _where(err: Any) -> str:
    path = ".".join(str(p) for p in err.absolute_path)
    return f"{path}:{err.validator}" if path else str(err.validator)


class ToolRegistry:
    """The tools one agent may use, and nothing else."""

    def __init__(self, tools: Sequence[Tool]) -> None:
        names = [t.name for t in tools]
        if len(set(names)) != len(names):
            raise ValueError("tool names must be unique")
        self._tools = {t.name: t for t in tools}
        self._validators = {t.name: Draft202012Validator(t.args_schema) for t in tools}

    @property
    def names(self) -> list[str]:
        return list(self._tools)

    def get(self, name: str) -> Tool:
        return self._tools[name]

    def response_schema(self) -> dict[str, Any]:
        """One action of any registered tool: the schema a provider may use for structured output."""
        variants = []
        for t in self._tools.values():
            props = {"action": {"const": t.name}, **t.args_schema.get("properties", {})}
            variants.append(
                {
                    "type": "object",
                    "properties": props,
                    "required": ["action", *t.args_schema.get("required", [])],
                    "additionalProperties": False,
                }
            )
        return {"oneOf": variants}

    def parse(self, output: Any) -> ToolCall | ToolError:
        if not isinstance(output, dict) or not isinstance(output.get("action"), str):
            return ToolError("not_an_action")
        name = output["action"]
        tool = self._tools.get(name)
        if tool is None:
            # the name is the model's text: kept only when it looks like a tool name (review 2, finding 2)
            return ToolError("unknown_tool", name if TOOL_NAME.fullmatch(name) else None)
        args = {k: v for k, v in output.items() if k != "action"}
        problems = sorted({_where(e) for e in self._validators[name].iter_errors(args)})
        if not problems:
            problems = [n for n, ok in tool.checks.items() if not ok(args)]
        if problems:
            return ToolError("bad_arguments", name, tuple(problems[:MAX_PROBLEMS]))
        return ToolCall(name, args)
