# 页面关联缓存的旁路竞态：用代际计数保护回写 / Lookup cache-aside race: a generation counter guards the write-back
- agent: b-content
- feature: FR-PL-1 (architecture 9.6 step 5)
- type: bug
- problem（中）：查询 T1 没命中缓存，从 PostgreSQL 读到旧的绑定列表；这时 createClaim 提交并删除缓存；之后 T1 把旧列表写回缓存。网址原来就有绑定时，旧列表要存 10 分钟，新说法在这段时间里查不到。另外删除缓存发生在 201 发出之后，用的是请求的 ctx。/ (EN) Lookup T1 misses and reads the old bindings from PostgreSQL; createClaim commits and deletes the key; T1 then writes the old list back. If the URL already had bindings, the stale list lives 10 min and the new claim is invisible. Also the delete ran after the 201, on the request ctx.
- how found（中）：PR 的独立评审（AGENTS.md 规则 10）。/ (EN) The clean-context PR review (AGENTS.md rule 10).
- fix（中）：`ForgetURL` 在一个 MULTI 里执行 `INCR yt:lookup:gen:<hash>`（TTL 1 小时）和 DEL；查询用 MGET 同时读缓存项和代际，回写用 Lua 比较后写入，代际变了就不写。createClaim 改为直接调用 `idempotency.Run`，在提交之后、写 201 之前删除缓存，使用 `context.WithoutCancel` 加 500 ms 超时。没有选延迟双删，因为它只是缩短窗口，并不能消除竞态。/ (EN) `ForgetURL` runs `INCR yt:lookup:gen:<hash>` (TTL 1 h) and DEL in one MULTI; lookups MGET entry and generation and write back with a Lua compare-and-set. createClaim now calls `idempotency.Run` and invalidates after the commit, before the 201, on `context.WithoutCancel` with a 500 ms timeout. Not a delayed double delete: it narrows the window but does not close it.
- result（中）：`TestFR_PL_1_CacheRaceKeepsNewBinding_Integration` 能稳定复现这个交错顺序，现在通过；把 Lua 里的代际比较去掉后，这个测试失败（变异测试）。/ (EN) `TestFR_PL_1_CacheRaceKeepsNewBinding_Integration` reproduces the interleaving deterministically and passes; with the generation check removed from the Lua script it fails (mutation).
- follow-up: `bindClaimSource`（FR-PL-5）必须使用同一个 `ForgetURL`。/ (EN) `bindClaimSource` (FR-PL-5) must use the same `ForgetURL`.
