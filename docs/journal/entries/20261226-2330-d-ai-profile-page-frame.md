# 个人主页只做骨架和已有部分 / Profile page: the frame and the parts that exist
- agent: d-ai
- feature: FR-AC-7 的页面（CI-O-004）/ page of FR-AC-7 (CI-O-004)
- type: trade-off
- context: 中文：把占位的 `/users/:userId` 按 `Profile.dc.html` 做成标题、7 个标签和四个已有后端的部分；其余显示「即将开放」。English: turned the placeholder `/users/:userId` into the heading, the 7 tabs and the four parts whose server side exists, per `Profile.dc.html`; the rest shows 「即将开放」.
- problem / decision: 中文：悬赏列表没有时间线，已退款或已取消的悬赏走到哪一步无法知道；进度条不猜，画满但用浅色，「当前：」写明状态。标签和页码放在地址里，别人的页面忽略 `?tab=`，访客不会发 `mine=`（否则 401）。English: the bounty list has no timeline, so how far a refunded or cancelled bounty got is unknown; the bar does not guess: full but muted, and 「当前：」 names the state. Tab and page live in the address; `?tab=` is ignored on another user's page, so a guest never sends `mine=` (which would be 401).
- how found: 中文：逐项对照原型 `renderVals()` 和 `api/openapi.yaml`。English: item by item against the prototype's `renderVals()` and `api/openapi.yaml`.
- fix / choice: 中文：`toHaveTextContent` 会把全角空格「　」当空白合并，断言改为比较 `textContent`；ESLint 不允许模板字符串里直接写全角空格，改用 `'\u3000'`。English: `toHaveTextContent` collapses the ideographic space as whitespace, so the row assertion compares `textContent`; ESLint forbids a raw ideographic space in a template, so it is `'\u3000'`.
- result: 中文：新增 `profilePrototype.test.tsx` 20 个测试；`web` 全部测试、lint、typecheck 通过。English: 20 new tests in `profilePrototype.test.tsx`; all `web` tests, lint and typecheck pass.
- follow-up: 中文：CI-D-010 列出每个"暂不做"部分缺的契约；截图用例 `web-profile-*` 由负责人运行。English: CI-D-010 lists what each "not now" part lacks; the owner runs the `web-profile-*` screenshot cases.
