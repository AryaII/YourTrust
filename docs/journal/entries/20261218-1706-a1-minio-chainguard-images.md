# MinIO 社区镜像下架，改用无 shell 的 Chainguard 镜像 / MinIO community images gone, moved to shell-less Chainguard images
- agent: a1 (fix-minio-images) · feature: none (infra, `make infra-up`) · type: incident, trade-off
- context: 负责人主机上 `make infra-up` 拉取 `minio/minio`、`minio/mc` 失败 / `make infra-up` on the owner's host could not pull `minio/minio` and `minio/mc`
- problem / decision: 新镜像没有 sh/curl，原来的 `mc ready` 健康检查和 `sh -c 'mc alias set … && mc mb …'` 都不能用 / the new images have no sh/curl, so the `mc ready` healthcheck and `sh -c 'mc alias set … && mc mb …'` no longer work
- how found: 负责人报告拉取失败；`mc ready` 源码确认它每 5 秒轮询、连接被拒也不退出 / owner reported the pull failure; the `mc ready` source shows it polls every 5 s and does not exit on connection refused
- fix / choice: 每个容器一条 mc 命令：`minio-ready`（`mc ready`）→ `minio-init`（`mc mb --ignore-existing`），别名用 `MC_HOST_local`；脚本用 `compose run --rm minio-init`。没选 `restart: on-failure` 重试，因为它和 `service_completed_successfully` 的配合不确定 / one mc command per container: `minio-ready` (`mc ready`) → `minio-init` (`mc mb --ignore-existing`), alias from `MC_HOST_local`; scripts use `compose run --rm minio-init`. Rejected `restart: on-failure` retries: unclear interaction with `service_completed_successfully`
- result: 用替身 docker 测试了 ns 脚本和 smoke 第 1 步；真实镜像未在沙箱中运行 / ns scripts and smoke step 1 tested against a stub docker; the real images were not run in the sandbox
- follow-up: contract-issues CI-037（固定摘要；换成仍在维护的 S3 兼容服务）/ CI-037 (pin digests; replace with a maintained S3-compatible server)
