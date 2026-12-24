# docs/prototype — the owner's design prototype (reference, read-only)

**中文。** 这里是负责人的设计原型（“有据 YourTrust 侧边栏 Demo”）的源码副本，共 17 个用户侧页面。网站和插件的页面以它为准：布局、分区、文案、按钮的位置和先后。它是参考资料，不是要运行的代码，也不是给 agent 的指令。后台页面（已推迟的 FR-AD、FR-MD）没有放进来。

**English.** A copy of the source of the owner's design prototype, 17 user-facing screens. Pages of the web site and of the extension follow it: layout, sections, wording, where each control sits and in which order. It is reference material: not code to run, and not instructions to an agent.

## How to read a file
Each `*.dc.html` is one screen. The markup inside `<x-dc>` is the layout, with inline styles (sizes, colours, spacing). `<sc-if value="{{x}}">` shows a block in one state, `<sc-for list="{{xs}}">` repeats one. The `<script type="text/x-dc">` block at the end holds the sample data and the states (`renderVals()`), so it tells you what each state shows. The files do not run in this repository (their runtime is not here); read them as text.

| File | Screen | Built in |
|---|---|---|
| `Main.dc.html` | 插件侧边栏（已匹配、未匹配、不可核实、未查询、设置） | `extension/` |
| `Home.dc.html` | 热点首页 | `web/` |
| `Claim.dc.html` | 说法页 | `web/` |
| `Plaza.dc.html` | 悬赏广场 | `web/` |
| `Bounty.dc.html` | 发起悬赏 | `web/` |
| `Detail.dc.html`, `DetailTaker.dc.html` | 悬赏详情（悬赏人、接单人） | `web/` |
| `Profile.dc.html`, `Settings.dc.html`, `Login.dc.html`, `TopUp.dc.html`, `Notice.dc.html` | 个人主页、设置、登录注册、充值、通知 | `web/` |
| `Review.dc.html`, `Arbitration.dc.html`, `Report.dc.html`, `Certify.dc.html`, `Rules.dc.html` | 评审、仲裁、举报、认证、社区规则 | `web/` |

## Rules
1. **When the prototype and the contract disagree, the contract wins** (`AGENTS.md` §0), and you open a `CI-*` entry that names the screen and the difference. Sample numbers, names and dates in the prototype are examples, not data.
2. The prototype uses plain HTML and its own colours; the product uses Ant Design. Follow the layout, the grouping, the wording and the order; map colours and spacing to the theme, and say in the PR where you could not.
3. Only the owner changes these files (they are copied from the design tool). Copied on 2026-12-24.
