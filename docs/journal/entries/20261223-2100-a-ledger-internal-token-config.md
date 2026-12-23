# AI_SERVICE_TOKEN moves into config; the placeholder had to grow

- agent: a-ledger (a1) · feature: FR-BT-5 Go half, CI-B-012 (3), CI-D-003 (4) · trigger: design trade-off
- context（中）：令牌从 `cmd/api` 的 `os.Getenv` 移进 `config.Config.AIServiceToken`，由 `checkSecrets` 检查。/ (EN) The token moved from `os.Getenv` in `cmd/api` into `config.Config.AIServiceToken`, checked by `checkSecrets`.
- decision（中）：为空仍允许（内部接口全部 401），设置了但不足 32 字节就拒绝启动；只报名字和长度。旧占位值 24 字节，会让 `make up` 起不来，所以 `.env.example` 改成 41 字节，`TestEnvExamplePlaceholdersAreLongEnough` 也检查它。/ (EN) Empty stays allowed (every internal call 401); set but under 32 bytes refuses to start, reporting only name and length. The old 24-byte placeholder would have stopped `make up`, so `.env.example` now has a 41-byte one, and `TestEnvExamplePlaceholdersAreLongEnough` checks it.
- risk（中）：负责人已有的 `.env` 若是旧占位值，服务端会拒绝启动，需手动换成 ≥32 字节。/ (EN) An existing `.env` with the old placeholder now stops the server; the owner must set a value of at least 32 bytes.
- follow-up: compose gives ai-service `YT_AI_CONTENT_BASE_URL` (server:8080, not through Nginx).
