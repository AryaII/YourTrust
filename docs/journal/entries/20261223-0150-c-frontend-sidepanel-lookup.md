# 侧边栏查询：两个只在构建和折叠时出现的问题 / Side panel lookup: two bugs that showed only at build time and in a closed card
- agent: c-frontend
- feature: FR-PL-1, FR-PL-2, FR-PL-5 (E13 E14 E23 E24 E27 E28 E56); extension PR 6
- type: bug, trade-off
- context（中）：插件打开即查询，展示精确命中、候选、没找到、暂不核实四种结果，候选可点「就是这条」绑定。/ (EN) The panel looks the page up when it opens, shows exact, related, none and unverifiable, and a candidate can be bound with 「就是这条」.
- bug 1（中）：`lookup.ts` 从 `readPage.ts` 导入了常量 `SNIPPET_MAX`，Vite 把 readPage 拆成公共 chunk，内容脚本里出现 `import`，`chrome.scripting` 注入时会失败。`npm run build` 的 `check-build` 报 “content-script.js must not contain import/export”；改为只导入类型，并用测试保证两个 500 相等。/ (EN) `lookup.ts` imported the value `SNIPPET_MAX` from `readPage.ts`; Vite split readPage into a shared chunk and the content script got an `import`, which `chrome.scripting` cannot inject. Caught by `check-build`; now a type-only import plus a test that both limits are 500.
- bug 2（中）：绑定失败（E28 429、`CLAIM_FOLDED`）的提示放在卡片内容里，卡片收起时用户看不到。E28 测试找不到提示文字时发现，改放到卡片标题区。/ (EN) The bind error (E28 429, `CLAIM_FOLDED`) was inside the card body, invisible while the card is closed. Found when the E28 test could not find the text; moved to the card header.
- trade-off（中）：扩展的 lock 文件没有 `openapi-fetch`，写了薄的类型化客户端，类型直接来自网站生成的 `schema.d.ts`（只导入类型）；没采用：手写接口类型（会和契约漂移）。/ (EN) The extension lock file has no `openapi-fetch`, so a thin typed client uses the website's generated `schema.d.ts` (type-only). Not taken: hand-written API types (they drift from the contract).
- result（中）：插件 129 个测试通过（本 PR 新增 52 个），构建检查通过。/ (EN) 129 extension tests pass (52 new in this PR); the build check passes.
- follow-up（中）：CI-C-006（host_permissions 或 CORS、openapi-fetch、插件内登录、「评审中」）。/ (EN) CI-C-006 (host_permissions or CORS, openapi-fetch, sign-in in the extension, 「评审中」).
