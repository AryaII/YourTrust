"""Offline evaluation of AI tasks (architecture §10.3).

Run: `python -m yt_ai.evals precheck|summary|judge|verify <file>`."""

from __future__ import annotations

from .judge_eval import JudgeReport, JudgeSample, JudgeSampleResult, load_judge_file, load_judge_samples, run_judge
from .runner import EvalReport, PrecheckSample, SampleError, SampleResult, load_file, load_samples, run_precheck
from .summary_eval import (
    SummaryReport,
    SummarySample,
    SummarySampleResult,
    load_summary_file,
    load_summary_samples,
    run_summary,
)
from .verify_eval import (
    VerifyReport,
    VerifySample,
    VerifySampleResult,
    load_verify_file,
    load_verify_samples,
    run_verify,
)

__all__ = [
    "EvalReport",
    "JudgeReport",
    "JudgeSample",
    "JudgeSampleResult",
    "PrecheckSample",
    "SampleError",
    "SampleResult",
    "SummaryReport",
    "SummarySample",
    "SummarySampleResult",
    "VerifyReport",
    "VerifySample",
    "VerifySampleResult",
    "load_file",
    "load_judge_file",
    "load_judge_samples",
    "load_samples",
    "load_summary_file",
    "load_summary_samples",
    "load_verify_file",
    "load_verify_samples",
    "run_judge",
    "run_precheck",
    "run_summary",
    "run_verify",
]
