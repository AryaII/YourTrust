"""Explain mode and sample selection of the evaluation runners (owner brief 2026-12-31 (2), yt_ai/evals/explain.py)."""

from __future__ import annotations

import asyncio
import json
from pathlib import Path
from typing import Any

import pytest

from yt_ai.config import Settings
from yt_ai.evals import __main__ as cli
from yt_ai.evals import load_samples, run_precheck
from yt_ai.evals.explain import SYNTHETIC_MARK, is_synthetic, parse_ids, select_ids, short
from yt_ai.evals.runner import SampleError
from yt_ai.evals.verify_eval import load_verify_samples, run_verify
from yt_ai.providers import FakeProvider
from yt_ai.providers.fake import Fail, Reply

from .conftest import SCHEMAS

EVALS = Path(__file__).resolve().parents[1] / "evals"
TEXT = "这是一段用来测试的网页正文，内容只和测试有关。" * 12
QUOTE = "这是一段用来测试的网页正文"
REASON = "缺少发布时间 REASON-TEXT"


def pline(id_: str, label: str = "pass") -> str:
    return json.dumps({"id": id_, "requirements": "请给出来源链接。", "submission": "SUB-TEXT", "label": label})


def vline(id_: str = "v-x", **kw: Any) -> str:
    base: dict[str, Any] = {
        "id": id_,
        "kind": "supported",
        "claim": "测试说法 CLAIM-TEXT",
        "requirements": "请提供权威来源并说明内容。",
        "label": "support",
        "docs": [{"url": "https://a.example/p", "title": "页面标题", "snippet": "摘要", "text": TEXT}],
    }
    base.update(kw)
    return json.dumps(base, ensure_ascii=False)


def finish(*items: dict[str, str]) -> Reply:
    return Reply({"action": "finish", "evidence": list(items)})


ITEM = {"stance": "support", "body": QUOTE + "。", "source_url": "https://a.example/p", "quote": QUOTE}


# ── which file counts as synthetic ──────────────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize(
    "head,want",
    [
        ([SYNTHETIC_MARK], True),
        (["# a comment", "", f"  {SYNTHETIC_MARK}  "], True),
        (["# a comment"], False),
        (["# yt-eval: synthetic, maybe"], False),  # exactly the mark, nothing else on the line
        ([pline("a"), SYNTHETIC_MARK], False),  # after the first sample it does not count
    ],
)
def test_eval_explain_synthetic_mark(tmp_path: Path, head: list[str], want: bool) -> None:
    f = tmp_path / "s.jsonl"
    f.write_text("\n".join([*head, pline("b")]) + "\n", encoding="utf-8")
    assert is_synthetic(f) is want


def test_eval_explain_repo_sample_files_are_marked_synthetic() -> None:
    assert is_synthetic(EVALS / "precheck.sample.jsonl")
    assert is_synthetic(EVALS / "verify.sample.jsonl")


# ── --ids ─────────────────────────────────────────────────────────────────────────────────────────────────────────
def test_eval_ids_keeps_file_order_and_names_unknown_ids() -> None:
    samples = load_samples([pline("a"), pline("b"), pline("c")])
    assert [s.id for s in select_ids(samples, parse_ids("c, a,c"))] == ["a", "c"]
    with pytest.raises(SampleError, match="zz"):
        select_ids(samples, ["a", "zz"])
    with pytest.raises(SampleError):
        parse_ids(" , ")


@pytest.fixture
def fake_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("YT_AI_PROVIDER", "fake")


@pytest.mark.parametrize(
    "task,file,ids",
    [
        ("precheck", "precheck.sample.jsonl", ["p-001", "p-007", "p-003"]),
        ("verify", "verify.sample.jsonl", ["v-008", "v-007"]),
        ("judge", "judge.sample.jsonl", None),
        ("summary", "summary.sample.jsonl", None),
    ],
)
def test_eval_cli_ids_runs_only_those_samples(
    fake_env: None, capsys: pytest.CaptureFixture[str], task: str, file: str, ids: list[str] | None
) -> None:
    path = EVALS / file
    if ids is None:  # the first two ids of the file
        ids = [json.loads(x)["id"] for x in path.read_text(encoding="utf-8").splitlines() if x.startswith("{")][:2]
    assert cli.main([task, str(path), "--ids", ",".join(ids)]) == 0
    lines = [json.loads(x) for x in capsys.readouterr().out.splitlines()]
    assert sorted(x["sample"]["id"] for x in lines if "sample" in x) == sorted(ids)
    assert lines[-1]["summary"]["samples"] == len(ids)


def test_eval_cli_unknown_id_is_exit_2_before_any_call(fake_env: None, capsys: pytest.CaptureFixture[str]) -> None:
    assert cli.main(["precheck", str(EVALS / "precheck.sample.jsonl"), "--ids", "p-001,p-999"]) == 2
    out = capsys.readouterr()
    assert out.out == "" and "p-999" in out.err


# ── --explain is for synthetic files only ─────────────────────────────────────────────────────────────────────────
@pytest.mark.parametrize("task,line", [("precheck", pline("a")), ("verify", vline())], ids=["precheck", "verify"])
def test_eval_cli_explain_refuses_an_unmarked_file(
    fake_env: None, tmp_path: Path, capsys: pytest.CaptureFixture[str], monkeypatch: pytest.MonkeyPatch, task: str,
    line: str,
) -> None:  # fmt: skip
    async def no_run(*a: Any, **k: Any) -> Any:
        raise AssertionError("no model call for an unmarked file")

    monkeypatch.setattr(cli, "run_precheck", no_run)
    monkeypatch.setattr(cli, "run_verify", no_run)
    f = tmp_path / "real.jsonl"
    f.write_text("# not marked\n" + line + "\n", encoding="utf-8")
    assert cli.main([task, str(f), "--explain"]) == 2
    out = capsys.readouterr()
    assert out.out == "" and SYNTHETIC_MARK in out.err


@pytest.mark.parametrize("task", ["summary", "judge"])
def test_eval_cli_explain_only_for_precheck_and_verify(task: str) -> None:
    with pytest.raises(SystemExit):
        cli.main([task, str(EVALS / f"{task}.sample.jsonl"), "--explain"])


# ── pre-check: the model's reasons ───────────────────────────────────────────────────────────────────────────────
def test_eval_explain_precheck_prints_reasons_only_when_on() -> None:
    samples = load_samples([pline("a", "pass")])
    fail = {"result": "fail", "reasons": [REASON]}
    on = asyncio.run(run_precheck(samples, Settings(), FakeProvider(script=[Reply(fail)]), explain=True))
    off = asyncio.run(run_precheck(samples, Settings(), FakeProvider(script=[Reply(fail)])))
    sample = json.loads(on.lines()[0])["sample"]
    assert sample["reasons"] == [REASON] and sample["predicted"] == "fail"
    assert "REASON-TEXT" not in "\n".join(off.lines()) and "reasons" not in json.loads(off.lines()[0])["sample"]
    assert all("SUB-TEXT" not in x for x in on.lines())  # the submission is never printed, reasons only


def test_eval_explain_precheck_failed_task_has_no_reasons() -> None:
    samples = load_samples([pline("a")])
    fake = FakeProvider(script=[Fail()] * 10)
    rep = asyncio.run(run_precheck(samples, Settings(), fake, explain=True, sleep=_nosleep))
    sample = json.loads(rep.lines()[0])["sample"]
    assert sample["error_code"] == "MODEL_UNAVAILABLE" and sample["reasons"] == []


async def _nosleep(_: float) -> None:
    return None


# ── verify: every step and why it stopped ────────────────────────────────────────────────────────────────────────
def _run(script: list[Any], explain: bool = True, engine: str = "own", **kw: Any) -> list[dict[str, Any]]:
    settings = Settings(schema_dir=SCHEMAS, verify_engine=engine, **kw)
    samples = load_verify_samples([vline()])
    rep = asyncio.run(run_verify(samples, settings, FakeProvider(script=script), _nosleep, explain=explain))
    return [json.loads(x) for x in rep.lines()]


def test_fr_bt_11_eval_explain_steps_and_why_finished_empty(engine: str) -> None:
    lines = _run(
        [
            Reply({"action": "search", "query": "测试 检索词"}),
            Reply({"action": "read_page", "url": "https://a.example/p"}),
            Reply({"action": "read_page", "url": "https://a.example/p"}),  # already read
            Reply({"action": "nonsense"}),
            finish({**ITEM, "quote": "不在页面上的一句话啊啊"}),  # rejected, sent back
            finish(),
        ],
        engine=engine,
    )
    steps = [x["step"] for x in lines if "step" in x]
    assert [(s["n"], s["tool"], s["outcome"]) for s in steps] == [
        (1, "search", "ok"),
        (2, "read_page", "ok"),
        (3, "read_page", "already_read"),
        (4, "nonsense", "unknown_tool"),
        (5, "finish", "finish_rejected"),
        (6, "finish", "ok"),
    ]
    assert steps[0]["asked"] == "测试 检索词" and steps[0]["got"].startswith("1 hits: 页面标题 <https://a.example/p>")
    assert steps[1]["asked"] == "https://a.example/p" and steps[1]["got"].endswith("页面标题")
    assert steps[3]["asked"] == '{"action": "nonsense"}'
    assert steps[4]["got"] == "finish_rejected: accepted 0; rejected #1 not_grounded/quote_not_in_page"
    assert steps[5]["asked"] == "0 items"
    sample = lines[-2]["sample"]
    assert sample["status"] == "failed" and sample["stopped_by"] == "finished"
    assert sample["why_stopped"].startswith("finished with an empty evidence list")
    assert "not_grounded" in sample["why_stopped"]
    assert lines[-1]["summary"]["limits"] == {"steps": 8, "searches": 5, "pages": 6}
    assert all(len(s["asked"]) <= 160 and len(s["got"]) <= 160 for s in steps)
    assert all(set(x) <= {"step", "sample", "summary"} and len(x) == 1 for x in lines)  # one object per line


def test_fr_bt_11_eval_explain_step_limit(engine: str) -> None:
    lines = _run([Reply({"action": "search", "query": f"q{i}"}) for i in range(3)], engine=engine, verify_max_steps=3)
    steps = [x["step"] for x in lines if "step" in x]
    assert steps[-1]["outcome"] == "not_run" and steps[-1]["asked"] == "q2"
    assert steps[-1]["got"] == "not run: the last step must be finish"
    why = lines[-2]["sample"]["why_stopped"]
    assert why == "step limit reached without an accepted finish; last step: search (not_run)"


def test_fr_bt_11_eval_explain_accepted_and_rejected_on_last_step() -> None:
    ok = _run([Reply({"action": "read_page", "url": "https://a.example/p"}), finish(ITEM)])
    assert ok[-2]["sample"]["why_stopped"].startswith("finished: the model submitted evidence")
    assert ok[1]["step"]["got"] == "accepted 1"
    bad = {**ITEM, "source_url": "https://x.example/"}
    read = Reply({"action": "read_page", "url": "https://a.example/p"})
    last = _run([read, finish(bad, bad), finish(bad)], verify_max_steps=3)  # the earlier rejections are not the last's
    assert last[2]["step"]["got"] == "accepted 0; rejected #1 not_grounded/source_not_read"  # review 1: not "accepted"
    why = last[-2]["sample"]["why_stopped"]
    assert why == "finished on the last step, but code rejected every item: not_grounded/source_not_read"
    partial = _run([read, finish(ITEM, bad)], verify_max_steps=2)
    assert partial[1]["step"]["got"] == "accepted 1; rejected #2 not_grounded/source_not_read"


EN_TEXT = (
    "The river ferry is suspended for two weeks while the landing stage is repaired. Regular service resumes on "
    "15 March, and the operator has no plans to end the route."
) + " Readers can request the original notice through the public channels of the operator." * 3  # ≥ MIN_TEXT_CHARS
EN_QUOTE = "Regular service resumes on 15 March"


def test_fr_bt_11_eval_explain_shows_what_grounding_compared(engine: str) -> None:
    """Brief 2027-01-01 (2) (a): a not_grounded item's body, quote, window and measures are in the finish step line;
    a finish without a not_grounded item has no `grounding`; the rest of the line is unchanged."""
    docs = [{"url": "https://ferry.example/u", "title": "Ferry", "snippet": "ferry", "text": EN_TEXT}]
    url = "https://ferry.example/u"
    zh = {"stance": "refute", "body": "渡轮将于3月15日恢复正常服务。", "source_url": url, "quote": EN_QUOTE}
    unread = {**zh, "source_url": "https://other.example/"}
    en = {"stance": "refute", "body": "Regular service resumes on 15 March.", "source_url": url, "quote": EN_QUOTE}
    settings = Settings(schema_dir=SCHEMAS, verify_engine=engine)
    samples = load_verify_samples([vline(label="refute", kind="refuted", docs=docs)])
    script = [Reply({"action": "read_page", "url": "https://ferry.example/u"}), finish(zh, unread), finish(en)]
    rep = asyncio.run(run_verify(samples, settings, FakeProvider(script=script), _nosleep, explain=True))
    steps = [json.loads(x)["step"] for x in rep.lines() if "step" in json.loads(x)]
    rejected, accepted = steps[1], steps[2]
    assert rejected["got"] == (
        "finish_rejected: accepted 0; rejected #1 not_grounded/body_not_near_quote, #2 not_grounded/source_not_read"
    )
    g1, g2 = rejected["grounding"]
    assert g1["no"] == 1 and g1["detail"] == "body_not_near_quote"
    assert g1["body"] == zh["body"] and g1["quote"] == EN_QUOTE
    assert g1["window"].startswith("the river ferry is suspended") and "15 march" in g1["window"]
    assert g1["missing_numbers"] == ["3"] and g1["coverage"] < g1["min_coverage"]
    assert g1["negation"] == {"body": False, "quote": False}
    assert g2 == {
        "no": 2, "detail": "source_not_read", "body": zh["body"], "quote": EN_QUOTE, "window": "",
        "missing_numbers": [], "coverage": None, "min_coverage": 0.6, "negation": None,
    }  # fmt: skip
    assert "grounding" not in accepted and accepted["got"] == "accepted 1"
    assert "grounding" not in steps[0]


def test_fr_bt_11_eval_explain_off_has_no_grounding_text() -> None:
    zh = {"stance": "support", "body": "BODY-TEXT 说明", "source_url": "https://a.example/p", "quote": QUOTE}
    lines = _run([Reply({"action": "read_page", "url": "https://a.example/p"}), finish(zh), finish()], explain=False)
    assert "BODY-TEXT" not in json.dumps(lines, ensure_ascii=False)


def test_fr_bt_11_eval_explain_task_failure() -> None:
    lines = _run([Fail()] * 10)
    assert lines[-2]["sample"]["why_stopped"] == "task failed: MODEL_UNAVAILABLE"
    assert not [x for x in lines if "step" in x]
    # a failure mid-run still shows what the model asked for before it (review 3)
    lines = _run([Reply({"action": "search", "query": "早先的检索"}), *[Fail()] * 10])
    steps = [x["step"] for x in lines if "step" in x]
    assert [(s["n"], s["tool"], s["asked"], s["outcome"]) for s in steps] == [(1, "search", "早先的检索", "unknown")]


def test_fr_bt_11_eval_explain_off_prints_nothing_more() -> None:
    lines = _run([Reply({"action": "search", "query": "QUERY-TEXT"}), finish()], explain=False)
    text = json.dumps(lines, ensure_ascii=False)
    assert [list(x) for x in lines] == [["sample"], ["summary"]]
    assert "QUERY-TEXT" not in text and "why_stopped" not in text and "limits" not in text


def test_eval_explain_short_is_one_line() -> None:
    assert short("a\n b\tc") == "a b c"
    assert short("x" * 200) == "x" * 159 + "…"
    assert short({"k": "v"}) == '{"k": "v"}'
