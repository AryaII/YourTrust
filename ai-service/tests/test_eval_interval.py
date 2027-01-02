"""The file hash and the Wilson interval of the eval summary lines (owner brief 2027-01-02 (2), item 3 (a)(b);
yt_ai/evals/interval.py). Both are report only: they never change an exit code."""

from __future__ import annotations

import hashlib
import json
import math
from pathlib import Path
from typing import Any

import pytest

from yt_ai.evals import __main__ as cli
from yt_ai.evals.interval import Z95, file_sha256, wilson95

EVALS = Path(__file__).resolve().parents[1] / "evals"


@pytest.fixture
def fake_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("YT_AI_PROVIDER", "fake")


def lines_of(out: str) -> list[dict[str, Any]]:
    return [json.loads(x) for x in out.splitlines()]


def summary_of(out: str) -> dict[str, Any]:
    return next(x["summary"] for x in reversed(lines_of(out)) if "summary" in x)


def sha(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


# ── the interval ─────────────────────────────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize(
    ("k", "n", "expected"),
    [
        (8, 8, [0.6756, 1.0]),  # lower bound n / (n + z^2)
        (0, 8, [0.0, 0.3244]),
        (5, 8, [0.3057, 0.8632]),  # textbook value 0.306 .. 0.863
        (30, 32, [0.7985, 0.9827]),  # round 4, run 1
        (31, 32, [0.8426, 0.9945]),  # round 4, runs 2 and 3
        (23, 32, [0.5463, 0.8444]),  # round 1 and round 2, run 1
    ],
)
def test_fr_bt_11_eval_wilson95_known_values(k: int, n: int, expected: list[float]) -> None:
    assert wilson95(k, n) == expected


def test_fr_bt_11_eval_wilson95_is_symmetric_contains_the_estimate_and_narrows_with_n() -> None:
    for n in (1, 4, 8, 32, 100):
        for k in range(n + 1):
            lo, hi = wilson95(k, n) or [math.nan, math.nan]
            assert 0.0 <= lo <= k / n <= hi <= 1.0
            lo2, hi2 = wilson95(n - k, n) or [math.nan, math.nan]
            assert lo == pytest.approx(1 - hi2, abs=1e-4) and hi == pytest.approx(1 - lo2, abs=1e-4)
    w8, w32 = wilson95(6, 8), wilson95(24, 32)
    assert w8 is not None and w32 is not None and w32[1] - w32[0] < w8[1] - w8[0]
    assert Z95 == pytest.approx(1.96, abs=1e-3)


def test_fr_bt_11_eval_wilson95_no_samples_is_null_and_bad_counts_raise() -> None:
    assert wilson95(0, 0) is None
    with pytest.raises(ValueError):
        wilson95(9, 8)
    with pytest.raises(ValueError):
        wilson95(-1, 8)


def test_fr_bt_11_eval_file_sha256_is_the_hash_of_the_bytes(tmp_path: Path) -> None:
    for name in ("verify.sample.jsonl", "precheck.sample.jsonl"):
        assert file_sha256(EVALS / name) == sha(EVALS / name)
    f = tmp_path / "x.jsonl"
    f.write_bytes(b"")
    assert file_sha256(f) == hashlib.sha256(b"").hexdigest()
    f.write_bytes(b"# a comment changes the hash too\n")
    assert file_sha256(f) != hashlib.sha256(b"").hexdigest()


# ── the summary lines ────────────────────────────────────────────────────────────────────────────────────────────
def test_fr_bt_11_eval_verify_summary_carries_hash_and_interval(
    fake_env: None, capsys: pytest.CaptureFixture[str]
) -> None:
    path = EVALS / "verify.sample.jsonl"
    assert cli.main(["verify", str(path)]) == 0
    out = lines_of(capsys.readouterr().out)
    s = out[-1]["summary"]
    correct = sum(x["sample"]["correct"] for x in out if "sample" in x)
    assert s["samples_sha256"] == sha(path)
    assert s["stance_accuracy_wilson95"] == wilson95(correct, s["samples"])
    lo, hi = s["stance_accuracy_wilson95"]
    assert lo <= s["stance_accuracy"] <= hi


def test_fr_bt_5_eval_precheck_summary_carries_hash_and_interval(
    fake_env: None, capsys: pytest.CaptureFixture[str]
) -> None:
    path = EVALS / "precheck.sample.jsonl"
    assert cli.main(["precheck", str(path)]) == 0
    s = summary_of(capsys.readouterr().out)
    assert s["samples_sha256"] == sha(path)
    assert s["agreement_wilson95"] == wilson95(s["agreed"], s["samples"])


@pytest.mark.parametrize(("task", "name"), [("judge", "judge.sample.jsonl"), ("summary", "summary.sample.jsonl")])
def test_eval_judge_and_summary_summaries_carry_the_hash(
    fake_env: None, capsys: pytest.CaptureFixture[str], task: str, name: str
) -> None:
    path = EVALS / name
    cli.main([task, str(path)])
    s = summary_of(capsys.readouterr().out)
    assert s["samples_sha256"] == sha(path)


def test_fr_bt_11_eval_hash_is_of_the_whole_file_whatever_ids_selects(
    fake_env: None, capsys: pytest.CaptureFixture[str]
) -> None:
    path = EVALS / "verify.sample.jsonl"
    assert cli.main(["verify", str(path), "--ids", "v-001,v-002"]) == 0
    s = summary_of(capsys.readouterr().out)
    assert s["samples"] == 2 and s["samples_sha256"] == sha(path)


def test_fr_bt_11_eval_repeat_line_carries_hash_and_each_runs_interval(
    fake_env: None, capsys: pytest.CaptureFixture[str]
) -> None:
    path = EVALS / "verify.sample.jsonl"
    assert cli.main(["verify", str(path), "--ids", "v-001,v-002,v-022", "--repeat", "2"]) == 0
    out = lines_of(capsys.readouterr().out)
    per_run = [x["summary"]["stance_accuracy_wilson95"] for x in out if "summary" in x]
    runs = out[-1]["runs"]
    assert runs["samples_sha256"] == sha(path)
    assert runs["figures"]["stance_accuracy"]["wilson95"] == per_run and len(per_run) == 2
    assert "wilson95" not in runs["figures"]["grounded_rate"]


def test_fr_bt_5_eval_precheck_repeat_line_carries_each_runs_interval(
    fake_env: None, capsys: pytest.CaptureFixture[str]
) -> None:
    path = EVALS / "precheck.sample.jsonl"
    assert cli.main(["precheck", str(path), "--repeat", "2"]) == 0
    out = lines_of(capsys.readouterr().out)
    per_run = [x["summary"]["agreement_wilson95"] for x in out if "summary" in x]
    runs = out[-1]["runs"]
    assert runs["figures"]["agreement"]["wilson95"] == per_run and runs["samples_sha256"] == sha(path)


def test_fr_bt_5_eval_interval_is_never_a_gate(fake_env: None, capsys: pytest.CaptureFixture[str]) -> None:
    # The fake pre-check agrees on 4 of 8 (always "pass"): the gate reads the point estimate, never the interval,
    # so 0.5 passes --min-agreement 0.5 although the interval's lower bound is far below it.
    path = EVALS / "precheck.sample.jsonl"
    assert cli.main(["precheck", str(path), "--min-agreement", "0.5"]) == 0
    s = summary_of(capsys.readouterr().out)
    assert s["agreement"] == 0.5 and s["agreement_wilson95"][0] < 0.5
    assert cli.main(["precheck", str(path), "--min-agreement", "0.51"]) == 1
    s = summary_of(capsys.readouterr().out)
    assert s["agreement_wilson95"][1] > 0.51  # the upper bound is above the bar, and still exit 1


# ── the ledger (evals/RESULTS.md) ────────────────────────────────────────────────────────────────────────────────
def _versions() -> list[tuple[str, str, str]]:
    """(file, sha256, "as of" cell) of each row of the ledger's "File versions" table."""
    text = (EVALS / "RESULTS.md").read_text(encoding="utf-8")
    table = text.split("## File versions", 1)[1]
    out = []
    for line in table.splitlines():
        cells = [c.strip().strip("`") for c in line.strip().strip("|").split("|")]
        if len(cells) == 4 and len(cells[1]) == 64:
            out.append((cells[0], cells[1], cells[2]))
    return out


def test_eval_ledger_current_hashes_are_the_files_on_disk() -> None:
    # An evals file that changes without a new line in "File versions" fails here: every ledger row must name the
    # bytes its run read.
    current = {f: h for f, h, as_of in _versions() if "(current)" in as_of}
    assert set(current) == {p.name for p in EVALS.glob("*.jsonl")}
    for name, digest in current.items():
        assert file_sha256(EVALS / name) == digest, name


def test_eval_ledger_rows_name_a_known_file_version() -> None:
    text = (EVALS / "RESULTS.md").read_text(encoding="utf-8")
    section = text.split("## Rows", 1)[1].split("## Pending", 1)[0]
    rows = [ln for ln in section.splitlines() if ln.startswith("| ") and ln.split("|")[1].strip().isdigit()]
    owner = {h[:12]: f for f, h, _ in _versions()}  # short hash -> the file whose bytes it is
    assert len(rows) >= 8
    for r in rows:
        file_cell = r.split("|")[7]
        named = [s for s in owner if f"`{s}`" in file_cell]
        assert len(named) == 1, r
        # the hash must belong to the file the row names, not to any file of the ledger
        assert file_cell.strip().startswith(f"`{owner[named[0]]}`"), r
