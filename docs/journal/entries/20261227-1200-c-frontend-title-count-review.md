# 标题的三种计数不一致，审查发现后统一按字符计 / Three title counts disagreed; the review found it and they now all count characters
- agent: c-frontend · feature: FR-CL-2（发起核实）· type: bug
- context / 背景: 新加的计数行按码点计，但旧的 `titleError` 按 UTF-16 长度计，原生 `maxlength` 也按 UTF-16 计；服务端按去空格后的码点计。/ The new count line counted code points, but the old `titleError` and the native `maxlength` counted UTF-16 units; the server counts code points after trimming.
- problem / 问题: 「😀😀😀😀」显示 4 个字却通过页面检查，然后被服务端拒绝；最多只能输入 60 个表情。这个问题在本批之前就有。/ 「😀😀😀😀」 showed 4 yet passed the page check and was refused by the server; typing stopped at 60 emoji. The bug predates this batch.
- how found / 证据: 规则 10 的独立审查（只读，只看 diff 和契约）。/ The rule-10 clean-context review (read-only, diff and contracts only).
- fix / 修复: `titleError`、计数行和输入上限（antd `count`，`strategy: charLength`）都按去空格后的码点计；新增 `claimRules.test.ts`。同一次审查还发现两个「不显示」测试在回答到达前就断言了；现在等回答处理完，变异（空列表也画标题）会让测试失败。/ `titleError`, the count line and the typing limit (antd `count`, `strategy: charLength`) all count trimmed code points; new `claimRules.test.ts`. The same review found two "nothing shown" tests asserted before the answer arrived; they now wait, and a mutation (a heading for an empty list) fails them.
- result / 结果: 网站 645 个测试全部通过。/ All 645 web tests pass.
- follow-up / 后续: 无 / none
