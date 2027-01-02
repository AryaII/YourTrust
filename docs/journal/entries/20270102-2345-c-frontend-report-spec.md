# 举报的端到端测试：入口靠服务端的 report，服务端还没返回，测试跳过而不是失败 / Report browser spec: the entry depends on the server's report, which it does not send yet, so the spec skips instead of failing
- agent: c-frontend (a4) · feature: FR-MD-1、FR-MD-3 的浏览器测试（B 的功能，不翻转）/ browser spec for FR-MD-1, FR-MD-3 (B's features, no flip); CI-C-021 (9)
- type: contract gap; design trade-off
- context: 中文：「举报这条说法」按 `allowed_actions` 的 `report` 显示；服务端 `AllowedActions` 还没有 `report`，真实服务端上这个入口不出现。/ English: 「举报这条说法」 follows `report` in `allowed_actions`; the server's `AllowedActions` has no `report` yet, so against the real server the entry is not there.
- options: 中文：(a) 测试直接打开 `/reports/new?type=claim&id=…`：不再是"从说法页举报"；(b) 页面自己决定显示：违反"按钮只按服务端的列表显示"；(c) 入口不在时以 CI-C-021 (9) 为理由跳过。/ English: (a) open `/reports/new?type=claim&id=…` directly: no longer "from its page"; (b) let the page decide: breaks "buttons follow the server's list"; (c) skip with CI-C-021 (9) as the reason when the entry is missing.
- decision: 中文：选 (c)：负责人在宿主机上看到的是 skipped 加原因，不是红色；服务端一返回 `report` 测试自动真正运行。/ English: (c): on the host the owner sees skipped with the reason, not a failure; once the server sends `report` the spec runs for real by itself.
- result: 中文：沙箱里没有后端，规格只通过 tsc 和 eslint；第一次真正运行要等宿主机。/ English: no backend in the sandbox; the spec passed tsc and eslint only; its first real run is on the host.
