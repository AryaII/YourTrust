#!/usr/bin/env python3
"""`make test-fr FR=<id>`: run the tests of one feature in every language, by its `test_pattern` (CI-A-018).

The patterns come from the entry in docs/features.json:
  go      "TestFR_BT_1"         server/:      go test -tags integration -p 1 -json -run '^TestFR_BT_1(_|$)' ./...
  python  "test_fr_bt_1"        ai-service/:  pytest -m 'not e2e' -k 'test_fr_bt_1_'
  ts      "describe('FR-BT-1'"  web/, extension/:  vitest run -t '(^|\\s)FR-BT-1(\\s|$)'

The pattern is a name prefix; the suffix `_` (Go, Python) or a word boundary (TS) keeps FR-BT-1 from also
selecting FR-BT-10. A language counts as run when at least one matching test passed or failed; skipped tests do
not count. The command fails when any test failed, a runner could not start, or a language that has a pattern
for the feature ran no test. A language without an entry in `test_pattern` is not run and is not a failure.
Integration tests are included in Go (`-tags integration`) and Python (`-m 'not e2e'` replaces the default
`not integration and not e2e`). pytest `-k` is a case-insensitive substring match that also sees module and class
names: a test file named after a feature id (`test_fr_bt_1_x.py`) would select all its tests; name files otherwise.
Standard library only (the sandbox has no PyYAML); the report goes to stdout, the runners' own output as well.
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import tempfile
from dataclasses import dataclass, field
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FEATURES = ROOT / "docs" / "features.json"
LANGS = ("go", "python", "ts")
NPM_DIRS = ("web", "extension")
_TS_PATTERN = re.compile(r"""^describe\(\s*(['"])(?P<name>[^'"]+)\1\s*$""")


class UsageError(Exception):
    """Unknown feature id or a test_pattern this tool cannot read (exit code 2)."""


@dataclass
class Result:
    lang: str
    pattern: str
    passed: int = 0
    failed: int = 0
    skipped: int = 0
    errors: list[str] = field(default_factory=list)

    @property
    def ran(self) -> int:
        return self.passed + self.failed

    @property
    def ok(self) -> bool:
        return not self.errors and self.failed == 0 and self.ran > 0

    def verdict(self) -> str:
        if self.errors:
            return "ERROR: " + "; ".join(self.errors)
        if self.failed:
            return f"FAIL: {self.failed} failed"
        if self.ran == 0:
            return "FAIL: matched no test" + (f" ({self.skipped} skipped)" if self.skipped else "")
        return "ok"


def load_patterns(fid: str, features_path: Path = FEATURES) -> dict[str, str]:
    """The non-empty `test_pattern` entries of feature `fid`, keyed by language."""
    features = json.loads(features_path.read_text(encoding="utf-8"))["features"]
    for f in features:
        if f["id"] == fid:
            tp = f.get("test_pattern") or {}
            unknown = sorted(set(tp) - set(LANGS))
            if unknown:
                raise UsageError(f"{fid}: test_pattern has unknown languages {unknown}")
            return {lang: tp[lang] for lang in LANGS if tp.get(lang)}
    raise UsageError(f"unknown feature id {fid!r}: not in docs/features.json")


def go_run_regex(pattern: str) -> str:
    if not re.fullmatch(r"Test[A-Za-z0-9_]*", pattern):
        raise UsageError(f"go test_pattern {pattern!r} is not a Go test name prefix")
    return f"^{pattern}(_|$)"


def pytest_keyword(pattern: str) -> str:
    if not re.fullmatch(r"test_[a-z0-9_]*", pattern):
        raise UsageError(f"python test_pattern {pattern!r} is not a pytest name prefix")
    return pattern.rstrip("_") + "_"


def vitest_name_regex(pattern: str) -> str:
    m = _TS_PATTERN.match(pattern.strip())
    if not m:
        raise UsageError(f"ts test_pattern {pattern!r} is not of the form describe('NAME'")
    return r"(^|\s)" + re.escape(m.group("name")) + r"(\s|$)"


def count_go_json(lines: list[str], res: Result) -> None:
    """Count top-level test results from `go test -json` lines (subtests are inside their parent)."""
    for line in lines:
        if not line.startswith("{"):
            continue
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            continue
        test = ev.get("Test")
        if not test or "/" in test:
            continue
        action = ev.get("Action")
        if action == "pass":
            res.passed += 1
        elif action == "fail":
            res.failed += 1
        elif action == "skip":
            res.skipped += 1


_PYTEST_SUMMARY = re.compile(r"\b(\d+) (passed|failed|errors?|skipped|xfailed|xpassed|deselected)\b")
_PYTEST_COUNTS = {"passed": "passed", "xpassed": "passed", "failed": "failed", "error": "failed",
                  "errors": "failed", "skipped": "skipped", "xfailed": "skipped"}  # fmt: skip


def count_pytest_summary(lines: list[str], res: Result) -> bool:
    """Count from pytest's last summary line, e.g. `3 passed, 1 skipped, 1316 deselected in 2.10s`.

    The last line with a duration is the summary, even without counts (`no tests ran in 0.01s`): never look
    further up, where test output could look like a summary. Returns whether a summary line was found.
    """
    for line in reversed(lines):
        if not re.search(r" in \d+(\.\d+)?s\b", line):
            continue
        for n, word in _PYTEST_SUMMARY.findall(line):
            kind = _PYTEST_COUNTS.get(word)
            if kind:
                setattr(res, kind, getattr(res, kind) + int(n))
        return True
    return False


def count_vitest_json(report: dict, res: Result) -> None:
    for file_result in report.get("testResults", []):
        for a in file_result.get("assertionResults", []):
            status = a.get("status")
            if status == "passed":
                res.passed += 1
            elif status == "failed":
                res.failed += 1
            # anything else is not counted: vitest reports the tests that `-t` filtered out as "skipped" too
        # a file that fails to load has no assertions but a failed status and a message
        if file_result.get("status") == "failed" and not file_result.get("assertionResults"):
            res.errors.append(f"{file_result.get('name', '?')}: {file_result.get('message', 'failed')[:200]}")


def _stream(cmd: list[str], cwd: Path, env: dict[str, str] | None = None, on_line=None) -> int:
    print(f"\n$ (cd {cwd.relative_to(ROOT)} && {' '.join(cmd)})", flush=True)
    try:
        proc = subprocess.Popen(
            cmd, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, bufsize=1
        )
    except OSError as e:
        raise RunnerError(f"cannot start {cmd[0]}: {e}") from e
    assert proc.stdout is not None
    for line in proc.stdout:
        if on_line is None or on_line(line) is not False:
            sys.stdout.write(line)
    return proc.wait()


class RunnerError(Exception):
    pass


def run_go(pattern: str, go: str) -> Result:
    res = Result("go", pattern)
    lines: list[str] = []

    def on_line(line: str):
        lines.append(line)
        if line.startswith("{"):
            try:
                ev = json.loads(line)
            except json.JSONDecodeError:
                return None
            if ev.get("Action") in ("output", "build-output"):
                sys.stdout.write(ev.get("Output", ""))
            return False
        return None

    env = dict(os.environ, GOTOOLCHAIN="local")
    cmd = [go, "test", "-tags", "integration", "-p", "1", "-json", "-run", go_run_regex(pattern), "./..."]
    try:
        code = _stream(cmd, ROOT / "server", env, on_line)
    except RunnerError as e:
        res.errors.append(str(e))
        return res
    count_go_json(lines, res)
    if code != 0 and res.failed == 0:
        res.errors.append(f"go test exited {code} (build failure?)")
    return res


def run_python(pattern: str) -> Result:
    res = Result("python", pattern)
    pytest = ROOT / "ai-service" / ".venv" / "bin" / "pytest"
    lines: list[str] = []

    def on_line(line: str) -> None:
        lines.append(line)

    # -rN: no short summary section, so the last line is the counts line
    cmd = [str(pytest), "-m", "not e2e", "-k", pytest_keyword(pattern), "-rN"]
    try:
        code = _stream(cmd, ROOT / "ai-service", on_line=on_line)
    except RunnerError as e:
        res.errors.append(str(e))
        return res
    found = count_pytest_summary(lines, res)
    # 0 = passed, 1 = some failed (counted above), 5 = nothing collected (ran stays 0)
    if code not in (0, 1, 5):
        res.errors.append(f"pytest exited {code}")
    elif not found:
        res.errors.append(f"pytest exited {code} but its summary line was not found")
    elif code == 1 and res.failed == 0:
        res.errors.append("pytest exited 1 without a failed test in its summary")
    return res


def run_ts(pattern: str) -> Result:
    res = Result("ts", pattern)
    name_regex = vitest_name_regex(pattern)
    with tempfile.TemporaryDirectory(prefix="yt-test-fr-") as tmp:
        for d in NPM_DIRS:
            out = Path(tmp) / f"{d}.json"
            cmd = [
                "npx", "vitest", "run", "-t", name_regex,
                "--reporter=default", "--reporter=json", f"--outputFile.json={out}",
            ]  # fmt: skip
            try:
                code = _stream(cmd, ROOT / d)
            except RunnerError as e:
                res.errors.append(f"{d}: {e}")
                continue
            if not out.exists():
                res.errors.append(f"{d}: vitest exited {code} without a report")
                continue
            failed_before, errors_before = res.failed, len(res.errors)
            count_vitest_json(json.loads(out.read_text(encoding="utf-8")), res)
            if code != 0 and res.failed == failed_before and len(res.errors) == errors_before:
                res.errors.append(f"{d}: vitest exited {code}")
    return res


def main(argv: list[str]) -> int:
    if len(argv) != 2 or not argv[1]:
        print("usage: make test-fr FR=FR-BT-1", file=sys.stderr)
        return 2
    fid = argv[1]
    try:
        patterns = load_patterns(fid)
        # check every pattern before running anything
        for lang, fn in (("go", go_run_regex), ("python", pytest_keyword), ("ts", vitest_name_regex)):
            if lang in patterns:
                fn(patterns[lang])
    except UsageError as e:
        print(f"test-fr: {e}", file=sys.stderr)
        return 2
    if not patterns:
        print(f"test-fr: {fid} has no test_pattern for any language", file=sys.stderr)
        return 1

    go = os.environ.get("GO", "go")
    results: list[Result] = []
    for lang in LANGS:
        if lang not in patterns:
            continue
        if lang == "go":
            results.append(run_go(patterns[lang], go))
        elif lang == "python":
            results.append(run_python(patterns[lang]))
        else:
            results.append(run_ts(patterns[lang]))

    print(f"\ntest-fr {fid}:")
    for lang in LANGS:
        if lang not in patterns:
            print(f"  {lang:<7} -  no test_pattern, not run")
    for r in results:
        print(f"  {r.lang:<7} {r.pattern:<24} passed={r.passed} failed={r.failed} skipped={r.skipped}  {r.verdict()}")
    ok = all(r.ok for r in results)
    print(f"test-fr {fid}: {'ok' if ok else 'FAILED'}")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
