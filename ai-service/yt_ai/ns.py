"""The only place that builds namespaced middleware names (docs/conventions.md §13). Empty namespace = plain name."""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class NS:
    name: str = ""

    def topic(self, topic: str) -> str:
        return f"{self.name}.{topic}" if self.name else topic

    def group(self, group: str) -> str:
        return f"{self.name}.{group}" if self.name else group

    def redis_key(self, *parts: str) -> str:
        head = ["yt", self.name] if self.name else ["yt"]
        return ":".join([*head, *parts])

    def index(self, index: str) -> str:
        return f"{self.name}_{index}" if self.name else index

    def bucket(self, bucket: str) -> str:
        return f"{self.name}-{bucket}" if self.name else bucket
