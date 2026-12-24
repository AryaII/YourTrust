# docs/screens — screenshots of the built pages

**中文。** 本目录放 `make screens` 生成的截图：每个页面、每个状态一张 PNG，文件名固定，每次运行覆盖，所以仓库里只有一份。负责人拿它们和 `docs/prototype/` 的原型对比。网站 1280 px 宽，侧边栏 400 px 宽，整页截图；时间固定为北京时间 2026-12-24 10:00；接口由 `web/screens/cases.ts` 里的固定数据回答。生成方法和检查见 `web/README.md`「Screenshots」。

**English.** Screenshots written by `make screens`: one PNG per page and state, fixed names, overwritten on every run, so the repository holds one copy. The owner compares them with the prototype in `docs/prototype/`. Website 1280 px wide, side panel 400 px, full page; the clock is fixed at 2026-12-24 10:00 Beijing time; the API is answered from the fixed data in `web/screens/cases.ts`. How to run and what is checked: `web/README.md`, section "Screenshots".

| File | Page and state | Prototype |
|---|---|---|
| `web-home.png`, `web-home-empty.png` | 热点首页：有说法 / 空 | `Home.dc.html` |
| `web-search.png` | 搜索结果 | `Home.dc.html` |
| `web-claim-guest.png` | 说法页：访客 | `Claim.dc.html` |
| `web-claim-not-voted.png` | 说法页：已登录未投票 | `Claim.dc.html` |
| `web-claim-voted.png` | 说法页：已投票（三段可信度条、喜爱度条、带 [1] [2] 引用的 AI 总结、悬赏核实） | `Claim.dc.html` |
| `web-claim-reference.png` | 说法页：点了 AI 总结里的 [2]，滚到第二条证据并短暂标出 | `Claim.dc.html` |
| `web-claim-tip.png` | 说法页：打开第一条证据的打赏行 | `Claim.dc.html` |
| `web-claim-opinions.png` | 说法页：「观点」标签 | `Claim.dc.html` |
| `web-claim-new.png` | 发起核实 | — |
| `web-bounties.png` | 悬赏大厅 | `Plaza.dc.html` |
| `web-bounty-new.png` | 发布悬赏 | `Bounty.dc.html` |
| `web-bounty-visitor-open.png` | 悬赏详情：他人看待接单的悬赏 | `Detail.dc.html` |
| `web-bounty-poster-open.png` | 悬赏详情：悬赏人，待接单 | `Detail.dc.html` |
| `web-bounty-taker-in-progress.png` | 悬赏详情：接单人，进行中 | `DetailTaker.dc.html` |
| `web-bounty-poster-pending-acceptance.png` | 悬赏详情：悬赏人，待验收 | `Detail.dc.html` |
| `web-wallet.png`, `web-topup.png` | 钱包、充值 | `TopUp.dc.html` |
| `web-login.png`, `web-register.png` | 登录、注册 | `Login.dc.html` |
| `web-login-prompt.png` | 访客打开需登录的页面 | — |
| `web-not-found.png` | 404 | — |
| `ext-exact-guest.png`, `ext-exact-signed-in.png` | 侧边栏：已匹配（访客 / 已登录，含「你觉得它是真的吗？」） | `Main.dc.html` |
| `ext-related.png` | 侧边栏：可能相关 | `Main.dc.html` |
| `ext-none.png` | 侧边栏：未匹配 | `Main.dc.html` |
| `ext-unverifiable.png` | 侧边栏：不可核实 | `Main.dc.html` |
| `ext-unsupported.png`, `ext-skipped.png`, `ext-error.png` | 侧边栏：不支持的页面（E23）/ 不查询名单（E11）/ 暂时无法查询（E13） | — |
| `ext-settings.png` | 侧边栏：隐私设置 | `Main.dc.html` |
| `ext-login.png` | 侧边栏：登录 | — |
