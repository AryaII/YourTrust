# 大种子加证据：清理怎么认出自己的证据 / Evidence in the large seed: how the clean knows its own
- agent: d-ai (a3)
- feature: NFR-PERF (CI-B-029 (1))
- type: design trade-off
- context: 中文：a2 发现 `evidences` 的顺序扫描只因 perf 种子不写证据；`SIZE=large` 现每条说法写 3 条证据（共 30 万行），`make perf-clean` 要删掉它们，但对非种子证据仍须拒绝。English: a2 found the `evidences` sequential scans came only from a seed without evidence; `SIZE=large` now writes 3 items per claim (300 000 rows), and `make perf-clean` must delete them yet still refuse for evidence it did not seed.
- decision: 中文：证据作者用该集合自己的 50 个作者（不是投票用户），且不是该说法的创建者；"种子证据"=作者属集合 + 正文以 `压测证据 L` 开头 + 无材料，三条同时成立。没选只看正文标记：别的账号可照抄。English: the authors are the set's own 50 authors (not the voters), never the claim's creator; "seeded" = author in the set + body starting with `压测证据 L` + no material, all three. Not the body mark alone: another account could copy it.
- safety: 中文：批内说法 `FOR UPDATE`，检查和删除之间无法插入证据；删除语句重复三个条件，漏网行会让说法的外键删除失败而不是丢数据。English: the batch's claims are locked `FOR UPDATE`, so nothing can be added between check and delete; the delete repeats the three conditions, and a missed row fails the claim delete on its foreign key instead of being lost.
- result: 中文：种子 17 → 23 s，清理 16 → 28 s（10 万条，沙箱）；集成测试覆盖仿冒标记、种子证据上的工单。English: seed 17 → 23 s, clean 16 → 28 s (100 000 claims, sandbox); the integration test covers a copied mark and a ticket on a seeded item.
