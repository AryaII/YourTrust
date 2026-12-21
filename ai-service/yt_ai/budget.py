"""Daily token budget per task type (architecture §10.3 cost control; M3 exit criterion 3).

State is in memory and per process: a restart resets the day's spend and two instances each get the full budget.
A shared counter needs Redis or PostgreSQL, i.e. a new dependency or contract (see the journal entry).
The check happens before a call and the spend is added after it, so concurrent calls can overshoot the budget by at
most `workers x (tokens of one call)`.
"""

from __future__ import annotations

from collections.abc import Callable, Mapping
from datetime import date, datetime
from zoneinfo import ZoneInfo

from .errors import budget_exhausted

BUSINESS_TZ = ZoneInfo("Asia/Shanghai")  # business day = Beijing calendar day (docs/conventions.md §2, CI-041)


class BudgetGuard:
    def __init__(self, budgets: Mapping[str, int], clock: Callable[[], datetime]) -> None:
        self._budgets = dict(budgets)
        self._clock = clock
        self._day: date | None = None
        self._spent: dict[str, int] = {}

    def _today(self) -> dict[str, int]:
        day = self._clock().astimezone(BUSINESS_TZ).date()
        if day != self._day:
            self._day, self._spent = day, {}
        return self._spent

    def spent(self, task: str) -> int:
        return self._today().get(task, 0)

    def check(self, task: str) -> None:
        """Raise TaskFailed(BUDGET_EXHAUSTED) when today's spend for `task` is at or above its budget."""
        if self._today().get(task, 0) >= self._budgets.get(task, 0):
            raise budget_exhausted()

    def add(self, task: str, tokens: int) -> None:
        spent = self._today()
        spent[task] = spent.get(task, 0) + max(tokens, 0)
