# AI 核实过程：放弃数取列表长度，网址一律纯文本 / AI process: "dropped" is the list length, every URL plain text
- agent: c-frontend (a4) · feature: FR-BT-11 (page), CI-D-015 (6) · type: trade-off
- context / 背景: 悬赏页在 UTrust AI 的提交下显示 `Submission.ai_process`。/ The bounty page shows `Submission.ai_process` under a UTrust AI submission.
- decision / 决定: 「放弃 N 个」取 `sources_dropped` 的长度，而不是 `sources_read − sources_used`：无法打开的来源可能没算进「阅读」，相减会出错；列表最多 20 条，超过时会少算，契约没有单独的总数。/ 「放弃 N 个」 is the length of `sources_dropped`, not `sources_read − sources_used`: an unreachable source may not count as read, so the difference can be wrong; the list holds at most 20, so above that it undercounts, and the contract has no separate total.
- choice / 选择: 网址放进 `Typography.Text`，不用 `ExternalLink`；测试用 `javascript:alert(1)` 证明面板里没有任何 `<a>`。/ URLs go into `Typography.Text`, not `ExternalLink`; a test with `javascript:alert(1)` proves the panel has no `<a>` at all.
- result / 结果: `describe('FR-BT-11'` 5 个测试通过。/ 5 tests under `describe('FR-BT-11'` pass.
- follow-up / 后续: none
