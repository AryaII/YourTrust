"""CLI: `python -m yt_ai.evals precheck <samples.jsonl> [--min-agreement 0.8]`, `... summary <samples.jsonl>` or
`... judge <samples.jsonl> [--min-agreement 0.8] [--max-false-same 0]` or `... verify <samples.jsonl>
[--min-agreement 0.8]` (FR-BT-11: exit 1 when a published item is not grounded, or the stance accuracy is below
`--min-agreement`).

Prints one JSON line per sample and a summary line to stdout; logs go to stderr. Exit codes: 0 done (pre-check:
agreement at or above `--min-agreement` when given; summary: every published marker points to the snapshot),
1 below that (judge: agreement below `--min-agreement` or more than `--max-false-same` samples with a wrong
proposed candidate), 2 bad arguments or sample file. The provider comes from config (`YT_AI_PROVIDER`,
`YT_AI_MODEL`, ...).

Two switches for every task (owner brief 2026-12-31 (2), yt_ai/evals/explain.py):
`--ids p-001,p-003` runs only those samples (file order; an id not in the file is exit 2);
`--explain` (precheck and verify) prints why the model answered as it did: the pre-check's reasons, the verifier's
steps and why it stopped. It is refused (exit 2) unless the file is marked synthetic (`# yt-eval: synthetic`).
`--repeat 3` (precheck and verify) runs the set 3 times; every line carries `"run": k`, and a closing `{"runs": ...}`
line gives the minimum, maximum and median of each figure and how often each sample was right
(yt_ai/evals/repeat.py). The exit code is the worst of the runs.
Every summary line carries `samples_sha256`, the SHA-256 of the samples file's bytes (the whole file, whatever `--ids`
selects), so a row of `evals/RESULTS.md` can be checked against a run; pre-check and verify also carry the 95 % Wilson
interval of `agreement` (pre-check) and `stance_accuracy` (verify): report only, yt_ai/evals/interval.py.
With the fake provider every pre-check answer is "pass" (the always-pass baseline) and every summary cites each
shown item once (the dev/ci fake, `providers.fake_summary`); the judge answers "same" only for equal titles, otherwise
"unsure" (`providers.fake_judge`).
"""

from __future__ import annotations

import argparse
import asyncio
import json
import logging
import sys
from collections.abc import Awaitable, Callable
from functools import partial
from pathlib import Path

from .. import config
from ..jsonlog import JSONFormatter
from ..providers import FakeProvider, MaskingProvider, Provider, fake_judge, fake_summary, fake_verify, from_settings
from ..providers.fake import Canned
from .explain import SYNTHETIC_MARK, is_synthetic, parse_ids, select_ids
from .interval import file_sha256
from .judge_eval import load_judge_file, run_judge
from .repeat import MAX_REPEAT, aggregate
from .runner import load_file, run_precheck
from .summary_eval import load_summary_file, run_summary
from .verify_eval import load_verify_file, run_verify

BASELINE: dict[str, Canned] = {
    "precheck": {"result": "pass", "reasons": []},
    "summary": fake_summary,
    "judge_same_claim": fake_judge,
    "verify": fake_verify,
}


def provider_for(s: config.Settings) -> Provider:
    """Masked like the app's provider (`from_settings`), the baseline too, so the eval sees what the app sends."""
    return MaskingProvider(FakeProvider(canned=BASELINE)) if s.provider == "fake" else from_settings(s)


async def _closing[S, R](
    run: Callable[[S, config.Settings, Provider], Awaitable[R]], samples: S, settings: config.Settings
) -> R:
    """Runs one evaluation and closes the provider's HTTP client in the same event loop."""
    provider = provider_for(settings)
    try:
        return await run(samples, settings, provider)
    finally:
        await provider.aclose()


def setup_logging() -> None:
    """JSON logs (warnings and up) to stderr, so stdout holds only the report. Called by the CLI entry point only."""
    h = logging.StreamHandler(sys.stderr)
    h.setFormatter(JSONFormatter())
    logging.basicConfig(level=logging.WARNING, handlers=[h], force=True)


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="python -m yt_ai.evals", description="Offline evaluation of an AI task.")
    ap.add_argument("task", choices=["precheck", "summary", "judge", "verify"])
    ap.add_argument("samples", type=Path, help="JSONL file of labelled samples")
    ap.add_argument(
        "--min-agreement",
        type=float,
        default=None,
        help="pre-check, judge, verify: exit 1 when agreement (verify: stance accuracy) is below this (0..1)",
    )
    ap.add_argument(
        "--max-false-same",
        type=int,
        default=None,
        help="judge: exit 1 when more samples than this got a wrong proposed candidate",
    )
    ap.add_argument(
        "--ids",
        default=None,
        help="run only these sample ids, comma-separated (for example p-001,p-003); an unknown id is an error",
    )
    ap.add_argument(
        "--repeat",
        type=int,
        default=1,
        help=f"precheck, verify: run the set this many times (1..{MAX_REPEAT}) and close with min, max and median",
    )
    ap.add_argument(
        "--explain",
        action="store_true",
        help=f"precheck, verify: print the model's reasons (verify: each step); file marked '{SYNTHETIC_MARK}' only",
    )
    args = ap.parse_args(argv)
    if not 1 <= args.repeat <= MAX_REPEAT:
        ap.error(f"--repeat must be between 1 and {MAX_REPEAT}")
    if args.repeat > 1 and args.task not in ("precheck", "verify"):
        ap.error("--repeat applies to precheck and verify only")
    if args.explain and args.task not in ("precheck", "verify"):
        ap.error("--explain applies to precheck and verify only")
    if args.min_agreement is not None and not 0 <= args.min_agreement <= 1:
        ap.error("--min-agreement must be between 0 and 1")

    if args.task == "summary" and args.min_agreement is not None:
        ap.error("--min-agreement applies to precheck, judge and verify only")
    if args.max_false_same is not None and (args.task != "judge" or args.max_false_same < 0):
        ap.error("--max-false-same applies to judge only and must be 0 or more")

    try:
        settings = config.load()
        digest = file_sha256(args.samples)  # the summary line's samples_sha256 (evals/RESULTS.md)
        if args.task == "summary":
            summary_samples = load_summary_file(args.samples)
        elif args.task == "judge":
            judge_samples = load_judge_file(args.samples)
        elif args.task == "verify":
            verify_samples = load_verify_file(args.samples)
        else:
            samples = load_file(args.samples)
        if args.ids is not None:
            ids = parse_ids(args.ids)
            if args.task == "summary":
                summary_samples = select_ids(summary_samples, ids)
            elif args.task == "judge":
                judge_samples = select_ids(judge_samples, ids)
            elif args.task == "verify":
                verify_samples = select_ids(verify_samples, ids)
            else:
                samples = select_ids(samples, ids)
        if args.explain and not is_synthetic(args.samples):
            print(f"error: --explain needs a sample file marked '{SYNTHETIC_MARK}'", file=sys.stderr)
            return 2
    except (OSError, ValueError) as e:  # SampleError and pydantic's ValidationError are ValueErrors
        print(f"error: {e}", file=sys.stderr)
        return 2
    if args.task == "summary":
        sreport = asyncio.run(_closing(run_summary, summary_samples, settings))
        sreport.samples_sha256 = digest
        for line in sreport.lines():
            print(line)
        # Gate (CI-C-008 (9)): after the code check every published marker must point to an item of the snapshot.
        return 1 if sreport.marker_validity not in (None, 1.0) else 0
    if args.task == "judge":
        jreport = asyncio.run(_closing(run_judge, judge_samples, settings))
        jreport.samples_sha256 = digest
        for line in jreport.lines():
            print(line)
        too_low = args.min_agreement is not None and jreport.agreement < args.min_agreement
        too_many = args.max_false_same is not None and jreport.false_same > args.max_false_same
        return 1 if too_low or too_many else 0
    repeat = args.repeat
    worst = 0
    summaries: list[dict[str, object]] = []
    right: list[dict[str, bool]] = []
    for k in range(1, repeat + 1):
        tag = k if repeat > 1 else None
        if args.task == "verify":
            vreport = asyncio.run(_closing(partial(run_verify, explain=args.explain), verify_samples, settings))
            vreport.run = tag
            vreport.samples_sha256 = digest
            for line in vreport.lines():
                print(line, flush=True)
            too_low = args.min_agreement is not None and vreport.stance_accuracy < args.min_agreement
            # Gate (owner decision 2026-12-28 (3)): after the code check every published item is grounded.
            code = 1 if vreport.grounded_rate not in (None, 1.0) or too_low else 0
            summaries.append(vreport.summary())
            right.append({r.id: r.correct for r in vreport.results})
        else:
            report = asyncio.run(_closing(partial(run_precheck, explain=args.explain), samples, settings))
            report.run = tag
            report.samples_sha256 = digest
            for line in report.lines():
                print(line, flush=True)
            code = 1 if args.min_agreement is not None and report.agreement < args.min_agreement else 0
            summaries.append(report.summary())
            right.append({r.id: r.agree for r in report.results})
        worst = max(worst, code)  # with --repeat: 1 when any run fails its gate
    if repeat > 1:
        print(json.dumps({"runs": aggregate(args.task, summaries, right)}, ensure_ascii=False))
    return worst


if __name__ == "__main__":
    setup_logging()
    sys.exit(main())
