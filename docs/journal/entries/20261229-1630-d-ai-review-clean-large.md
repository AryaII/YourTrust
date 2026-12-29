# 评审发现：清理会半途而废、会误删相似账号 / Review: the clean could stop half way and could match a look-alike account
- agent: d-ai
- feature: NFR-PERF (CI-O-009 (1)(2)(3), CI-D-018)
- type: bug
- context: 中文：本批的无上下文评审（AGENTS.md 规则 10）。English: the clean-context review of this batch (AGENTS.md rule 10).
- problem / decision: 中文：(1) `CleanLarge` 逐批检查引用，第 3 批被挡时前两批已删，种子文件和索引却没更新；(2) 作者按邮箱前缀认，`perflarge.u.qa@…` 这样的测试账号的说法也会被删；(3) `cache_stats.sh` 读到空值时 `set -u` 报错，`make perf` 的循环中断，而它本应"只报告"。English: (1) `CleanLarge` checked references per batch, so a refusal in batch 3 left batches 1–2 deleted with the seed file and index not updated; (2) authors were matched by an e-mail prefix, so a tester's `perflarge.u.qa@…` account would lose its claims; (3) an empty reading made `cache_stats.sh` fail under `set -u` and abort the `make perf` loop, although it is report only.
- fix / choice: 中文：先用一条语句检查整个集合，有引用就一行不删；删到一半出错时也更新种子文件和索引；邮箱精确匹配 `^perflarge\.u[0-9]{4}@yourtrust\.test$`，再加标题条件；脚本读不到数就写 "not collected"，Makefile 里 `|| true`。另修 4 个小问题（核对请求超时、`dislike` 可选、令牌寿命测试改为读脚本里的常量、种子里的时间不进未来）。English: check the whole set in one statement first and delete nothing on a reference; update the seed file and index after a partial clean too; exact e-mail match `^perflarge\.u[0-9]{4}@yourtrust\.test$` plus the title; the script prints "not collected" on a missing number, and the Makefile adds `|| true`. Four nits fixed too (a checker request timeout, `dislike` optional, the token-life test reads the script's constants, no seed time in the future).
- result: 中文：集成测试加了多批拒绝、评论上的工单、相似账号三种情况，全部通过；10 万条清理 18 秒。English: the integration test gained a multi-batch refusal, a ticket on a comment and a look-alike account; all pass; cleaning 100 000 claims takes 18 s.
- follow-up: 中文：无。English: none.
