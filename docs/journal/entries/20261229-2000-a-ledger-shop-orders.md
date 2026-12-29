# 积分商城下单：一次点击只买一次，422 和未知商品先记录再写 / Shop orders: one click buys once; the 422 and the unknown item logged before the code
- agent: a-ledger
- feature: FR-AC-4, CI-A-032
- type: trade-off, deviation
- context: 中文：`listShop`、`createShopOrder`（`P-SHOP`）、`listShopOrders`，表和记账规则早已在契约里。English: `listShop`, `createShopOrder` (`P-SHOP`) and `listShopOrders`; the tables and the posting were in the contract already.
- problem / decision: 中文：契约声明了 422 却没有错误码（`docs/deferred.md` 第 57 项），未知或下架的商品没有 404 可用。English: the contract declares a 422 with no code (row 57 of `docs/deferred.md`), and an unknown or withdrawn item has no 404 to use.
- fix / choice: 中文：422 = `IDEMPOTENCY_KEY_REUSED`（同键换商品，含幂等记录过期后），未知/下架 = 400 `exists`，同 `createBounty`；写代码前记入 CI-A-032。`idem_key` = 用户 id + 键，同打赏；没选"按（用户, 商品）去重"：同一商品本来就允许买多次。English: 422 = `IDEMPOTENCY_KEY_REUSED` (same key, other item, also after the stored response expired), unknown/withdrawn = 400 `exists`, as `createBounty`; logged as CI-A-032 before the code. `idem_key` = user id + key, as for tips; not chosen: dedup by (user, item), since buying one item twice is allowed.
- result: 中文：`TestFR_AC_4_*` 13 个集成测试一次通过，包括 2 个连接 12 个并发（同键只一单；100 积分抢 50 的商品恰好两单成功）；对账无差异。English: the 13 `TestFR_AC_4_*` integration tests passed first run, including 12 concurrent requests on 2 connections (one key → one order; 100 points racing for a 50-point item → exactly two orders); the reconciliation finds nothing.
- follow-up: 中文：CI-A-032 待负责人确认；`shop_orders` 没有 `user_id` 索引，商城不在压测路由上，暂不需要。English: CI-A-032 awaits the owner; `shop_orders` has no `user_id` index, not needed while the shop is off the load routes.
