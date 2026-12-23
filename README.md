# 有据 YourTrust

Crowdsourced fact-checking: a browser side panel shows what the community has found about the page you are reading,
and a website hosts claims, evidence, votes, review panels and points-backed bounties with arbitration.
Points are a double-entry ledger in PostgreSQL; every state change is an audited transition with an outbox event.
AI (Qwen / Claude behind one adapter) only summarises and pre-checks — it never decides and never moves points.
This repository is built by coding agents under the rules in **[`AGENTS.md`](AGENTS.md)** — read it first.

## Architecture

```
 extension (MV3 side panel) ─┐                       ┌─► PostgreSQL 16 (source of truth: ledger, state machines, outbox)
 web (React, Vite)  ─────────┼─► Nginx (TLS, rate ───┤─► Redis 7 (cache, counters, rate limits, idempotency marks)
                             │   limits, request id) │
                             │        │              ├─► Kafka (KRaft) ◄── outbox relay (worker) ──► consumers
                             │        ▼              ├─► Elasticsearch 8 + IK (search)
                             │   server (Go, Gin) ───┤─► MinIO (evidence materials)
                             │   worker (Go)         └─► ai-service (FastAPI) via ai.tasks / ai.results and HTTP
```

_(Placeholder; the owner's architecture document has the full picture.)_

## Quick start (owner's host or CI — needs Docker)

```bash
cp .env.example .env      # then replace every change-me value
make up                   # builds and starts everything, waits until all containers are healthy
make smoke                # services healthy, https://localhost/healthz, 44 tables, Kafka topics, MinIO, ES
```

Agents have no Docker (AGENTS.md §10). The owner runs `make infra-up` (shared middleware) and
`make ns-create NS=a1 OUT=../agent.env` (one namespace per agent); agents then use the `YT_*` variables.
Other commands: `make help`.

**`up --wait` and one-shot jobs.** `docker compose up --wait` waits for a one-shot job (`kafka-init`, `minio-ready`,
`minio-init`, `migrate`) to exit only when a selected service depends on it with `service_completed_successfully`;
otherwise it reports "container … exited (0)" as a failure. `make up` starts the whole stack, where `server` and
`worker` depend on every job, so `--wait` is fine there. `make infra-up` starts only the middleware, so it runs
`infra/infra-up.sh`: `up --wait` for the long-running services, then the jobs in `depends_on` order with their exit
codes checked; it exits non-zero and names the service on any failure (timeout `INFRA_WAIT_TIMEOUT`, default 180 s).
Do not run `docker compose up --wait` on a hand-picked subset that includes a job.

**MinIO images (interim, CI-037).** MinIO no longer publishes community images, so the stack uses
`cgr.dev/chainguard/minio` and `cgr.dev/chainguard/minio-client`. They have no shell or curl: `minio` has no
healthcheck, the job `minio-ready` (`mc ready`) waits for it, `minio-init` creates the bucket, and services that need
MinIO wait for `minio-init`. To run an mc command yourself:
`docker compose run --rm --no-deps -T minio-init <mc args>` (e.g. `ls local/yt-materials`). MinIO root credentials
must be URL-safe (`.env.example`).

## Directory map

| Path | What | Who may edit |
|---|---|---|
| `AGENTS.md` | rules for every agent | owner |
| `api/` | OpenAPI contracts (public API, ai-service) | owner |
| `events/` | Kafka topics, envelope, domain and telemetry event schemas, examples | owner |
| `db/migrations/0001*`, `0002*`, `db/tests/` | schema, seed data, invariants | owner (new migrations via `docs/contract-issues.md`) |
| `docs/conventions.md`, `docs/state-machines.md`, `docs/doc-sync-map.md` | shared conventions, state machines, fact map | owner |
| `docs/features.json` | feature checklist | owner; agents flip `passes` + `evidence` only |
| `docs/contract-issues.md` | gaps and change requests | agents append, owner decides |
| `tools/contract_check.py`, `tools/db_test.sh` | contract checker, schema test | owner |
| `.claude/`, `.devcontainer/`, `.github/CODEOWNERS`, `.github/pull_request_template.md`, `.gitignore` | agent sandbox, permissions, review rules | owner |
| `.github/workflows/` | CI: `ci.yml` is the only workflow (the Phase 0 copy in `infra/ci/` was deleted, CI-A-010) | owner pushes (agent tokens have no `workflow` scope) |
| `server/` | Go API + worker (`internal/platform`, `ledger`, `bounty`, `arbitration`: A; other modules: B) | A / B |
| `ai-service/` | Python FastAPI service, model and search adapters | D |
| `web/`, `extension/` | website + admin console, Chrome MV3 side panel | C |
| `testdata/` | fixtures shared by several languages (URL normalisation) | C / B |
| `infra/` | Nginx, Kafka/Redis/ES/MinIO setup, namespaces, smoke | A (owner runs the Docker parts) |
| `tests/e2e/`, `perf/` | end-to-end and k6 tests | owner + test agent |
| `docs/journal/`, `docs/interview/` | development journal, interview material | agents / journal agent |

## Branch protection (GitHub settings, owner)

Protect `main`: require a pull request, the CODEOWNERS review, and the status checks `contract`, `db`, `server`,
`ai-service`, `web`, `extension`, `secrets` (`compose-smoke` runs on `main` and on pull requests that touch
infrastructure). No force pushes, no deletions. Agents push only their own `agent/*` branch.
