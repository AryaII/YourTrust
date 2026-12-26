"""Unit tests of tools/test_fr.py (CI-A-018). Run: python3 -m unittest discover -s tools -p 'test_test_fr.py'."""

from __future__ import annotations

import json
import re
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import test_fr


def _features(tmp: Path, entries: list[dict]) -> Path:
    p = tmp / "features.json"
    p.write_text(json.dumps({"features": entries}), encoding="utf-8")
    return p


class TestCI_A_018_Patterns(unittest.TestCase):
    def test_ci_a_018_reads_test_pattern_of_the_entry(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            p = _features(
                Path(d),
                [
                    {"id": "NFR-CONS", "test_pattern": {"go": "TestNfrCons", "python": "test_nfr_cons", "ts": ""}},
                    {"id": "FR-BT-1", "test_pattern": {"go": "TestFR_BT_1"}},
                ],
            )
            # an empty or missing language is "no tests by design": not returned, so not run and not a failure
            self.assertEqual(test_fr.load_patterns("NFR-CONS", p), {"go": "TestNfrCons", "python": "test_nfr_cons"})
            self.assertEqual(test_fr.load_patterns("FR-BT-1", p), {"go": "TestFR_BT_1"})

    def test_ci_a_018_unknown_id_is_a_usage_error(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            p = _features(Path(d), [{"id": "FR-BT-1", "test_pattern": {"go": "TestFR_BT_1"}}])
            with self.assertRaisesRegex(test_fr.UsageError, "unknown feature id 'FR-XX-9'"):
                test_fr.load_patterns("FR-XX-9", p)

    def test_ci_a_018_real_features_file_has_readable_patterns(self) -> None:
        features = json.loads(test_fr.FEATURES.read_text(encoding="utf-8"))["features"]
        for f in features:
            pats = test_fr.load_patterns(f["id"])
            if "go" in pats:
                test_fr.go_run_regex(pats["go"])
            if "python" in pats:
                test_fr.pytest_keyword(pats["python"])
            if "ts" in pats:
                test_fr.vitest_name_regex(pats["ts"])

    def test_ci_a_018_go_regex_does_not_select_a_longer_id(self) -> None:
        rx = re.compile(test_fr.go_run_regex("TestFR_BT_1"))
        self.assertTrue(rx.search("TestFR_BT_1_E48_RaceForOneBalance"))
        self.assertTrue(rx.search("TestFR_BT_1"))
        self.assertFalse(rx.search("TestFR_BT_10_PosterView"))
        rx = re.compile(test_fr.go_run_regex("TestNfrCons"))
        self.assertTrue(rx.search("TestNfrCons_MixedLoadReconciles"))
        self.assertFalse(rx.search("TestNfrConsX"))
        with self.assertRaises(test_fr.UsageError):
            test_fr.go_run_regex("Test.*")

    def test_ci_a_018_pytest_keyword_ends_with_underscore(self) -> None:
        self.assertEqual(test_fr.pytest_keyword("test_fr_bt_1"), "test_fr_bt_1_")
        self.assertEqual(test_fr.pytest_keyword("test_nfr_mq_"), "test_nfr_mq_")
        with self.assertRaises(test_fr.UsageError):
            test_fr.pytest_keyword("test_x or True")

    def test_ci_a_018_vitest_regex_is_the_id_as_a_word(self) -> None:
        rx = re.compile(test_fr.vitest_name_regex("describe('FR-BT-1'"))
        self.assertTrue(rx.search("FR-BT-1 悬赏广场 (prototype Plaza.dc.html) shows rows"))
        self.assertTrue(rx.search("FR-BT-4 FR-BT-1 shared describe"))
        self.assertFalse(rx.search("FR-BT-10 poster view"))
        with self.assertRaises(test_fr.UsageError):
            test_fr.vitest_name_regex("FR-BT-1")


class TestCI_A_018_Counting(unittest.TestCase):
    def test_ci_a_018_go_counts_top_level_tests_only(self) -> None:
        lines = [
            '{"Action":"run","Test":"TestFR_BT_1_A"}',
            '{"Action":"pass","Test":"TestFR_BT_1_A/sub"}',
            '{"Action":"pass","Test":"TestFR_BT_1_A"}',
            '{"Action":"fail","Test":"TestFR_BT_1_B"}',
            '{"Action":"skip","Test":"TestFR_BT_1_C"}',
            '{"Action":"pass","Package":"x"}',
            "# build output that is not json",
        ]
        r = test_fr.Result("go", "TestFR_BT_1")
        test_fr.count_go_json(lines, r)
        self.assertEqual((r.passed, r.failed, r.skipped), (1, 1, 1))
        self.assertFalse(r.ok)

    def test_ci_a_018_no_test_run_is_a_failure(self) -> None:
        # the old `make test-fr` printed `ok ... [no tests to run]` here
        r = test_fr.Result("go", "TestNfrCons")
        test_fr.count_go_json(['{"Action":"pass","Package":"x"}'], r)
        self.assertFalse(r.ok)
        self.assertEqual(r.verdict(), "FAIL: matched no test")

    def test_ci_a_018_only_skipped_is_a_failure(self) -> None:
        r = test_fr.Result("python", "test_nfr_mq")
        test_fr.count_pytest_summary(["s\n", "1 skipped, 1316 deselected in 0.80s\n"], r)
        self.assertFalse(r.ok)
        self.assertEqual(r.verdict(), "FAIL: matched no test (1 skipped)")

    def test_ci_a_018_pytest_summary_counts(self) -> None:
        r = test_fr.Result("python", "test_nfr_mq")
        lines = [
            "test_x.py::test_nfr_mq_a 3 passed earlier text without a duration\n",
            "=== 1 failed, 70 passed, 2 skipped, 1 error, 1 xfailed, 1240 deselected in 4.12s ===\n",
        ]
        test_fr.count_pytest_summary(lines, r)
        self.assertEqual((r.passed, r.failed, r.skipped), (70, 2, 3))

    def test_ci_a_018_pytest_no_tests_ran_stops_at_that_line(self) -> None:
        # review finding 2: an earlier output line that looks like a summary must not be read
        r = test_fr.Result("python", "test_fr_bt_1")
        found = test_fr.count_pytest_summary(["log: 2 passed in 1s\n", "no tests ran in 0.01s\n"], r)
        self.assertTrue(found)
        self.assertEqual((r.passed, r.failed, r.skipped), (0, 0, 0))
        self.assertFalse(test_fr.count_pytest_summary(["no summary here\n"], r))

    def test_ci_a_018_pytest_nothing_selected(self) -> None:
        r = test_fr.Result("python", "test_nfr_cons")
        test_fr.count_pytest_summary(["1316 deselected in 0.71s\n"], r)
        self.assertEqual(r.ran, 0)
        self.assertEqual(r.verdict(), "FAIL: matched no test")

    def test_ci_a_018_vitest_counts_and_load_errors(self) -> None:
        r = test_fr.Result("ts", "describe('FR-BT-1'")
        test_fr.count_vitest_json(
            {
                "testResults": [
                    {"status": "passed", "assertionResults": [{"status": "passed"}, {"status": "skipped"}]},
                    {"status": "failed", "name": "broken.test.ts", "message": "SyntaxError", "assertionResults": []},
                ]
            },
            r,
        )
        self.assertEqual((r.passed, r.failed, r.skipped), (1, 0, 0))  # filtered-out tests are not counted
        self.assertEqual(len(r.errors), 1)
        self.assertFalse(r.ok)

    def test_ci_a_018_passing_language_is_ok(self) -> None:
        r = test_fr.Result("go", "TestFR_BT_1", passed=3)
        self.assertTrue(r.ok)
        self.assertEqual(r.verdict(), "ok")


class TestCI_A_018_Main(unittest.TestCase):
    def test_ci_a_018_main_unknown_id_exits_2(self) -> None:
        self.assertEqual(test_fr.main(["test_fr.py", "FR-NOPE-1"]), 2)

    def test_ci_a_018_main_without_id_exits_2(self) -> None:
        self.assertEqual(test_fr.main(["test_fr.py"]), 2)


if __name__ == "__main__":
    unittest.main()
