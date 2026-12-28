# FR-BT-11 verifier: a JSON-action loop whose evidence is kept only if code finds the quote on a page it read / 核实员：JSON 动作循环，证据只有在代码于本次读过的网页上找到原文摘录时才保留
- agent: d-ai
- feature: FR-BT-11
- type: trade-off
- context: the ai-service half of the AI verifier: loop, three tools (search, read_page, claim_evidence), limits, grounding, `process`, an evaluation of 32 cases. / AI 核实员的 ai-service 部分：循环、三个工具、上限、依据检查、`process`、32 条评测。
- problem / decision: tool use must stay provider-neutral (Qwen and Claude by config only), and a model's citation cannot be trusted. / 工具调用要与模型厂商无关（只靠配置切换），模型给的引用不能信。
- fix / choice: one JSON action per step validated by a `oneOf` schema (not vendor tool-calling APIs); each item needs a verbatim `quote` that code finds on a page `read_page` returned in this run, the body's numbers on that page, ≥ 60 % of the body's tokens on the page. Not taken: a second model judging grounding (it can be fooled the same way). / 每步一个 JSON 动作、用 `oneOf` 校验（不用厂商的工具调用接口）；每条证据要逐字摘录，代码在本次读过的页面里查到才保留，正文的数字也要在页面上，正文 60% 以上的词在页面上。没有用第二个模型判断依据（同样可被欺骗）。
- how found: `test_fr_bt_11_grounding_unit`, `..._unread_url_snippet_and_bad_quote_are_dropped_not_grounded`; the injection test showed the limit: a sentence the attacker planted on the page IS grounded. / 注入测试暴露了边界：攻击者写在页面上的句子本身是"有依据"的。
- result: 99 `test_fr_bt_11` tests; fake baseline grounded_rate 1.0, stance 31/32, finished 32/32, mean steps 3.12. Grounding proves "the page says it", not that the page or the stance is right: the pre-check and the poster judge that. / 依据检查只证明"网页这么写"，不证明网页或立场正确，由初审和发起人判断。
- follow-up: CI-D-015 (no verify-input route, previous items, failed vs task_failed, prices, plain-text URLs); real-model numbers need the owner's run. / CI-D-015；真实模型数字等负责人运行。
