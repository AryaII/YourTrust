# YourTrust — every command of AGENTS.md §5. Targets marked (docker) run on the owner's host or in CI only;
# agents have no Docker (AGENTS.md §10) and use the YT_* variables of their namespace instead.
SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

COMPOSE   ?= docker compose
PY        ?= python3
GO        ?= go
GOENV     := GOTOOLCHAIN=local
VENV_AI   := ai-service/.venv
AI_BIN    := $(VENV_AI)/bin
NPM_DIRS  := web extension
HAS_DOCKER := $(shell command -v docker >/dev/null 2>&1 && echo yes)
# hash of the Nginx config for the `yt.nginx-conf-sha256` label in docker-compose.yml: `make up` recreates Nginx
# exactly when the config changed (integration finding 3)
export YT_NGINX_CONF_SHA256 := $(shell sha256sum infra/nginx/nginx.conf 2>/dev/null | cut -d' ' -f1)
OAPI_CODEGEN := github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.4.1
SQLC         := github.com/sqlc-dev/sqlc/cmd/sqlc@v1.27.0
GOLANGCI     ?= golangci-lint

.PHONY: help up down migrate migrate-down gen gen-sqlc lint lint-deps test test-int test-fr smoke mock contract-check db-test \
        dlq-replay es-reindex seed-reviewers perf perf-seed perf-clean perf-tokens perf-steady perf-fault perf-spike perf-queries perf-compare screens infra-up infra-down infra-reset ns-create ns-drop certs monitor-up monitor-down pg-stat-reset pg-stat-top deps

help: ## list targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

# ── stack (docker) ────────────────────────────────────────────────────────────────
certs: ## self-signed TLS certificate for https://localhost (.data/nginx-certs)
	infra/nginx/gen-cert.sh

# `--wait` is safe here: every one-shot job (kafka-init, minio-ready, minio-init, migrate) has a dependent with
# `service_completed_successfully` (server, worker, minio-init), so Compose waits for it to exit 0. For a subset of
# services without those dependents use infra/infra-up.sh (see its header), not `up --wait`.
up: certs ## (docker) build and start everything, wait until healthy (max 180 s)
	$(COMPOSE) up -d --build --wait --wait-timeout 180

down: ## (docker) stop the stack (volumes kept)
	$(COMPOSE) --profile mock down

smoke: ## (docker) health of every service + DB tables + Kafka topics/round trip + MinIO + ES
	infra/smoke.sh

infra-up: ## (docker, owner) shared middleware for the agents: PG, Redis, Kafka, ES, MinIO, Prism (+ main DB migrated)
	COMPOSE="$(COMPOSE)" infra/infra-up.sh

infra-down: ## (docker, owner) stop the shared middleware (data kept)
	$(COMPOSE) --profile mock stop

infra-reset: ## (docker, owner) DELETE all dev data and start clean
	$(COMPOSE) --profile mock down -v --remove-orphans
	$(MAKE) infra-up

ns-create: ## (docker, owner) make ns-create NS=a1 OUT=../agent.env
	@test -n "$(NS)" && test -n "$(OUT)" || { echo "usage: make ns-create NS=a1 OUT=../agent.env"; exit 1; }
	infra/ns/ns-create.sh "$(NS)" "$(OUT)"

ns-drop: ## (docker, owner) make ns-drop NS=a1
	@test -n "$(NS)" || { echo "usage: make ns-drop NS=a1"; exit 1; }
	infra/ns/ns-drop.sh "$(NS)"

mock: ## Prism mock of api/openapi.yaml on :4010 (docker if available, else npx)
ifeq ($(HAS_DOCKER),yes)
	$(COMPOSE) --profile mock up -d --wait prism   # prism is long-running and has no dependencies: --wait is fine
else
	npx --yes @stoplight/prism-cli@5.12.0 mock -h 0.0.0.0 -p 4010 api/openapi.yaml
endif

dlq-replay: ## copy a dead-letter topic back to its topic, key, value and headers kept (NFR-MQ): make dlq-replay TOPIC=<topic>.dlq
	@test -n "$(TOPIC)" || { echo "usage: make dlq-replay TOPIC=<topic>.dlq"; exit 1; }
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/worker dlq-replay "$(TOPIC)"
else
	$(COMPOSE) run --rm --no-deps worker /app/worker dlq-replay "$(TOPIC)"
endif

es-reindex: ## rebuild the Elasticsearch claims index from PostgreSQL and move the alias to it (NFR-ES)
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/worker reindex-claims
else
	$(COMPOSE) run --rm --no-deps worker /app/worker reindex-claims
endif

seed-reviewers: ## (dev only) 6 users who may review and arbitrate in one domain, prints their logins: make seed-reviewers [DOMAIN=technology]
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/worker seed-reviewers $(DOMAIN)
else
	$(COMPOSE) run --rm --no-deps worker /app/worker seed-reviewers $(DOMAIN)
endif

# NFR-PERF (perf/README.md). k6 talks to the API server on the compose network, not through the edge: the edge
# limits one address to ratelimit.ip_per_minute (1 200/min), which no load from one machine gets past.
SCENARIOS    ?= s1_read s2_write s3_hot_vote
PROFILE      ?= full
# go run outside compose (sandbox, CI) cannot resolve `server`: the server's own address there
ifneq ($(strip $(YT_PG_DSN)),)
PERF_API     ?= http://localhost:8080
else
PERF_API     ?= http://server:8080
endif
PERF_NETWORK ?= yourtrust_default
# S1's judged cache line reads cache_requests_total from the API server's /metrics (YT_METRICS_ADDR, compose network
# only). CLAIM_PICK=uniform is the cold-cache run of CI-D-021 (2); empty: config.json's claim_pick.
PERF_METRICS ?= http://server:9102/metrics
CLAIM_PICK   ?=
K6_IMAGE     := grafana/k6:0.55.0
SIZE         ?= default
PERF_SEED    := $(COMPOSE) run --rm --no-deps -u "$$(id -u):$$(id -g)" -v "$(CURDIR)/perf:/perf" worker /app/worker seed-perf \
                -config /perf/config.json -out /perf/.data/seed.json

perf-seed: ## (dev only) users, tokens, claims and likes for the k6 scenarios into perf/.data/seed.json [SIZE=default|large] [PERF_API=...]
	mkdir -p perf/.data
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/worker seed-perf -size $(SIZE) -api $(PERF_API) -config ../perf/config.json -out ../perf/.data/seed.json
else
	$(PERF_SEED) -size $(SIZE) -api $(PERF_API)
endif

perf-clean: ## (dev only) delete the large seed set of make perf-seed SIZE=large and rebuild the search index (CI-D-018)
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/worker seed-perf -clean-large -config ../perf/config.json -out ../perf/.data/seed.json
else
	$(PERF_SEED) -clean-large
endif

perf-tokens: ## (dev only) fresh 15-minute tokens in perf/.data/seed.json (make perf does it before every scenario)
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/worker seed-perf -tokens-only -out ../perf/.data/seed.json
else
	$(PERF_SEED) -tokens-only
endif

perf: ## (docker) k6: make perf [SCENARIOS="s1_read s2_write s3_hot_vote"] [PROFILE=full|smoke] [CLAIM_PICK=uniform] (NFR-PERF, perf/README.md)
	@test -f perf/.data/seed.json || { echo "perf: no perf/.data/seed.json: run make perf-seed first (perf/README.md)"; exit 1; }
	rc=0; for s in $(SCENARIOS); do \
	  $(MAKE) --no-print-directory perf-tokens || exit 1; \
	  before=$$(COMPOSE="$(COMPOSE)" bash perf/cache_stats.sh read || true); \
	  docker run --rm --network $(PERF_NETWORK) -u "$$(id -u):$$(id -g)" -v "$(CURDIR)/perf:/perf" \
	    -e PROFILE=$(PROFILE) -e BASE_URL=$(PERF_API) -e CLAIM_PICK=$(CLAIM_PICK) -e METRICS_URL=$(PERF_METRICS) $(K6_IMAGE) run \
	    --summary-export /perf/.data/$$s-$(PROFILE).summary.json /perf/$$s.js || rc=1; \
	  after=$$(COMPOSE="$(COMPOSE)" bash perf/cache_stats.sh read || true); \
	  bash perf/cache_stats.sh report "$$s" "$$before" "$$after" || true; \
	done; exit $$rc

# Report-only scenarios S6, S7, S8 (architecture 13.3; CI-O-016; perf/README.md "Report-only scenarios"): never part
# of NFR-PERF's judgement; k6 exits 0 unless the script itself breaks. Same network, server and seed as make perf.
SEGMENTS     ?= 3
MIDDLEWARE   ?=
K6_REPORT     = docker run --rm --network $(PERF_NETWORK) -u "$$(id -u):$$(id -g)" -v "$(CURDIR)/perf:/perf" \
                -e PROFILE=$(PROFILE) -e BASE_URL=$(PERF_API) -e METRICS_URL=$(PERF_METRICS) $(K6_IMAGE) run

perf-steady: ## (docker) report only, S6: SEGMENTS × 10 min of the mixed load, fresh tokens between segments [SEGMENTS=3] [PROFILE=full|smoke]
	@test -f perf/.data/seed.json || { echo "perf-steady: no perf/.data/seed.json: run make perf-seed first (perf/README.md)"; exit 1; }
	run=$$(date +%Y%m%d-%H%M%S); for i in $$(seq 1 $(SEGMENTS)); do \
	  $(MAKE) --no-print-directory perf-tokens || exit 1; \
	  $(K6_REPORT) -e SEGMENT=$$i -e RUN_ID=$$run /perf/s6_steady.js || exit 1; \
	done

perf-fault: ## (docker) report only, S7: MIDDLEWARE=redis|elasticsearch|kafka stopped and started by you on the script's CUE lines [PROFILE=full|smoke]
	@test -n "$(MIDDLEWARE)" || { echo "perf-fault: MIDDLEWARE=redis|elasticsearch|kafka, one per run (perf/README.md)"; exit 1; }
	@test -f perf/.data/seed.json || { echo "perf-fault: no perf/.data/seed.json: run make perf-seed first (perf/README.md)"; exit 1; }
	$(MAKE) --no-print-directory perf-tokens
	before=$$(COMPOSE="$(COMPOSE)" bash perf/outbox_pending.sh read || true); \
	rc=0; $(K6_REPORT) -e "MIDDLEWARE=$(MIDDLEWARE)" /perf/s7_fault.js || rc=$$?; \
	COMPOSE="$(COMPOSE)" bash perf/outbox_pending.sh drain "$$before" 180 || true; exit $$rc

perf-spike: ## (docker) report only, S8: the mixed load, 5 times its rate within 5 s for 30 s, and back [PROFILE=full|smoke]
	@test -f perf/.data/seed.json || { echo "perf-spike: no perf/.data/seed.json: run make perf-seed first (perf/README.md)"; exit 1; }
	$(MAKE) --no-print-directory perf-tokens
	$(K6_REPORT) /perf/s8_spike.js

# Before-and-after numbers (docs/conventions.md §15, CI-O-006; perf/README.md). Development tools on your own
# namespace, YT_ENV=dev or ci only; each writes an entry into perf/.data/ for docs/perf/entries/.
perf-queries: ## (dev only) query timings: make perf-queries SCRIPTS="perf/queries/x.sql" [VARS="rows=100000"] [RUNS=20]
	@test -n "$(SCRIPTS)" || { echo "perf-queries: SCRIPTS=<path of a measurement script> (perf/README.md)"; exit 1; }
	cd server && $(GOENV) $(GO) run ./tools/perfqueries $(if $(RUNS),-runs $(RUNS)) \
	  $(foreach v,$(VARS),-var $(v)) $(if $(NAME),-name $(NAME)) $(addprefix ../,$(SCRIPTS))

perf-compare: ## (dev only) route timings of two builds: make perf-compare BASE=<commit> [ROUTES=getClaim/user,...] [QPS=100] [SECONDS=30] [RUNS=3]
	@test -n "$(BASE)" || { echo "perf-compare: BASE=<commit> (the before build; perf/README.md)"; exit 1; }
	cd server && $(GOENV) $(GO) run ./cmd/worker perf-compare -base $(BASE) $(if $(ROUTES),-routes $(ROUTES)) \
	  $(if $(QPS),-qps $(QPS)) $(if $(SECONDS),-seconds $(SECONDS)) $(if $(RUNS),-runs $(RUNS)) $(if $(NAME),-name $(NAME))

# ── monitoring (docker, owner) ────────────────────────────────────────────────────────────────────────────────────────
# Prometheus and Grafana are a compose project of their own on the network of the stack (infra/monitoring/README.md):
# `make up`, `make smoke` and CI neither start nor see them. The stack must be running.
MONITOR := $(COMPOSE) -f infra/monitoring/docker-compose.yml

monitor-up: ## (docker, owner) Prometheus on 127.0.0.1:9090, Grafana on 127.0.0.1:3000, pg_stat_statements; needs a running stack
	$(COMPOSE) exec -T postgres sh -c 'psql -X -q -v ON_ERROR_STOP=1 -U "$$POSTGRES_USER" -d postgres -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"'
	$(MONITOR) up -d --wait --wait-timeout 120
	COMPOSE="$(COMPOSE)" bash infra/monitoring/check.sh

monitor-down: ## (docker, owner) stop Prometheus and Grafana (their data is kept)
	$(MONITOR) stop

pg-stat-reset: ## (docker, owner) set the counters of pg_stat_statements to zero (before a measured run)
	$(COMPOSE) exec -T postgres sh -c 'psql -X -q -At -v ON_ERROR_STOP=1 -U "$$POSTGRES_USER" -d postgres -c "SELECT pg_stat_statements_reset()"' >/dev/null
	@echo "pg_stat_statements: counters are zero"

pg-stat-top: ## (docker, owner) the 15 statements of the application database with the most total time since the last reset
	$(COMPOSE) exec -T postgres sh -c 'psql -X -q -v ON_ERROR_STOP=1 -U "$$POSTGRES_USER" -d postgres -v db="$$POSTGRES_DB"' < infra/monitoring/pg_top.sql

# ── database ──────────────────────────────────────────────────────────────────────
# With YT_PG_DSN set (agent sandbox, CI) the Go runner is used; otherwise the compose `migrate` service.
migrate: ## apply db/migrations (up)
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/api migrate up
else
	$(COMPOSE) run --rm --build migrate /app/api migrate up
endif

migrate-down: ## roll back one migration
ifneq ($(strip $(YT_PG_DSN)),)
	cd server && $(GOENV) $(GO) run ./cmd/api migrate down
else
	$(COMPOSE) run --rm --build migrate /app/api migrate down
endif

# tools/db_test.sh needs an EMPTY database: DATABASE_URL (CI), else YT_TEST_PG_DSN (agent: your own yt_<ns>,
# migrated down first), else a throwaway database yt_dbtest inside the compose postgres container.
db-test: ## migrate up, db/tests/schema_invariants.sql, migrate down, migrate up
ifneq ($(strip $(or $(DATABASE_URL),$(YT_TEST_PG_DSN))),)
	DATABASE_URL="$(or $(DATABASE_URL),$(YT_TEST_PG_DSN))" tools/db_test.sh
else
	$(COMPOSE) exec -T postgres sh -c 'dropdb --if-exists -U "$$POSTGRES_USER" yt_dbtest && createdb -U "$$POSTGRES_USER" yt_dbtest'
	$(COMPOSE) exec -T postgres sh -c 'DATABASE_URL="postgres://$$POSTGRES_USER@/yt_dbtest" bash /yt/tools/db_test.sh'
endif

# ── contracts and code generation ─────────────────────────────────────────────────
contract-check: ## OpenAPI, events, features and enums stay consistent (tools/contract_check.py)
	$(PY) tools/contract_check.py

gen: ## sqlc + Go types (oapi-codegen) + TypeScript client types (openapi-typescript)
	$(PY) server/tools/openapi30/downgrade.py api/openapi.yaml /tmp/yt-openapi30.yaml
	cd server && $(GOENV) $(GO) run $(OAPI_CODEGEN) -config internal/platform/oapi/oapi-codegen.yaml /tmp/yt-openapi30.yaml
	cd server && $(GOENV) $(GO) run $(SQLC) generate
	cd web && npm run gen:api

gen-sqlc: ## sqlc only (agents, after every change to a query file; `make gen` also reads api/openapi.yaml)
	cd server && $(GOENV) $(GO) run $(SQLC) generate

# ── lint ──────────────────────────────────────────────────────────────────────────
lint: lint-deps ## golangci-lint, ruff+mypy, eslint+tsc, OpenAPI lint, migration pairs
	cd server && $(GOENV) $(GOLANGCI) run ./...
	$(AI_BIN)/ruff check ai-service && $(AI_BIN)/ruff format --check ai-service
	cd ai-service && .venv/bin/mypy
	for d in $(NPM_DIRS); do (cd $$d && npm run lint && npm run typecheck); done
	npx --yes @redocly/cli@1.26.1 lint --config redocly.yaml api/openapi.yaml api/ai-service.openapi.yaml
	@for up in db/migrations/*.up.sql; do test -f "$${up%.up.sql}.down.sql" || { echo "no down migration for $$up"; exit 1; }; done
	for f in infra/*.sh infra/*/*.sh; do bash -n "$$f"; done

lint-deps: ## module boundary check (AGENTS.md §3)
	cd server && $(GOENV) $(GO) run ./tools/lintdeps .

# ── tests ─────────────────────────────────────────────────────────────────────────
deps: ## install local dependencies (Python venv, npm packages)
	test -x $(AI_BIN)/python || $(PY) -m venv $(VENV_AI)
	$(AI_BIN)/pip install -q -e 'ai-service[dev]'
	for d in $(NPM_DIRS); do (cd $$d && npm ci --no-audit --no-fund); done

test: ## unit tests, all languages
	cd server && $(GOENV) $(GO) test ./...
	cd ai-service && .venv/bin/pytest
	for d in $(NPM_DIRS); do (cd $$d && npm test); done
	bash infra/ns/test_ns.sh
	bash infra/test_infra_up.sh
	$(PY) -m unittest discover -s tools -p 'test_test_fr.py'

test-int: ## integration tests (YT_TEST_* when set, Testcontainers otherwise)
	cd server && $(GOENV) $(GO) test -tags integration -p 1 -run 'Integration|FR_' ./...
	cd ai-service && .venv/bin/pytest -m integration || test $$? = 5   # 5 = no tests collected yet

screens: ## PNG of every website page and side-panel state against a fetch mock into docs/screens (needs Playwright Chromium)
	cd web && npm run screens

# reads the feature's test_pattern from docs/features.json; fails when a language with a pattern ran no test (CI-A-018)
test-fr: ## make test-fr FR=FR-BT-1 — tests named after one feature (AGENTS.md §6)
	@test -n "$(FR)" || { echo "usage: make test-fr FR=FR-BT-1"; exit 1; }
	GO="$(GO)" $(PY) tools/test_fr.py "$(FR)"
