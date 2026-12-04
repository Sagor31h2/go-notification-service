# Phase 1: Project foundation

## Problem
The repo has a Go module and five empty `cmd/*` stubs. Nothing loads config, logs, talks to Postgres, exposes health or metrics, runs locally in Docker, or is checked in CI.

## Solution
All five binaries start from one shared bootstrap with validated env config, JSON logs, Prometheus metrics, an OTel tracer, a Postgres pool and `/v1/health/*`. `docker compose up` brings up the whole stack. CI vets, lints, tests, builds, and applies migrations. No business tables, exchanges or queues yet.

## Files and approach
- `go.mod`: add `go-chi/chi/v5`, `jackc/pgx/v5`, `pressly/goose/v3`, `caarlos0/env/v11`, `prometheus/client_golang`, `go.opentelemetry.io/otel` (+ sdk, otlptracegrpc). Pin versions at build.
- `internal/config/config.go`: `Common{Env, LogLevel, OpsAddr, DatabaseURL}` and `API{HTTPAddr}`, `Load(&cfg) error`. Fails fast and names the bad var. `_FILE` variants read Docker secrets.
- `internal/observability/`: `NewLogger(cfg) *slog.Logger` (JSON) and `Redact` for keys like `token`, `otp`, `device_token`; `NewRegistry()` (go + process collectors); `InitTracing(ctx, cfg) (shutdown, error)`, a no-op unless `OTEL_EXPORTER_OTLP_ENDPOINT` is set; `OpsServer{Checks}` serving `/v1/health/live`, `/v1/health/ready` (503 and the failing check name when a check fails) and `/metrics`; exported `HealthHandlers` for reuse.
- `internal/persistence/`: `NewPool(ctx, dsn)`, `Migrate(ctx, dsn)` (goose, embedded), `query/ping.sql` and generated `db/` (sqlc, committed).
- `migrations/embed.go` and `migrations/00001_baseline.sql` (no-op `SELECT 1;`).
- `internal/app/run.go`: `Run(name, setup)` does load config, logger, tracing, pool, ops server, signal context, graceful shutdown (stop, drain, close, exit 0). Used by all five `main.go`, so the bootstrap is not copied five times.
- `cmd/api/main.go`: also `migrate` subcommand, and a chi router at `HTTP_ADDR` mounting `HealthHandlers`. The other four `main.go` only call `app.Run`.
- `api/openapi.yaml`: OpenAPI 3.1 with the two health paths, the problem+json error schema, and the bearer scheme (unused until Phase 2).
- `sqlc.yaml`, `.golangci.yml`, `.gitignore` (bins, `.env`, `deployments/docker/secrets/`).
- `Dockerfile`: multi-stage, `ARG CMD`, alpine runtime (has `wget` for healthchecks), non-root.
- `deployments/docker/docker-compose.yml`: postgres 16, redis 7, rabbitmq 3 management (definitions file creates vhost `/notifications` and the user), one-shot `migrate` (`api migrate`), then api, consumer, worker, scheduler, realtime. Healthchecks, CPU and memory limits, secrets via `*_FILE`. Plus `.env.example` and `secrets/*.example`.
- `.github/workflows/ci.yml`: Postgres service container, `go vet`, `golangci-lint`, `go test ./...`, `go build ./...`, `sqlc diff`, migration apply.

## Reuse
Nothing exists in the repo. Stdlib only for logging, HTTP, signals (`log/slog`, `net/http`, `os/signal`).

## Test plan
- **Seam:** HTTP handlers of the ops server through `httptest`, plus `config.Load` driven by `t.Setenv`. No prior-art test exists (fresh repo), so use plain stdlib table tests.
- `config.Load`: missing `DATABASE_URL` returns an error naming it; `DATABASE_URL_FILE` is read; defaults apply.
- Ops server: `/live` is 200 always; `/ready` is 200 when all checks pass and 503 naming only the failing check; `/metrics` returns Prometheus text including `go_goroutines`.
- Logger: `Redact` masks `token` and `otp` values. Nothing sensitive reaches a log line.
- Shutdown: the ops server `Run` returns after context cancel, with no leaked goroutine.
- Migrations (gated by `TEST_DATABASE_URL`): `Migrate` applied twice is idempotent.
- Acceptance, by hand: `docker compose -f deployments/docker/docker-compose.yml up` gives all services healthy; `docker compose stop` exits each binary with code 0.
- Command: `go vet ./... && go test ./... && go build ./...`

## Risks
- `docker compose` is not installed on this machine, so the Compose stack cannot be verified here. Install the plugin or verify on your machine.
- `sqlc` and `golangci-lint` are not installed locally. CI runs them, and locally use `go run <module>@<pinned version>`.
- `golang:1.27` base image tag is assumed to exist for Go 1.27.1.
- Skeleton over-building (roadmap risk): keep to what Phases 2 to 5 use.

## Out of scope
Auth and tenant tables (Phase 2). RabbitMQ client, topology, consumers (Phase 3). Redis client and checks (Phase 10). Any real tables or queries (Phase 4). HTTP endpoints beyond health. A Compose smoke test in CI. A Makefile. README changes. A tracing collector. Kubernetes.

## Assumptions
- Readiness checks only Postgres in Phase 1. RabbitMQ and Redis checks arrive with their phases, which diverges from the "ready needs RabbitMQ" line in `api-specification.md` until then.
- Every binary serves health and metrics on `OPS_ADDR` (default `:9090`). `api` also serves health on `HTTP_ADDR` (default `:8080`).
- `sqlc` keeps one trivial `Ping` query so the wiring is proven. Generated code is committed.
- Baseline migration is a no-op. Dev RabbitMQ credentials live only in `.env.example`.
- Approving this spec approves adding the dependency list above.
