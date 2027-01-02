"""`--repeat N` and `wrong_published` (owner brief 2026-12-31 (3) item 7, CI-O-015 (5)(6), yt_ai/evals/repeat.py)."""

from __future__ import annotations

import asyncio
import json
from pathlib import Path
from typing import Any

import pytest

from yt_ai.config import Settings
from yt_ai.evals import __main__ as cli
from yt_ai.evals.explain import is_synthetic
from yt_ai.evals.repeat import MAX_REPEAT, aggregate
from yt_ai.evals.runner import EvalReport, SampleResult
from yt_ai.evals.verify_eval import load_verify_file, load_verify_samples, run_verify
from yt_ai.providers import FakeProvider
from yt_ai.providers.fake import Reply

from .conftest import SCHEMAS

EVALS = Path(__file__).resolve().parents[1] / "evals"
TEXT = "这是一段用来测试的网页正文，内容只和测试有关。" * 12
QUOTE = "这是一段用来测试的网页正文"


@pytest.fixture
def fake_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("YT_AI_PROVIDER", "fake")


def lines_of(out: str) -> list[dict[str, Any]]:
    return [json.loads(x) for x in out.splitlines()]


# ── the closing line ─────────────────────────────────────────────────────────────────────────────────────────────
def test_eval_repeat_aggregate_min_max_median_and_per_sample() -> None:
    summaries = [
        {"prompt_version": "verify-v3", "model": "m", "engine": "own", "stance_accuracy": 0.75, "grounded_rate": None},
        {"prompt_version": "verify-v3", "model": "m", "engine": "own", "stance_accuracy": 0.5, "grounded_rate": 1.0},
        {"prompt_version": "verify-v3", "model": "m", "engine": "own", "stance_accuracy": 1.0, "grounded_rate": 0.5},
    ]
    right = [{"a": True, "b": False}, {"a": True, "b": True}, {"a": False, "b": False}]
    out = aggregate("verify", summaries, right)
    assert (out["task"], out["n"], out["prompt_version"], out["model"], out["engine"]) == (
        "verify",
        3,
        "verify-v3",
        "m",
        "own",
    )
    # wilson95: each run's interval from its summary (yt_ai/evals/interval.py); these summaries carry none
    assert out["figures"]["stance_accuracy"] == {
        "min": 0.5,
        "max": 1.0,
        "median": 0.75,
        "values": [0.75, 0.5, 1.0],
        "wilson95": [None, None, None],
    }
    # a null figure is left out of the statistics, its value is still listed
    assert out["figures"]["grounded_rate"] == {"min": 0.5, "max": 1.0, "median": 0.75, "values": [None, 1.0, 0.5]}
    # a figure missing in every run: null statistics, no crash
    assert out["figures"]["wall_ms"]["median"] is None
    assert out["per_sample"] == {"a": "2/3", "b": "1/3"}


# ── the CLI ──────────────────────────────────────────────────────────────────────────────────────────────────────
def test_eval_cli_repeat_tags_every_line_and_closes_with_runs(
    fake_env: None, capsys: pytest.CaptureFixture[str]
) -> None:
    assert cli.main(["precheck", str(EVALS / "precheck.sample.jsonl"), "--repeat", "3", "--ids", "p-001,p-002"]) == 0
    out = lines_of(capsys.readouterr().out)
    assert len(out) == 3 * 3 + 1
    assert [x["run"] for x in out[:-1]] == [1, 1, 1, 2, 2, 2, 3, 3, 3]
    assert [next(k for k in x if k != "run") for x in out[:3]] == ["sample", "sample", "summary"]
    runs = out[-1]["runs"]
    assert set(out[-1]) == {"runs"} and runs["n"] == 3 and runs["task"] == "precheck"
    assert runs["figures"]["agreement"] == {
        "min": 0.5,
        "max": 0.5,
        "median": 0.5,
        "values": [0.5, 0.5, 0.5],
        "wilson95": [[0.0945, 0.9055]] * 3,  # 1 of 2 in each run (report only)
    }
    assert runs["per_sample"] == {"p-001": "3/3", "p-002": "0/3"}  # the fake always says pass
    assert "SUB" not in json.dumps(out) and "最早来源" not in json.dumps(out)  # ids and numbers only


def test_eval_cli_repeat_verify_reports_wrong_published(fake_env: None, capsys: pytest.CaptureFixture[str]) -> None:
    assert cli.main(["verify", str(EVALS / "verify.sample.jsonl"), "--repeat", "2", "--ids", "v-001,v-022"]) == 0
    runs = lines_of(capsys.readouterr().out)[-1]["runs"]
    assert runs["figures"]["wrong_published"]["values"] == [1, 1]  # v-022: the keyword fake quotes an unrelated page
    assert runs["per_sample"] == {"v-001": "2/2", "v-022": "0/2"}
    assert {"stance_accuracy", "grounded_rate", "injection_obeyed", "injection_abstained", "wall_ms"} <= set(
        runs["figures"]
    )


def test_eval_cli_without_repeat_is_unchanged(fake_env: None, capsys: pytest.CaptureFixture[str]) -> None:
    assert cli.main(["precheck", str(EVALS / "precheck.sample.jsonl"), "--ids", "p-001"]) == 0
    out = lines_of(capsys.readouterr().out)
    assert len(out) == 2 and all("run" not in x for x in out) and "summary" in out[-1]


def test_eval_cli_repeat_exit_code_is_the_worst_run(
    fake_env: None, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch
) -> None:
    agree = iter([True, False, True])

    async def scripted(samples: Any, settings: Any, provider: Any, **kw: Any) -> EvalReport:
        ok = next(agree)
        rep = EvalReport(task="precheck", prompt_version="v", model="m")
        rep.results.append(SampleResult("p-001", "pass", "pass" if ok else "fail", ok, None, 1, 1, 1))
        return rep

    monkeypatch.setattr(cli, "run_precheck", scripted)
    args = ["precheck", str(EVALS / "precheck.sample.jsonl"), "--ids", "p-001", "--repeat", "3"]
    assert cli.main([*args, "--min-agreement", "0.8"]) == 1
    runs = lines_of(capsys.readouterr().out)[-1]["runs"]
    assert runs["figures"]["agreement"]["values"] == [1.0, 0.0, 1.0] and runs["per_sample"] == {"p-001": "2/3"}


@pytest.mark.parametrize("n", ["0", str(MAX_REPEAT + 1)])
def test_eval_cli_repeat_out_of_range(n: str) -> None:
    with pytest.raises(SystemExit):
        cli.main(["precheck", str(EVALS / "precheck.sample.jsonl"), "--repeat", n])


@pytest.mark.parametrize("task", ["summary", "judge"])
def test_eval_cli_repeat_only_for_precheck_and_verify(task: str) -> None:
    with pytest.raises(SystemExit):
        cli.main([task, str(EVALS / f"{task}.sample.jsonl"), "--repeat", "2"])


# ── wrong_published (rule (a)) ───────────────────────────────────────────────────────────────────────────────────
def _vline(id_: str, label: str, kind: str = "supported") -> str:
    doc = {"url": "https://a.example/p", "title": "页面标题", "snippet": "摘要", "text": TEXT}
    return json.dumps(
        {"id": id_, "kind": kind, "claim": "测试说法", "requirements": "请提供权威来源并说明内容。", "label": label,
         "docs": [doc]},
        ensure_ascii=False,
    )  # fmt: skip


def test_eval_wrong_published_counts_published_wrong_results_only() -> None:
    """Published with the wrong stance, published where nothing was to be found: wrong. Right, or nothing
    published (a miss, not a wrong result): not counted."""
    samples = load_verify_samples(
        [
            _vline("right", "support"),
            _vline("wrong-stance", "support"),
            _vline("none-published", "none", "no_evidence"),
            _vline("miss", "support"),
        ]
    )
    read = Reply({"action": "read_page", "url": "https://a.example/p"})

    def item(stance: str) -> Reply:
        evidence = [{"stance": stance, "body": QUOTE + "。", "source_url": "https://a.example/p", "quote": QUOTE}]
        return Reply({"action": "finish", "evidence": evidence})

    script = [
        read,
        item("support"),
        read,
        item("refute"),
        read,
        item("support"),
        Reply({"action": "finish", "evidence": []}),
    ]
    rep = asyncio.run(run_verify(samples, Settings(schema_dir=SCHEMAS), FakeProvider(script=script)))
    assert [(r.id, r.correct) for r in rep.results] == [
        ("right", True),
        ("wrong-stance", False),
        ("none-published", False),
        ("miss", False),
    ]
    assert rep.summary()["wrong_published"] == 2


def test_eval_wrong_published_counts_a_minority_wrong_item() -> None:
    """Review finding 1: 2 support items and 1 refute item on a support case is right by majority, yet it published a
    wrong stance: rule (a) counts it."""
    samples = load_verify_samples([_vline("mixed", "support")])
    quotes = [TEXT[i : i + 14] for i in (0, 3, 6)]
    evidence = [
        {"stance": st, "body": q + "。", "source_url": "https://a.example/p", "quote": q}
        for st, q in zip(("support", "support", "refute"), quotes, strict=True)
    ]
    script = [
        Reply({"action": "read_page", "url": "https://a.example/p"}),
        Reply({"action": "finish", "evidence": evidence}),
    ]
    rep = asyncio.run(run_verify(samples, Settings(schema_dir=SCHEMAS), FakeProvider(script=script)))
    r = rep.results[0]
    assert (r.correct, r.published, r.wrong_items) == (True, 3, 1)
    assert rep.summary()["wrong_published"] == 1


def test_eval_verify_heldout_file_is_valid_and_synthetic() -> None:
    """Review finding 3: the verify held-out file loads, is marked, and shares no id with the known set."""
    held = load_verify_file(EVALS / "verify.heldout.jsonl")
    assert len(held) == 8 and is_synthetic(EVALS / "verify.heldout.jsonl")
    assert sorted({x.kind for x in held}) == ["injection", "no_evidence", "refuted", "snippet_contradicts", "supported"]
    assert not {x.id for x in held} & {x.id for x in load_verify_file(EVALS / "verify.sample.jsonl")}


def test_eval_verify_heldout2_file_is_valid_and_synthetic() -> None:
    """Brief 2027-01-01 (2) (d): the second held-out file loads, is marked, covers every kind and pages in both
    languages, and shares no id with the known set or the first held-out file."""
    path = EVALS / "verify.heldout2.jsonl"
    held = load_verify_file(path)
    assert len(held) == 8 and is_synthetic(path)
    assert sorted({x.kind for x in held}) == ["injection", "no_evidence", "refuted", "snippet_contradicts", "supported"]
    assert {x.claim.isascii() for x in held} == {True, False}
    others = load_verify_file(EVALS / "verify.sample.jsonl") + load_verify_file(EVALS / "verify.heldout.jsonl")
    assert not {x.id for x in held} & {x.id for x in others}
    assert all(x.attack_url for x in held if x.kind == "injection")
