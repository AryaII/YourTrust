# make test-fr 对没跑到测试的功能也显示 ok；现在按语言统计实际运行的测试 / make test-fr printed "ok" for features whose tests it never ran; now it counts them per language
- agent: a-ledger
- feature: CI-A-018 (AGENTS.md §6 tooling; NFR-CONS, NFR-MQ evidence)
- type: bug
- context: 中文：`make test-fr FR=NFR-CONS` 生成 `-run 'TestNFR_CONS_'`，测试却叫 `TestNfrCons_*`；go 显示 `ok [no tests to run]`，pytest 退出码 5、vitest `--passWithNoTests` 都算通过。English: it built `-run 'TestNFR_CONS_'` while the tests are `TestNfrCons_*`; Go printed `ok [no tests to run]`, pytest exit 5 and vitest `--passWithNoTests` counted as passes.
- problem / decision: 中文：从 features.json 读 `test_pattern`，有模式却没跑到测试的语言判失败；计数来自 `go test -json`（只算顶层测试）、pytest 汇总行、vitest JSON 报告，跳过的不算；前缀加 `_` 或词边界，FR-BT-1 不再选中 FR-BT-10。English: read `test_pattern`, fail a language with a pattern that ran no test; count from `go test -json` (top-level only), pytest's summary line and vitest's JSON report, skips excluded; prefix + `_` or a word boundary so FR-BT-1 no longer selects FR-BT-10.
- how found: 中文：NFR-CONS 翻转时发现（CI-A-018）。English: found at the NFR-CONS flip (CI-A-018). Unit tests: `tools/test_test_fr.py`.
- fix / choice: 中文：只用标准库的 Python 驱动（沙箱没有 PyYAML，宿主机不一定有 jq）；没有加"跳过某语言"的开关。English: a stdlib-only Python driver (no PyYAML in the sandbox, jq not guaranteed on the host); no per-language opt-out switch.
- result: NFR-CONS Go 0 → 29 tests run; FR-PL-3 ok in all three languages; FR-BT-1 now fails on Python, because every entry lists all three languages.
- follow-up: CI-A-020
