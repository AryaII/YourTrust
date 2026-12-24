"""CLI: `python -m yt_ai.evals precheck <samples.jsonl> [--min-agreement 0.8]` or `... summary <samples.jsonl>`.

Prints one JSON line per sample and a summary line to stdout; logs go to stderr. Exit codes: 0 done (pre-check:
agreement at or above `--min-agreement` when given; summary: every published marker points to the snapshot),
1 below that, 2 bad arguments or sample file. The provider comes from config (`YT_AI_PROVIDER`, `YT_AI_MODEL`, ...).
With the fake provider every pre-check answer is "pass" (the always-pass baseline) and every summary cites each
shown item once (the dev/ci fake, `providers.fake_summary`).
"""

from __future__ import annotations

import argparse
import asyncio
import logging
import sys
from pathlib import Path

from .. import config
from ..jsonlog import JSONFormatter
from ..providers import FakeProvider, Provider, fake_summary, from_settings
from ..providers.fake import Canned
from .runner import load_file, run_precheck
from .summary_eval import load_summary_file, run_summary

BASELINE: dict[str, Canned] = {"precheck": {"result": "pass", "reasons": []}, "summary": fake_summary}


def provider_for(s: config.Settings) -> Provider:
    return FakeProvider(canned=BASELINE) if s.provider == "fake" else from_settings(s)


def setup_logging() -> None:
    """JSON logs (warnings and up) to stderr, so stdout holds only the report. Called by the CLI entry point only."""
    h = logging.StreamHandler(sys.stderr)
    h.setFormatter(JSONFormatter())
    logging.basicConfig(level=logging.WARNING, handlers=[h], force=True)


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="python -m yt_ai.evals", description="Offline evaluation of an AI task.")
    ap.add_argument("task", choices=["precheck", "summary"])
    ap.add_argument("samples", type=Path, help="JSONL file of labelled samples")
    ap.add_argument(
        "--min-agreement", type=float, default=None, help="pre-check: exit 1 when agreement is below this (0..1)"
    )
    args = ap.parse_args(argv)
    if args.min_agreement is not None and not 0 <= args.min_agreement <= 1:
        ap.error("--min-agreement must be between 0 and 1")

    if args.task == "summary" and args.min_agreement is not None:
        ap.error("--min-agreement applies to precheck only")

    try:
        settings = config.load()
        if args.task == "summary":
            summary_samples = load_summary_file(args.samples)
        else:
            samples = load_file(args.samples)
    except (OSError, ValueError) as e:  # SampleError and pydantic's ValidationError are ValueErrors
        print(f"error: {e}", file=sys.stderr)
        return 2
    if args.task == "summary":
        sreport = asyncio.run(run_summary(summary_samples, settings, provider_for(settings)))
        for line in sreport.lines():
            print(line)
        # Gate (CI-C-008 (9)): after the code check every published marker must point to an item of the snapshot.
        return 1 if sreport.marker_validity not in (None, 1.0) else 0
    report = asyncio.run(run_precheck(samples, settings, provider_for(settings)))
    for line in report.lines():
        print(line)
    if args.min_agreement is not None and report.agreement < args.min_agreement:
        return 1
    return 0


if __name__ == "__main__":
    setup_logging()
    sys.exit(main())
