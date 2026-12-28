"""Where task text comes from. The task events carry ids only (docs/contract-issues.md CI-D-001).

The Go server exposes a read-only internal API (`api/internal.openapi.yaml`); `yt_ai/content_http.py` is its client.
The app uses that client when `YT_AI_CONTENT_BASE_URL` and `AI_SERVICE_TOKEN` are both set, and
`UnconfiguredContentSource` (always an outage) otherwise, so it fails closed and fake text can never reach a real task.
Everything a source returns is untrusted data (AGENTS.md §8): handlers put it in `CompletionRequest.data` only.
"""

from __future__ import annotations

import asyncio
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Protocol


class ContentUnavailable(Exception):
    """Transient: the source could not be reached or gave an answer we cannot use. Raised `from` the transport error
    (if any) and with the HTTP `status` (if any): `yt_ai.retry.infrastructure_cause` decides whether it is an outage
    (retried without limit) or an error that counts (3 retries, then the DLQ)."""

    def __init__(self, message: str = "", *, status: int | None = None) -> None:
        super().__init__(message)
        self.status = status


class ContentChanged(Exception):
    """Permanent: the snapshot the task refers to (for example the `evidence_hash`) can no longer be served."""


@dataclass(frozen=True)
class PrecheckItem:
    """One evidence item of a submission (`PrecheckInput.items[]` of api/internal.openapi.yaml)."""

    stance: str  # support | refute
    body: str  # untrusted
    source_url: str | None = None  # untrusted; never fetched in the pre-check
    material_count: int = 0  # number of uploaded files; the files themselves are not served


@dataclass(frozen=True)
class PrecheckInput:
    """`PrecheckInput` of api/internal.openapi.yaml. Every text field is untrusted data."""

    bounty_id: str
    submission_id: str
    seq: int  # which submission of the bounty this is (1..3); the handler echoes the task's `round`, not this
    requirements: str  # bounties.acceptance_criteria (untrusted)
    items: tuple[PrecheckItem, ...]  # in the order the taker gave them
    note: str | None = None  # the taker's note (untrusted)


@dataclass(frozen=True)
class EvidenceItem:
    evidence_id: str
    stance: str  # support | refute
    text: str  # untrusted
    source_url: str | None = None  # untrusted; shown to the verifier (claim_evidence), never fetched for it


@dataclass(frozen=True)
class PreviousItem:
    """One item of the submission the pre-check returned last (`VerifyInput.previous_items[]`, CI-D-015 (2))."""

    stance: str  # support | refute
    body: str  # untrusted; as published (the model's body plus the quote label)
    source_url: str | None = None  # untrusted


@dataclass(frozen=True)
class VerifyInput:
    """`VerifyInput` of api/internal.openapi.yaml (`GET /internal/ai/verify-input/{bounty_id}`, CI-D-015 (1)(2)).
    Every text field is untrusted data."""

    bounty_id: str
    claim_id: str
    claim_title: str  # untrusted
    requirements: str  # bounties.acceptance_criteria (untrusted)
    evidence_hash: str  # the claim's current evidence hash, echoed to the evidence route by the `claim_evidence` tool
    claim_text: str | None = None  # untrusted; the claim's description, if the server has one
    # the submission the pre-check returned last; empty on the first attempt. Code drops an item equal to one of
    # these (`duplicate`); the model does not see them (harness part 6: a retry receives attempt and feedback only)
    previous_items: tuple[PreviousItem, ...] = ()


class ContentSource(Protocol):
    async def precheck_input(self, bounty_id: str, submission_id: str) -> PrecheckInput: ...

    async def evidence(self, claim_id: str, evidence_hash: str) -> list[EvidenceItem]: ...

    async def verify_input(self, bounty_id: str) -> VerifyInput: ...


class UnconfiguredContentSource:
    """Used when the content API is not configured: every read fails with an error that counts (a config error, not
    an outage), so the task ends as `INPUT_UNAVAILABLE` and lands in the DLQ for replay after the fix."""

    async def precheck_input(self, bounty_id: str, submission_id: str) -> PrecheckInput:
        raise ContentUnavailable("content source not configured")

    async def evidence(self, claim_id: str, evidence_hash: str) -> list[EvidenceItem]:
        raise ContentUnavailable("content source not configured")

    async def verify_input(self, bounty_id: str) -> VerifyInput:
        raise ContentUnavailable("content source not configured")


class FakeContentSource:
    """Test double. `down` makes the next N reads raise an outage (ContentUnavailable from ConnectionRefusedError:
    infrastructure, retried without limit); then `outages` makes the next N reads raise a ContentUnavailable that
    counts (like a 401 or a bad answer); `changed` holds hashes that are gone."""

    def __init__(
        self,
        prechecks: Mapping[str, PrecheckInput] | None = None,  # key: submission_id
        evidence: Mapping[str, list[EvidenceItem]] | None = None,  # key: evidence_hash
        verifies: Mapping[str, VerifyInput] | None = None,  # key: bounty_id
        outages: int = 0,
        down: int = 0,
        changed: frozenset[str] = frozenset(),
        gate: asyncio.Event | None = None,
    ) -> None:
        self._prechecks = dict(prechecks or {})
        self._evidence = dict(evidence or {})
        self._verifies = dict(verifies or {})
        self.outages = outages
        self.down = down
        self._changed = changed
        self._gate = gate
        self.calls: list[tuple[str, str]] = []

    async def _enter(self, key: str) -> None:
        self.calls.append(("read", key))
        if self._gate is not None:
            await self._gate.wait()
        if self.down > 0:
            self.down -= 1
            raise ContentUnavailable("fake outage") from ConnectionRefusedError()
        if self.outages > 0:
            self.outages -= 1
            raise ContentUnavailable("fake error")

    async def precheck_input(self, bounty_id: str, submission_id: str) -> PrecheckInput:
        await self._enter(submission_id)
        if submission_id not in self._prechecks:
            raise ContentChanged("unknown submission")
        return self._prechecks[submission_id]

    async def evidence(self, claim_id: str, evidence_hash: str) -> list[EvidenceItem]:
        await self._enter(evidence_hash)
        if evidence_hash in self._changed:
            raise ContentChanged("evidence changed")
        return list(self._evidence.get(evidence_hash, []))

    async def verify_input(self, bounty_id: str) -> VerifyInput:
        await self._enter(bounty_id)
        if bounty_id not in self._verifies:
            raise ContentChanged("unknown bounty")
        return self._verifies[bounty_id]
