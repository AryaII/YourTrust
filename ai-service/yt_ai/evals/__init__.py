"""Offline evaluation of AI tasks (architecture §10.3). Run: `python -m yt_ai.evals precheck|summary <file>`."""

from __future__ import annotations

from .runner import EvalReport, PrecheckSample, SampleError, SampleResult, load_file, load_samples, run_precheck
from .summary_eval import (
    SummaryReport,
    SummarySample,
    SummarySampleResult,
    load_summary_file,
    load_summary_samples,
    run_summary,
)

__all__ = [
    "EvalReport",
    "PrecheckSample",
    "SampleError",
    "SampleResult",
    "SummaryReport",
    "SummarySample",
    "SummarySampleResult",
    "load_file",
    "load_samples",
    "load_summary_file",
    "load_summary_samples",
    "run_precheck",
    "run_summary",
]
