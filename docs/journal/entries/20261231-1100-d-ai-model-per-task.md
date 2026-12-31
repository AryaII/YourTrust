# 按任务选模型 / A model per task (CI-D-020 (3))
- agent: d-ai (a3)
- feature: CI-D-020 (3)（不翻转功能 / no feature flip）
- type: trade-off
- context: 中文：负责人同意 `YT_AI_MODEL_PRECHECK`、`_SUMMARY`、`_JUDGE`、`_VERIFY`，空时用 `YT_AI_MODEL`。English: the owner accepted `YT_AI_MODEL_PRECHECK`, `_SUMMARY`, `_JUDGE`, `_VERIFY`, each falling back to `YT_AI_MODEL`.
- problem / decision: 中文：选模型放在哪一层？任务代码不知道配置，引擎不该知道厂商；放在提供者里按 `CompletionRequest.task` 选，修复调用沿用同一任务的模型。English: where to pick? Task code does not see config and the engine should not know vendors; the provider picks by `CompletionRequest.task`, so a repair call keeps its task's model.
- fix / choice: 中文：`config.TASK_MODEL_VARS` 是唯一的表；一个测试扫描代码里所有 `task="..."`，改名而不改表会失败（否则会静默用回 `YT_AI_MODEL`）。回答没有 `model` 时，事件带发出去的那个模型，而不是 `YT_AI_MODEL`。English: `config.TASK_MODEL_VARS` is the one table; a test scans every `task="..."` in the code, so renaming a task without the table fails (it would otherwise silently fall back to `YT_AI_MODEL`). When the answer has no `model`, the event carries the model that was sent, not `YT_AI_MODEL`.
- result: 中文：`pytest` 2224 通过（新增 CI-D-020 测试 14 个）；检查命令每个任务打印一行 `model.<task>`。English: `pytest` 2224 passed (14 new CI-D-020 tests); the check command prints one `model.<task>` line per task.
- follow-up: 中文：等负责人的首批真实调用。English: wait for the owner's first real calls.
