# platform/skeleton — checks for the dev skeleton (NFR-SKEL)

NFR-SKEL (PRD 9 部署（Docker）): `docker compose` starts every service with one command, health checks, CI green,
migrations can be rolled back. The skeleton is configuration (`docker-compose.yml` + override, the three Dockerfiles,
`.env.example`, `Makefile`, `infra/smoke.sh`, `db/migrations`). This package has no runtime code: its tests read those
files without Docker and hold them to each other.

| Rule | Checked by |
|---|---|
| Every long-running service has a health check (compose or Dockerfile `HEALTHCHECK`); every one-shot job (`restart: "no"`) is waited for with `service_completed_successfully`, so `make up` (`up --wait`) waits for it. MinIO is the one exception (CI-037), covered by the `minio-ready` job; `infra/smoke.sh` `NO_HEALTHCHECK` lists exactly the exceptions | `TestNfrSkel_EveryServiceIsHealthCheckedOrAJob` |
| Every `depends_on` target exists, is in the same `make up`, and its condition can be met (`service_healthy` needs a health check, `service_completed_successfully` a job, `service_started` only where nothing stronger exists); no cycle | `TestNfrSkel_DependsOnConditionsCanBeMet` |
| Start order: server and worker after migrate, Redis, Kafka topics and the MinIO bucket; nginx after server and web; not after Elasticsearch (E36 fallback) | `TestNfrSkel_AppServicesWaitForTheirMiddleware` |
| Each health check probes the port and route that really serve it (`YT_HTTP_ADDR`, `/readyz`, `/healthz`, uvicorn `--port`, static and gateway `listen`) | `TestNfrSkel_HealthChecksHitServedEndpoints` |
| `cp .env.example .env && make up` is enough: every `${VAR}` compose reads is in `.env.example`, and its compose, secret and ai-service variables reach compose | `TestNfrSkel_EnvExampleCoversCompose` |
| Every `COPY` source of the built images exists and is not dropped by `.dockerignore`; `.env` and `agent.env` stay out of the build context | `TestNfrSkel_BuildContextsAndCopySources` |
| Ports published on `YT_BIND` = `HOST_PORTS` of the sandbox firewall | `TestNfrSkel_HostPortsMatchFirewall` |
| Every `make` target of AGENTS.md §5 exists; `make up` waits for health | `TestNfrSkel_MakeTargetsOfAgentsMd` |
| Migrations `0001..` without gaps, each with a non-empty down that drops what its up creates; table count = `db/schema-overview.md` = `smoke.sh` = `db_test.sh` | `TestNfrSkel_MigrationsArePairedAndReversible` |
| Every migration really runs up, then each one down / up / down from the newest, leaving nothing; then up again (44 tables, 85 parameters). Runs in a throwaway schema inside one transaction that is rolled back; downs never see `public`, and a fingerprint of `public` must not change | `TestNfrSkel_MigrationsRoundTrip_Integration` (`-tags integration`) |
| CI rolls back every migration, runs `make db-test`, `make up` + `make smoke` (compose-smoke) and the integration tests | `TestNfrSkel_CIRunsTheSkeleton` |

Run: `cd server && go test -tags integration -run TestNfrSkel ./internal/platform/skeleton/` (`make test-fr FR=NFR-SKEL`
does not match the `TestNfrSkel` naming yet, CI-A-007).

Only a running stack proves the rest: images build, containers become healthy within 180 s, 44 tables, Kafka topics and
round trip, MinIO bucket, Elasticsearch with IK, the gateway's 429. That is `make up` + `make smoke`, run by the CI job
`compose-smoke` and by the owner on the host.

When you add a service: give it a health check (or make it a job someone waits for), add its variables to
`.env.example`, and run these tests.
