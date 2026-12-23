// Package skeleton holds the checks for the development skeleton (NFR-SKEL, PRD 9 部署（Docker）: one
// `docker compose` command starts every service; health checks; CI green; migrations can be rolled back).
//
// The skeleton is configuration, not Go: docker-compose.yml and its override, the three Dockerfiles, .env.example,
// the Makefile, infra/smoke.sh and db/migrations. Agents cannot run Docker, so the TestNfrSkel_* tests in this
// package read those files and hold them to each other: every long-running service has a health check, every
// one-shot job has a dependent that waits for it, every depends_on condition can be met, every health check asks the
// port and route that really serve it, every variable compose reads is in .env.example, and every up migration has a
// down migration that removes what it made. The integration test runs all migrations up, down and up again in a
// throwaway schema. The running stack is proved by `make up` + `make smoke` (CI job compose-smoke).
package skeleton
