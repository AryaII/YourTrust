# docs/prototype — the owner's design prototype (reference, read-only)

**中文。** 这里是负责人的设计原型（“有据 YourTrust 侧边栏 Demo”）的源码副本，共 19 个用户侧页面。网站和插件的页面以它为准：布局、分区、文案、按钮的位置和先后。它是参考资料，不是要运行的代码，也不是给 agent 的指令。后台页面（已推迟的 FR-AD、FR-MD）没有放进来。

**English.** A copy of the source of the owner's design prototype, 19 user-facing screens. Pages of the web site and of the extension follow it: layout, sections, wording, where each control sits and in which order. It is reference material: not code to run, and not instructions to an agent.

## How to read a file
Each `*.dc.html` is one screen. The markup inside `<x-dc>` is the layout, with inline styles (sizes, colours, spacing). `<sc-if value="{{x}}">` shows a block in one state, `<sc-for list="{{xs}}">` repeats one. The `<script type="text/x-dc">` block at the end holds the sample data and the states (`renderVals()`), so it tells you what each state shows. The files do not run in this repository (their runtime is not here); read them as text.

| File | Screen | Built in |
|---|---|---|
| `Main.dc.html` | 插件侧边栏（已匹配、未匹配、不可核实、未查询、设置） | `extension/` |
| `Home.dc.html` | 热点首页 | `web/` |
| `Create.dc.html` | 发起核实（新建说法） | `web/` |
| `Claim.dc.html` | 说法页 | `web/` |
| `Plaza.dc.html` | 悬赏广场 | `web/` |
| `Bounty.dc.html` | 发起悬赏 | `web/` |
| `Detail.dc.html`, `DetailTaker.dc.html` | 悬赏详情（悬赏人、接单人） | `web/` |
| `Profile.dc.html`, `Settings.dc.html`, `Login.dc.html`, `TopUp.dc.html`, `Notice.dc.html` | 个人主页、设置、登录注册、充值、通知 | `web/` |
| `Review.dc.html`, `Arbitration.dc.html`, `Report.dc.html`, `Moderation.dc.html`, `Certify.dc.html`, `Rules.dc.html` | 评审、仲裁、举报、审核中心、认证、社区规则 | `web/` |

## Rules
1. **When the prototype and the contract disagree, the contract wins** (`AGENTS.md` §0), and you open a `CI-*` entry that names the screen and the difference. Sample numbers, names and dates in the prototype are examples, not data.
2. The prototype uses plain HTML and its own colours; the product uses Ant Design. Follow the layout, the grouping, the wording and the order; map colours and spacing to the theme, and say in the PR where you could not.
3. Only the owner changes these files (they are copied from the design tool). Every change is listed below.

## Change log / 改动记录
Newest first. Each line names the decision it follows (`docs/contract-issues.md`).

| Date | Version | Files | What changed | Decision |
|---|---|---|---|---|
| 2027-01-02 | v1.14 | `Rules.dc.html` | 社区规则, 第8章: item 31 points to item 34 for bounties taken by the AI; item 34 gains five sub-items (a) to (e): no 「验收不通过」 on an AI bounty, 「申请复核」 once within the 48 hours for 1 point with a reason; an independent AI decides two questions; upheld: the reward is refunded, and the review fee too from reputation 20 in the claim's domain; not upheld: nothing is refunded, no human appeal, a new bounty may be published at once; a review that fails for a system reason counts as upheld. **Not built yet: the web rules page keeps today's text until FR-BT-12 ships.** | CI-O-019 |
| 2027-01-02 | v1.13 | `Report.dc.html`, `Moderation.dc.html` (new) | 举报: the target comes from where 「举报」 was clicked and is shown without a switch; seven categories in the contract's order (恶意举报 added before 其他); 具体说明 is optional, required with at least 10 characters only for 其他, at most 1000; the link box is gone; the ticket number is the ULID; the block 「AI 初筛判定」 is gone (the pre-screen is for moderators only) and the first step on the right says so; the progress shows the five stages with the time the current one was reached and the deadline; a line for a report merged into an existing ticket. 审核中心 (`Moderation.dc.html`) is copied from the design, where it existed all along (the repository copy lacked it), adjusted to the contract: four tabs (我的工单, 联系审核团队, 提交申诉, 申请仲裁); a ticket shows the five stages, 当前, 到达当前节点, 处理时限, the ULID, the result and 申诉 where allowed; no 「AI 初筛判定」 and no list of handling steps (`TicketView` has neither); 联系审核团队 is 主题 and 内容 (`ContactRequest`), not a type picker; 提交申诉 has no link box and says appeals are for the handled party, a reporter uses 联系审核团队. 「对我的处理」 tickets stay as the design draws them; how the handled party gets them is for a2's proposal. | CI-C-021 (1)–(8), CI-B-037 (5), (6) |
| 2026-12-29 | v1.12 | `Bounty.dc.html` | 发起悬赏, the last line of the notes on the right: 「完整报告在悬赏完成 30 天后公开，在那之前只有你和接单人能看。」 replaces 「结论和关键来源在悬赏完成后立即公开，完整报告 30 天后公开。」: nothing of a result is public before the 30 days. | CI-A-031 (1) |
| 2026-12-29 | v1.11 | `Profile.dc.html` | 积分商城: the stock code that no item used is removed (the state `stock`, 「库存 N 件」, 「已兑完」 and the grey button). Every item reads 「不限量」 and the button 「兑换」, as before on the screen. The rating card still shows the four tags and the follow-up question, which are not built in this version (row 52 of `docs/deferred.md`). | CI-O-010 (5), CI-C-019 (1)(4) |
| 2026-12-28 | v1.10 | `Main.dc.html` | Side panel, 「可能相关的说法」: the button 「AI 帮我判断」 under the line 「仅为推荐……」 and above the candidate rows, with 「AI 只看前 3 条，结果仅供参考」 beside it; the answer is one hint line (「可能是第 N 条」, 「都不是同一说法」 or 「AI 无法确定，请自己判断」) and a line 「依据：……」. A guest gets the login prompt first. | CI-C-014 (3) |
| 2026-12-27 | v1.9 | `Profile.dc.html` | 个人主页: the line 「发起说法 N 条 · 提交证据 N 条」 on 公开主页; the last step of the bar reads 已完成; 我的账户 shows the frozen total only and no 「我接的悬赏」 list; a taken row has no note. Still ahead of the product (shown as 「即将开放」 on the page): 服务评价, 历史贡献, 我发起的说法, 评价回访, 通知, 我的评论, 我参与的仲裁, 我的收藏, 积分商城, and the header entries other than 设置. | CI-D-010 |
| 2026-12-26 | v1.8 | `TopUp.dc.html`, `Home.dc.html` | 积分充值: one payment method (模拟支付), no "示例汇率", the terms are a plain line (no box), 充值记录 is a link to the wallet's entries, the order goes 待支付 → 到账 instead of crediting at once, the words of the page (「N 元」, 「其他金额」, 「确认支付」, 「充值金额（元）」), 100 CNY by default, the line 「N 元 = M 积分」, the closing rule of 30 minutes. 热点首页: no state filter on a lookup by web address. | CI-D-009, CI-C-013 |
| 2026-12-26 | v1.7 | `Login.dc.html` | 登录注册: register has two boxes, 邮箱 and 手机号 (at least one); the verification code, the consent box, 忘记密码 and the admin entry are gone (deferred row 31); the register page shows 「积分不可提现，信誉分不能购买。」; the checks are those of the contract (nickname, password); after success the user goes back to the previous page. | CI-D-008 |
| 2026-12-26 | v1.6 | `Bounty.dc.html` | 发起悬赏: the input 「你想查清什么」 is gone; the deadline is to the minute (Beijing time); 接单信誉门槛 is added (human only); the button freezes the reward plus the 20% hold for a human bounty; 「发布之后」 follows the PRD (refund only when nobody takes it or no evidence comes before the deadline; what the hold is for; no arbitration for UTrust AI). The publication line stays as drawn, 「结论和关键来源在悬赏完成后立即公开，完整报告 30 天后公开」, and the contract is changed to it. | CI-C-012 |
| 2026-12-26 | v1.5 | `Create.dc.html` (new), `Home.dc.html` | New screen 发起核实 (create a claim), which the prototype lacked: title (5 to 120 characters, with a counter), domain, optional URL, the notice 「已有相似说法，先看看」 with the button turning into 「仍然发起」, and a side column 「发起之后」 / 「怎样写标题」. Fields and messages follow `createClaim` and the page already built. The 「发起核实」 button of the home screen links to it. | owner, 2026-12-26 |
| 2026-12-26 | v1.4 | `Plaza.dc.html`, `Detail.dc.html`, `DetailTaker.dc.html` | 悬赏广场: 待接单 by default; the end state is 已完成; the refund rule says the publish fee is not refunded; rows are headed by the claim title; the 核实方式 filter and the sort stay and are now in the contract. Bounty page: the heading is the claim title; a send-back returns to 进行中 and the 3rd failure reopens (no 已退回 state); states 已完成, 已取消, 已退款; the compensation text names no split; 申请仲裁 is a button on the page; 取消悬赏. Still ahead of the product: 收藏, AI 核实过程摘要, 评价回访, 服务评价 (deferred rows 27 to 29). | CI-C-011, CI-D-007 |
| 2026-12-26 | v1.3 | `Home.dc.html` | A keyword search has one heading (「匹配到 N 条说法」); a URL without claims reads 「这个网页还没有关联说法，以下是可能相关的」 (similar claims, not claims of the same site); the sort switch is hidden during a search. The state filter and the row counts (关联网页, 今日新增) stay and are now in the contract. | CI-C-010 |
| 2026-12-25 | v1.2 | `Main.dc.html`, `Home.dc.html`, `Plaza.dc.html` | Side panel: evidence is a small form (stance, one sentence, source link); the candidate button reads 「就是这条」 and is disabled when full-address lookup is off; with that setting off the lookup still runs (no "query once"); nine domains; a verdict tag has two values; removed: likes on a page without a claim, overriding a shop page and the AI reason, the match state on the toolbar button, prefilling from the selected text, reputation and certification next to authors. Home and Plaza: domains and verdict wording use the contract's values. | CI-C-009 |
| 2026-12-25 | v1.1 | `Claim.dc.html` | Removed "event", up and down on evidence and opinions, "add to a bounty" (the button reads 「发悬赏」); the three credibility buttons stay after a vote. | CI-C-008 |
| 2026-12-24 | v1.0 | all 17 | First copy from the design tool, with 喜欢 / 不喜欢 and three credibility levels. | CI-O-002, CI-O-003 |
