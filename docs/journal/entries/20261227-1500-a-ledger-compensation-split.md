# 补偿金按支付时的比例拆分，但拆分结果只存在账本里 / The compensation is split by the percentages at payout, but the split lives only in the ledger
- agent: a-ledger
- feature: FR-AR-5 (E9; CI-A-024)
- type: trade-off
- context: 中文：B14 用 `P-COMPENSATE` 把发布时冻结的 20% 一次分给接单人、三位仲裁员和平台。English: B14 pays the 20 % hold frozen at publish to the taker, the three arbitrators and the platform in one `P-COMPENSATE`.
- problem / decision: 中文：比例按支付时取（可改），向下取整并夹在冻结额内，必须恰好用完冻结额；而对账要从业务记录重建每人所得，业务表里只有总额。English: percentages are taken at payout (they can change), floored and clamped to the hold, which must be consumed exactly; the reconciliation rebuilds each user's share from business records, which hold only the total.
- how found: 中文：`TestFR_AR_5_SharesSumToTheHold`（20 万组随机奖励、冻结额、比例）；读 `bounty.UserSums` 时发现无法得到份额。English: `TestFR_AR_5_SharesSumToTheHold` (200 000 random rewards, holds, percentages); reading `bounty.UserSums` showed the shares cannot be had.
- fix / choice: 中文：平台拿全部余数，金额为 0 的分录不写；对账不从账本反推份额（那是用账本核对账本），继续报 `bounty_unjudged`，建议加两列（CI-A-024）。English: the platform takes every remainder and 0-point legs are dropped; the reconciliation does not read the shares back from the ledger (checking the ledger against itself) and keeps reporting `bounty_unjudged`; two columns proposed (CI-A-024).
- result: 中文：12 个 `TestFR_AR_5_*` 通过，包括 2 个连接、12 张并发票只结算一次。English: 12 `TestFR_AR_5_*` pass, including 12 concurrent votes on 2 connections settling once.
- follow-up: 中文：CI-A-024。English: CI-A-024.
