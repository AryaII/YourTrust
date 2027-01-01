# A busy Ant Design button changes its accessible name / 忙碌中的 Ant Design 按钮换了无障碍名称

- 中文：type bug；e2e。主机 2027-01-01 23:44：`claim.spec.ts:49` 点「喜欢」后 5 s 找不到按钮；`createClaimThroughPage` 20 s 点不到「发起」。两处都在点击后用精确名称找同一个按钮。
- 中文：怎么发现：jsdom 里渲染 `loading` 的 `Button`，名称是「loading 喜 欢」（图标的 `aria-label="loading"` 进了名称），`/^喜\s*欢$/` 匹配 0 个（`e2e/busy.test.ts`）。
- 中文：修复：`buttonName` 和 发起 定位允许前缀 `BUSY_PREFIX`；`describePage` 列出失败时仍未结束的请求（路径形状、已运行秒数、是否已有响应头）；发起循环包进 `expectOnPage`。没改页面。还不知道是什么让按钮忙了 5 s 和 20 s，要等主机重跑的描述。
- English: type bug; e2e. Host 2027-01-01 23:44: after `like.click()` the 喜欢 button was not found for 5 s (`claim.spec.ts:49`); 发起 could not be clicked for 20 s (`createClaimThroughPage`). Both looked the button up by its exact name right after clicking it.
- English: how found: jsdom with a `loading` `Button`: the name is 「loading 喜 欢」 (the icon's `aria-label="loading"` joins the name); `/^喜\s*欢$/` matches 0 (`e2e/busy.test.ts`).
- English: fix: `buttonName` and the 发起 locator allow `BUSY_PREFIX`; `describePage` lists the requests still open (path shape, seconds, whether the head came); the 发起 loop runs inside `expectOnPage`. No page changed. What kept the buttons busy for 5 s and 20 s is not known yet: it needs the description from the host rerun.
