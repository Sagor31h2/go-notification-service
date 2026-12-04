# Implementation Roadmap

Status: DRAFT. Phases are ordered by dependency. Each ends with a demonstrable, tested increment. Estimates are deliberately left out because team size and provider choices are unknown **[A]**.

Common acceptance for every phase: `go vet`, linter, and tests pass in CI. New config and secrets are documented. New metrics and logs follow the redaction rule.

## Phase 1: Architecture and project foundation

- **Objectives:** Runnable skeleton, CI, local environment.
- **Tasks:** Go module and `cmd/` layout; `internal/config`, `observability` (slog, Prometheus, OTel), `persistence` (pgx pool, migration runner); Docker Compose with Postgres, Redis, and a dev RabbitMQ; health endpoints; `api/openapi.yaml` from the API spec; sqlc setup; CI pipeline.
- **Dependencies:** Approved architecture. Confirm O-4 (Postgres) and RabbitMQ access **[A]**.
- **Acceptance:** `docker compose up` starts all five binaries with healthy checks; graceful shutdown works; empty migration applies and rolls forward in CI.
- **Tests:** Startup and shutdown smoke tests; config validation tests.
- **Risks:** Over-building the skeleton. Keep to what later phases use.

## Phase 2: Tenant and application authentication

- **Objectives:** Authenticated, tenant-scoped API access.
- **Tasks:** Tables `tenants`, `applications`, `application_credentials`; credential generation, hashing, rotation; auth middleware producing `TenantScope`; per-credential, per-application and per-tenant rate limiting and daily quotas (Redis); audit log; admin CLI to create tenant, application, credential and broker user.
- **Dependencies:** Phase 1.
- **Acceptance:** Requests without or with a bad credential get 401; revoked credential fails within 1 minute; every repository method requires `TenantScope`.
- **Tests:** Unit tests for hashing and scopes; two-tenant isolation tests for each repository; timing-safe comparison test.
- **Risks:** Isolation gaps (R3). Decide O-3 (RLS) here.

## Phase 3: RabbitMQ and event contracts

- **Objectives:** Topology and contracts in code.
- **Tasks:** Topology declaration (idempotent) for the vhost, including the sharded dispatch queues, the bounded per-application queues and `dead.exhausted.*`; envelope types and JSON validation; publisher with confirms; consumer framework (manual ack, prefetch, panic recovery, DLX); broker users and permissions for the test application; contract tests from `event-contracts.md`.
- **Dependencies:** Phase 1; broker access **[A]**.
- **Acceptance:** Publish and consume a test event on every exchange; invalid messages reach the DLQ with reason headers; wrong `user_id` or `tenantId` is rejected.
- **Tests:** Integration tests against a real RabbitMQ container; broker restart test.
- **Risks:** Unknown conventions on the shared broker. Inspect before creating anything.

## Phase 4: PostgreSQL persistence and inbox/outbox

- **Objectives:** Durable acceptance path shared by HTTP and RabbitMQ.
- **Tasks:** Migrations for notifications, deliveries, attempts, outbox, inbox; `notification/service.Accept()`; `POST /v1/notifications` and `GET` endpoints; consumer using the same service; outbox relay in the scheduler (`SKIP LOCKED`, confirms, `LISTEN/NOTIFY` wake-up); idempotency handling with request hash; consumer-side rate limit and quota (ADR-018); producer-supplied `notificationId` and cancel tombstone; scheduled notifications enqueued by the scheduler through `plan_enqueued_at`.
- **Dependencies:** Phases 2 and 3.
- **Acceptance:** 202 only after commit; duplicate `eventId` or idempotency key does not create a second notification; killing the relay mid-publish loses nothing; over-limit broker submits are stored `Failed` with `rate_limited`; a cancel that arrives before its submit is absorbed.
- **Tests:** Concurrency test with 100 parallel identical submissions; crash-between-commit-and-publish test; HTTP and broker produce identical stored rows; over-limit submit test; cancel-before-submit race test.
- **Risks:** Outbox growth and relay lag; monitor unpublished count.

## Phase 5: Dispatcher and email delivery

- **Objectives:** First end-to-end delivery.
- **Tasks:** Dispatcher with sharded routing keys (channels, preferences stub); template storage and CRUD with versioning and validation (pulled forward from Phase 13); provider configs managed by the admin CLI with encrypted secrets and `key_version` (no HTTP management at launch); provider webhook endpoint with signature check (email receipts); processing lease; delivery state machine with conditional transitions and parent recompute; provider interface and error classification; SMTP adapter plus one API provider **[A]**; email worker pool; attempts recording; delivery events.
- **Dependencies:** Phase 4; email provider choice (O-2).
- **Acceptance:** A submitted email notification reaches `Accepted`/`Delivered` against a provider sandbox; events appear on `notification.events`; parent state matches the rule table.
- **Tests:** State machine table tests; worker redelivery test (same message twice sends once); provider stub for timeouts and permanent errors.
- **Risks:** Template ownership (O-1) is needed here; default to platform rendering with `html/template`.

## Phase 6: SMS delivery

- **Objectives:** Second channel proves the abstraction.
- **Tasks:** SMS provider interface and one gateway **[A]**; provider rate limiter; OTP path on `high` queue; SMS receipts through the Phase 5 webhook endpoint; preference storage and evaluation (pulled forward from Phase 13: category rules and the `high` override).
- **Dependencies:** Phase 5; SMS provider choice.
- **Acceptance:** OTP SMS meets the `high` latency target in a test; receipts update state; OTP content never appears in logs.
- **Tests:** Rate limiter tests; webhook signature and replay tests; log redaction test.
- **Risks:** Provider throttling; carrier delivery variance.

## Phase 7: Retry, idempotency and DLQ

- **Objectives:** Bounded, observable failure handling.
- **Tasks:** `Retrying` with `next_attempt_at` and jitter; scheduler claim of due retries (move to `Pending` and write the outbox row in one transaction, so two instances are safe); processing-lease reclaim; manual retry with `round_attempts`; `dead.exhausted.*` copy; circuit breaker and per-provider concurrency caps; `DeadLettered` handling; retry and cancel endpoints; DLQ inspection and replay tooling.
- **Dependencies:** Phases 5 and 6.
- **Acceptance:** Transient errors follow 5s, 30s, 2m, 10m then `DeadLettered`; permanent errors never retry; two schedulers never double-publish a due retry.
- **Tests:** Fake clock tests for delays; chaos test (provider down, then up); circuit breaker state tests.
- **Risks:** Retry storms after provider recovery; jitter and concurrency caps address this.

## Phase 8: .NET integration

- **Objectives:** First real application on the platform.
- **Tasks:** `NotificationPlatform.Client` (HTTP, publisher, contracts, correlation, idempotency, outbox helper); adapter behind the existing notification interface; pilot application onboarded; comparison of old and new delivery counts.
- **Dependencies:** Phases 4 to 7. Templates and provider configs (Phase 5) and preferences (Phase 6) are in place by then.
- **Acceptance:** Pilot app sends email and SMS through the platform; correlation ID visible end to end; rollback by flag works.
- **Tests:** Client library unit and integration tests; contract tests shared with the Go repo.
- **Risks:** R1 (lost publish on app crash). Ship the outbox helper or document the gap.

## Phase 9: Observability and load testing

- **Objectives:** Evidence for NFRs.
- **Tasks:** Full metric set from the brief; dashboards and alerts (queue age, DLQ depth, error rate, relay lag); OTel traces across API, broker, workers; load test harness with provider stubs for L1 to L5 (L8 needs fair-share and runs in Phase 14); a Postgres restore drill once O-7 is answered.
- **Dependencies:** Phases 5 to 8.
- **Acceptance:** Each load scenario has recorded results against its pass criteria; alerts fire in a forced-failure drill.
- **Tests:** The load tests themselves; trace continuity check from .NET to provider call.
- **Risks:** Test environment differs from production; record the differences.

## Phase 10: Go WebSocket gateway

- **Objectives:** Realtime owned by Go.
- **Tasks:** Gateway, hub, connection limits and origin checks; token minting (HS256, `kid`) and single-use verification; Redis sorted-set registry and presence (per application) with subscribe frames; protocol v1 including `latestSeq` and the `replay.done` cursor; `inapp_notifications` and `user_sequences` per (tenant, application, user); ack, read, replay (WebSocket only); maximum session age; routing across instances; graceful shutdown; realtime metrics.
- **Dependencies:** Phases 4 and 7; Redis; O-6 decision.
- **Acceptance:** All protocol examples pass as tests; two instances route correctly; forced disconnect replays with no loss; load tests L6 and L7 meet criteria.
- **Tests:** Protocol conformance suite; multi-instance integration test; slow-client and reconnect-storm tests.
- **Risks:** Connection scale assumptions **[A]**; ordering edge cases (R8); Redis outage degrades live push only, so test it.

## Phase 11: Frontend realtime migration

- **Objectives:** Move clients off SignalR safely.
- **Tasks:** Frontend adapter and WebSocket client with reconnect and replay; backend token endpoint; `import-inapp` history migration; routing flag in .NET (per tenant plus user percentage, never per client version); shadow, pilot, gradual rollout, cutover; SignalR removal.
- **Dependencies:** Phase 10; inspection of current SignalR usage **[A]**.
- **Acceptance:** Each stage meets its exit criteria from `realtime-specification.md` section 10; no duplicates during switch; SignalR deleted at the end.
- **Tests:** End-to-end browser tests; flag flip under load; rollback drill.
- **Risks:** R2 duplicates; client version spread. Mitigated by one-transport-per-user routing and by upgrading clients before their tenant's stage.

## Phase 12: Push notifications

- **Objectives:** Mobile push delivery.
- **Tasks:** FCM and APNs adapters; device endpoints and token registration (pulled forward from Phase 13); one delivery per device token (ADR-016); invalid-token cleanup from provider responses; push worker pool; token encryption.
- **Dependencies:** Phase 5 framework; push credentials **[A]**. Device endpoints are built here, not in Phase 13.
- **Acceptance:** Push reaches test devices; unregistered tokens are invalidated automatically; tokens never logged in full.
- **Tests:** Adapter tests with provider stubs; invalid token path; encryption round-trip.
- **Risks:** APNs and FCM auth setup; payload size limits.

## Phase 13: Templates, preferences and device management

- **Objectives:** Complete self-service features.
- **Tasks:** Preference management API and quiet hours; template management hardening (activation, locale fallback, injection tests); provider config key rotation tooling (re-encrypt job). Template CRUD, category rules and device endpoints were pulled forward to Phases 5, 6 and 12.
- **Dependencies:** Phases 5 and 10.
- **Acceptance:** Template activation switches versions atomically; disabled preferences suppress non-critical sends; secrets rotation works without downtime.
- **Tests:** Preference matrix tests; template render and escaping tests (HTML injection); key rotation test.
- **Risks:** Template injection; mitigated by `html/template` autoescaping and sandboxed variables.

## Phase 14: Bulk and scheduled notifications

- **Objectives:** Marketing-scale and delayed sends.
- **Tasks:** Bulk endpoint; groups API and broadcast as child notifications with limits (ADR-015); scheduled sends through the `plan_enqueued_at` claim; expiry handling; shard monitoring and per-tenant shard pinning (ADR-012); usage reporting (quotas are enforced since Phases 2 and 4).
- **Dependencies:** Phases 7 and 9.
- **Acceptance:** Scheduled notification fires within 5 s of its time; `high` target holds under saturated `bulk` (L3); one large tenant does not slow others (L8).
- **Tests:** Fake clock scheduler tests; quota boundary tests; load tests L3 and L8.
- **Risks:** Scheduler load from many due rows; batch with indexes and `SKIP LOCKED`.
