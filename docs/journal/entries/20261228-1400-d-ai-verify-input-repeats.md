# 核实输入改走内部接口，退回条目原样重复时由代码丢弃 / Verifier input from the internal API; unchanged repeats of returned items dropped in code
- agent: d-ai
- feature: FR-BT-11 part 2, ai-service half (CI-D-015 (1)(2)); CI-D-016 opened
- type: trade-off
- context: 中文：负责人决定 `GET /internal/ai/verify-input/{bounty_id}` 带 `previous_items`，与其中一条“立场、正文、来源网址去掉首尾空白后都相同”的条目按 `duplicate` 丢弃。English: the owner decided that `GET /internal/ai/verify-input/{bounty_id}` carries `previous_items`, and an item equal to one of them (stance, body and source URL after trimming) is dropped as `duplicate`.
- problem / decision: 中文：比哪个正文：模型写的 `body`，还是发布出去的正文（`body` + “原文摘录：「quote」”）？服务端存的是后者。English: which body to compare: the model's `body`, or the body as published (`body` + the quote label)? The server stores the latter.
- fix / choice: 中文：比发布出去的正文和规范化后的网址，因为 `previous_items` 就是服务端存的那份；只在代码里用，不给模型看（框架第 6 部分：重试只拿 attempt 和 feedback）。没选：把 `previous_items` 放进提示（要改提示版本和评测，而且会把旧页面的文字带进新的一轮）。English: compare the published body and the canonical URL, since `previous_items` is what the server stored; used in code only, never shown to the model (harness part 6: a retry receives attempt and feedback only). Not taken: putting `previous_items` in the prompt (a new prompt version and eval, and it would carry old page text into the new run).
- result: 中文：ai-service 2038 个测试通过；去掉这条检查的变异让 2 个新测试失败。English: 2038 ai-service tests pass; a mutation that removes the check fails 2 of the new tests.
- follow-up: 中文：派发器部分等 CI-D-016 (1) 决定和 a1 的 PR（`RecordVerifyTask`、`FailVerifyTask`）合入。English: the dispatcher part waits for CI-D-016 (1) and a1's PR (`RecordVerifyTask`, `FailVerifyTask`).
