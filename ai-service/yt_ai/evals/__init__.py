"""Offline evaluation of AI tasks (architecture §10.3). Run: `python -m yt_ai.evals precheck <samples.jsonl>`."""

from __future__ import annotations

from .runner import EvalReport, PrecheckSample, SampleError, SampleResult, load_file, load_samples, run_precheck

__all__ = ["EvalReport", "PrecheckSample", "SampleError", "SampleResult", "load_file", "load_samples", "run_precheck"]
