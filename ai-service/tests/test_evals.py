"""PR 4: offline eval runner. Sample loading, agreement through the real pre-check handler with a scripted fake
provider, failures counted as disagreements, no sample text in the report, and the CLI exit codes."""

from __future__ import annotations

import asyncio
import json
from pathlib import Path

import pytest

from yt_ai.config import Settings
from yt_ai.evals import SampleError, load_file, load_samples, run_precheck
from yt_ai.evals.__main__ import main
from yt_ai.providers import FakeProvider
from yt_ai.providers.fake import Fail, Reply
from yt_ai.tasks import precheck

SAMPLES_FILE = Path(__file__).resolve().parents[1] / "evals" / "precheck.sample.jsonl"
SECRET_REQ = "验收标准秘密文字 REQ-TEXT"
SECRET_SUB = "提交内容秘密文字 SUB-TEXT"
SECRET_REASON = "理由里的秘密文字 REASON-TEXT"
PASS = {"result": "pass", "reasons": []}
FAIL = {"result": "fail", "reasons": [SECRET_REASON]}


def line(id_: str, label: str, **kw: object) -> str:
    d: dict[str, object] = {"id": id_, "requirements": SECRET_REQ, "submission": SECRET_SUB, "label": label}
    d.update(kw)
    return json.dumps(d, ensure_ascii=False)


class Sleeps:
    def __init__(self) -> None:
        self.delays: list[float] = []

    async def __call__(self, d: float) -> None:
        self.delays.append(d)


# ── samples ──────────────────────────────────────────────────────────────────────────────────────────────────────


def test_eval_load_samples_skips_comments_and_blanks() -> None:
    s = load_samples(["# comment", "", line("a", "pass"), "   ", line("b", "fail", round=3)])
    assert [(x.id, x.label, x.round) for x in s] == [("a", "pass", 1), ("b", "fail", 3)]


@pytest.mark.parametrize(
    "bad",
    [
        "{not json " + SECRET_SUB,
        line("a", "maybe"),
        line("a", "pass", round=4),
        line("a", "pass", extra="x"),
        line("bad id!", "pass"),
        json.dumps({"id": "a", "label": "pass", "submission": SECRET_SUB}, ensure_ascii=False),
    ],
)
def test_eval_load_samples_rejects_bad_lines_naming_the_line_not_the_text(bad: str) -> None:
    with pytest.raises(SampleError) as ei:
        load_samples([line("ok", "pass"), bad])
    msg = str(ei.value)
    assert msg.startswith("line 2:")
    assert "SUB-TEXT" not in msg and "REQ-TEXT" not in msg


def test_eval_load_samples_rejects_duplicates_and_empty() -> None:
    with pytest.raises(SampleError, match="duplicate id a"):
        load_samples([line("a", "pass"), line("a", "fail")])
    with pytest.raises(SampleError, match="no samples"):
        load_samples(["# only a comment"])


def test_eval_repo_sample_file_is_valid() -> None:
    s = load_file(SAMPLES_FILE)
    assert len(s) >= 8 and {x.label for x in s} == {"pass", "fail"}


# ── runner ───────────────────────────────────────────────────────────────────────────────────────────────────────


def test_eval_agreement_through_the_real_precheck_handler() -> None:
    samples = load_samples(
        [line("a", "pass"), line("b", "fail"), line("c", "fail", round=2), line("d", "pass"), line("e", "pass")]
    )
    fake = FakeProvider(
        script=[
            Reply(PASS, 100, 10),  # a: agree
            Reply(FAIL, 100, 10),  # b: agree
            Reply(PASS, 100, 10),  # c: disagree
            Reply({"result": "pass", "extra": 1}, 100, 10),  # d: invalid, then repaired: agree
            Reply(PASS, 100, 10),
            Reply({}, 100, 10),  # e: invalid twice -> INVALID_OUTPUT
            Reply({"result": "ok"}, 100, 10),
        ]
    )
    rep = asyncio.run(run_precheck(samples, Settings(), fake, sleep=Sleeps()))
    assert [(r.id, r.predicted, r.agree, r.error_code) for r in rep.results] == [
        ("a", "pass", True, None),
        ("b", "fail", True, None),
        ("c", "pass", False, None),
        ("d", "pass", True, None),
        ("e", None, False, "INVALID_OUTPUT"),
    ]
    s = rep.summary()
    assert (s["samples"], s["agreed"], s["agreement"], s["repairs"]) == (5, 3, 0.6, 2)
    assert s["confusion"] == {
        "pass": {"pass": 2, "fail": 0, "error": 1},
        "fail": {"pass": 1, "fail": 1, "error": 0},
    }
    assert s["errors"] == {"INVALID_OUTPUT": 1}
    assert (s["tokens_in"], s["tokens_out"]) == (700, 70)
    assert (s["prompt_version"], s["model"]) == (precheck.PROMPT_VERSION, "fake-1")
    # The real handler built the requests: constant instructions, the sample text only in data, round echoed.
    assert fake.calls[0].instructions == precheck.INSTRUCTIONS
    assert fake.calls[0].data["requirements"] == SECRET_REQ and fake.calls[0].data["items"][0]["body"] == SECRET_SUB
    assert fake.calls[2].data["round"] == 2
    assert fake.calls[4].instructions == precheck.REPAIR_INSTRUCTIONS


def test_eval_model_down_and_budget_are_errors_not_crashes() -> None:
    sleeps = Sleeps()
    fake = FakeProvider(script=[Fail(), Fail(), Fail(), Fail()])
    rep = asyncio.run(run_precheck(load_samples([line("a", "pass")]), Settings(), fake, sleep=sleeps))
    assert rep.results[0].error_code == "MODEL_UNAVAILABLE" and not rep.results[0].agree
    assert sleeps.delays == [1.0, 5.0, 30.0]  # production retry delays, fake sleep

    none = FakeProvider(canned={"precheck": PASS})
    rep = asyncio.run(run_precheck(load_samples([line("a", "pass")]), Settings(daily_budget_precheck=0), none))
    assert rep.results[0].error_code == "BUDGET_EXHAUSTED" and none.calls == []


def test_eval_report_has_no_sample_text_and_no_reasons() -> None:
    fake = FakeProvider(script=[Reply(FAIL)])
    rep = asyncio.run(run_precheck(load_samples([line("a", "fail")]), Settings(), fake))
    out = "\n".join(rep.lines())
    for secret in ("REQ-TEXT", "SUB-TEXT", "REASON-TEXT", "秘密"):
        assert secret not in out
    assert [list(json.loads(x)) for x in rep.lines()] == [["sample"], ["summary"]]


# ── CLI ──────────────────────────────────────────────────────────────────────────────────────────────────────────


@pytest.fixture
def fake_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("YT_AI_PROVIDER", "fake")


def test_eval_cli_fake_provider_is_the_always_pass_baseline(fake_env: None, capsys: pytest.CaptureFixture[str]) -> None:
    assert main(["precheck", str(SAMPLES_FILE)]) == 0
    lines = capsys.readouterr().out.strip().splitlines()
    summary = json.loads(lines[-1])["summary"]
    samples = load_file(SAMPLES_FILE)
    assert summary["samples"] == len(samples) == len(lines) - 1
    assert summary["agreed"] == sum(s.label == "pass" for s in samples)
    assert summary["confusion"]["fail"]["fail"] == 0


def test_eval_cli_exit_codes(fake_env: None, tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    f = tmp_path / "s.jsonl"
    f.write_text(line("a", "pass") + "\n" + line("b", "fail") + "\n", encoding="utf-8")
    assert main(["precheck", str(f), "--min-agreement", "0.5"]) == 0
    assert main(["precheck", str(f), "--min-agreement", "0.51"]) == 1
    bad = tmp_path / "bad.jsonl"
    bad.write_text("{" + SECRET_SUB + "\n", encoding="utf-8")
    assert main(["precheck", str(bad)]) == 2
    assert main(["precheck", str(tmp_path / "missing.jsonl")]) == 2
    err = capsys.readouterr().err
    assert "line 1" in err and "SUB-TEXT" not in err
    with pytest.raises(SystemExit):
        main(["precheck", str(f), "--min-agreement", "2"])
