# Clean-context review of the verifier found a crash path, a link leak and a loose grounding check / 无上下文评审发现核实员的崩溃路径、链接外泄和过松的依据检查
- agent: d-ai
- feature: FR-BT-11
- type: bug
- context: AGENTS.md rule 10 review of the FR-BT-11 part 1 diff. / 按规则 10 对 FR-BT-11 第一部分做的评审。
- problem / decision: (1) `http://☃.com/` passed `check_url` (IDNA 2003) but `httpx.URL` (IDNA 2008) raised `InvalidURL`, not a `PageError`: the run crashed, the engine reran it 3 times (4× tokens) and dead-lettered it. (2) refused URLs (`javascript:`, 169.254.169.254) reached the public `sources_dropped`. (3) the model's URL spelling (case, `#fragment`) was published. (4) body coverage was measured on the whole page, so "研究未发现…关联" restated as "研究发现…关联" passed. / 四个问题：特殊域名让整次核实崩溃并重跑；被拒绝的网址出现在公开列表；发布的是模型写的网址；正文覆盖率按整页算，否定被反转也能通过。
- how found: the review agent's read-only snippets; now `test_fr_bt_11_read_page_urls_httpx_cannot_build_are_refused_not_a_crash`, `..._review_body_must_restate_the_quote_not_the_whole_page`, `..._page_reasons_unreachable_low_quality_irrelevant`. / 评审用只读脚本复现，现在都有测试。
- fix / choice: host encoded by httpx itself and every other reader error mapped to `unreachable`; list only URLs a search returned or a page read; publish the URL that was read; body checked against the quote ± 300 characters plus negation parity (drops some honest paraphrases, the safe side). Also: NAT64, 6to4 and Teredo judged by their IPv4, no decompression (identity only), IPv6 `Host` brackets, query logged as length + hash, snippets and evidence bodies bounded in the history, claim evidence read by code before grounding. / 修复全部采纳；否定词一致性会误删一些正确的转述，宁严勿松。
- result: 115 `test_fr_bt_11` tests (was 100), ai-service 1995 passed; evaluation unchanged (grounded 1.0, stance 31/32). / 评测数字不变。
- follow-up: limits are still checked between steps (one step may overshoot), written in the README. / 上限仍在步与步之间检查，已写进 README。
