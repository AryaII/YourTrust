# 悬赏广场接口原来不存在；模拟支付页只在开发环境开 / The bounty hall endpoint did not exist; the mock payment page is dev-only
- agent: a-ledger
- feature: FR-BT-1, FR-AC-3 (CI-C-004 (1)(2)(5))
- type: trade-off
- context（中）：负责人要求给 `listBounties` 定排序；一查，服务端根本没注册 `GET /bounties`（`getBounty` 也没有），网站一直连 Prism。/ (EN) The owner asked to fix the order of `listBounties`; the server had never registered `GET /bounties` (nor `getBounty`), the website had only ever used Prism.
- decision 1（中）：领域在 B 的 `claims` 表，本模块不能 JOIN。选了 Directory 先取该领域全部说法 id 再 `ANY(...)`，简单正确但无上限；没选“在 cmd/api 里写跨表查询”。长期方案（`bounties.domain` 冗余列）记 CI-A-011。/ (EN) The domain lives in B's `claims`; no JOIN allowed. Chose Directory ids + `ANY(...)`: correct, unbounded; not a cross-table query in cmd/api. Long-term fix (`bounties.domain`) in CI-A-011.
- decision 2（中）：同一时刻的悬赏按 `id` 倒序，分页才稳定；把 `id DESC` 改成 `ASC` 后 `TestFR_BT_1_ListBountiesStablePaging_Integration` 失败。/ (EN) Ties broken by `id DESC` for stable pages; flipping it to `ASC` fails the paging test.
- decision 3（中）：模拟支付页 fail closed：只有 `YT_ENV` 恰好为 dev/ci 才挂路由，未设置也算生产（虽然 `Env` 默认 dev）；`gateway_ref` 由订单号派生，重复点击走 E43 已支付分支。/ (EN) Mock page fails closed: mounted only for `YT_ENV` exactly dev/ci, unset counts as production (although `Env` defaults to dev); `gateway_ref` derives from the order id, so repeat presses hit the E43 paid branch.
- result（中）：10 次并发点击只入账 1 次；12 个并发列表请求在 2 连接池上全部 200。/ (EN) 10 concurrent presses credit once; 12 concurrent lists on a 2-connection pool all answer 200.
- follow-up: CI-A-011（`getBounty`、领域过滤、Vite 代理 / `getBounty`, domain filter, Vite proxy）
