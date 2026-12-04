# Notification Platform: Architecture

Status: DRAFT for approval. Nothing here is implemented.

## 1. Facts and assumptions

**Confirmed (from the brief):** Go, modular monolith, existing RabbitMQ, PostgreSQL, Redis, Docker Compose, HTTP + RabbitMQ ingestion, multi-tenant and multi-application, about 100,000 notifications/day, WebSocket realtime owned by Go, OpenAPI, OpenTelemetry + Prometheus.

**Not verified (no repository was inspected):**
- Existing RabbitMQ conventions, vhosts, users, and version.
- PostgreSQL version and whether the platform gets a dedicated instance.
- .NET notification implementation and its auth model.
- Frontend SignalR integration (hubs, groups, client versions).
- Chosen email, SMS, and push providers.
- Whether templates are rendered by the platform or by callers.

Each unverified item is marked **[A]** wherever the design depends on it.

## 2. Capacity reality check

100,000/day is about 1.2 msg/s on average. A 10x burst is about 12 msg/s. Fan-out to several channels per notification multiplies this by 2 to 3. This load is small for Go, RabbitMQ, and Postgres. The design risks are correctness, tenant isolation, and operational complexity, not throughput. Therefore:

- No partitioning at launch.
- No per-channel containers at launch (see section 5).
- Provider rate limits, not our code, set the real ceiling for email and SMS.

## 3. Components

One Go module, one repository, several binaries sharing `internal/` packages.

| Binary | Responsibility |
|---|---|
| `api` | HTTP API, app authentication, validation, durable acceptance, template/preference/device CRUD, status queries, realtime token minting |
| `consumer` | Reads `notification.ingress`, validates the envelope, checks publisher identity, deduplicates, persists, hands off to the same service the API calls |
| `worker` | Dispatcher plus email, SMS, push delivery pools. Pools enabled by flag (`WORKER_CHANNELS=email,sms,push`) |
| `scheduler` | Outbox relay, scheduled notifications, retry scheduling, expiry, retention jobs |
| `realtime` | WebSocket gateway, connection registry, presence, cross-instance routing, replay |

Rule: `api` and `consumer` call the same `notification/service.Accept()` function. There is no second ingestion path.

## 4. Data flow

### 4.1 Acceptance (HTTP or RabbitMQ)

1. Authenticate: HTTP uses application credentials. RabbitMQ uses the per-application broker user. Tenant and application identity come only from credentials.
2. Validate payload, size limits, and idempotency key. Apply the per-credential, per-application and per-tenant rate limits and daily quotas. HTTP over the limit gets 429. The consumer applies the same checks: an over-limit submit is acked, stored as `Failed` (`rate_limited` or `quota_exceeded`) and reported with a `notification.failed` event (ADR-018).
3. One Postgres transaction: insert `notifications` (broker submits carry their own `notificationId`), insert an `inbox_messages` row (RabbitMQ; HTTP relies on the unique idempotency key and `request_hash`), and insert two `outbox_messages` rows: the `notification.accepted` event and `dispatch.plan`. For a scheduled notification the `dispatch.plan` row is skipped. The scheduler writes it when `scheduled_at` is due and sets `plan_enqueued_at` in the same transaction.
4. HTTP returns 202 after commit. The consumer acks the broker message after commit.
5. The scheduler's outbox relay publishes to `notification.dispatch` and `notification.events` and marks each outbox row sent. It wakes on `LISTEN/NOTIFY` with a 1-second poll as a fallback, so the relay hops add little latency to the `high` path (R9).

### 4.2 Dispatch and delivery

1. The dispatcher consumes `notification.dispatch`, resolves template, preferences, and channels, and creates one `notification_deliveries` row per channel in a transaction. Each delivery goes to the outbox for `notification.dispatch` with routing key `dispatch.{channel}.{priority}.{shard}`. `shard` is `hash(tenant_id) mod N` for `normal` and `bulk` (N=4 by default, overridable per tenant) and `0` for `high` and for realtime (ADR-012). Push creates one delivery per active device token (ADR-016). A notification whose channels are all suppressed by preferences ends `Cancelled` (`suppressed_by_preferences`). A missing template ends `Failed` (`template_not_found`).
2. A channel worker consumes its queue, loads the delivery, and moves it to `Processing` with a conditional update (`WHERE state IN (...)`) so a redelivered message cannot double-send. A `Processing` row older than the lease (`locked_at`) can be reclaimed, so a crashed worker does not strand a delivery.
3. The worker calls the provider with a timeout, writes a `notification_attempts` row, and sets the delivery to `Accepted`, `Failed`, or `Retrying`.
4. Provider receipts (webhooks or polling) move `Accepted` to `Delivered` or `Failed`.
5. State changes publish `notification.events` through the outbox. Callers subscribe to their own events.

### 4.3 Retry

Retry timing lives in Postgres, not in RabbitMQ delay queues. On a transient failure the worker sets `state=Retrying` and `next_attempt_at` (5s, 30s, 2m, 10m with jitter). The scheduler claims due rows in one transaction: it moves them to `Pending`, clears `next_attempt_at` and writes the outbox row, so a due retry is published once even with two schedulers. After the fourth retry the delivery becomes `DeadLettered` in Postgres, and an outbox row publishes a copy (delivery ID only) to `notification.dlx` with key `dead.exhausted.{channel}`. A permanent error becomes `Failed` with no retry. See ADR-004 and ADR-013.

### 4.4 Realtime

1. The business backend calls `POST /v1/realtime/tokens` with application credentials and a user ID. It receives an HMAC-signed token valid for 60 seconds, scoped to tenant, application, and user (ADR-017).
2. The browser opens `wss://.../v1/realtime` and authenticates with that token in its first `auth` frame, never in the URL. The token is single-use. The connection closes after a maximum session age (1 hour), so the client must fetch a fresh token.
3. The gateway registers the connection in a Redis sorted set per tenant, application and user (member = connection, instance and device; score = last heartbeat).
4. The `realtime` binary consumes `dispatch.realtime.*`, persists the in-app notification row (sequence per tenant, application and user), then routes it. It sends directly to local connections or publishes to Redis channel `rt:inst:{instance}` for the instance holding the user's connections.
5. The client acks by notification ID. The gateway records `Acknowledged`. Reads are a separate client action.
6. On reconnect the client sends its last seen sequence. The gateway replays missed rows from Postgres.

Redis Pub/Sub is a routing hint only. If the target instance is gone, nothing is lost: the row exists and replay delivers it.

## 5. Deployment (Docker Compose)

Launch set: `notification-api`, `notification-consumer`, `notification-worker`, `notification-scheduler`, `notification-realtime`, plus Redis and Postgres if not reused.

- Split a channel into its own container only when metrics justify it (a slow SMS provider starving email, for example). The flag-based design makes this a config change.
- Realtime stays separate from day one: long-lived connections, different deploy cadence, different scaling signal (connections, not queue depth).
- Each container: health checks on `/v1/health/live` and `/v1/health/ready`, graceful shutdown (stop consuming, finish in-flight work, close sockets with a reconnect hint), CPU and memory limits, secrets from files or Docker secrets, never baked into images.

## 6. RabbitMQ (summary; full topology goes in event-contracts.md)

- Dedicated vhost `/notifications` **[A]**, own users and permissions.
- Exchanges: `notification.ingress`, `notification.dispatch`, `notification.events`, `notification.realtime`, `notification.dlx`.
- Queues by channel, priority and shard: `dispatch.{email|sms|push}.{high|normal|bulk}.{shard}`. `high` has one shard. `normal` and `bulk` have N=4. `dispatch.realtime.{priority}` is not sharded. That is 27 + 3 = 30 dispatch queues, each with its own consumers and prefetch. Tenants are hashed into shards, so there is no queue per tenant. A large tenant can be pinned to its own shard with `tenants.shard`. Sharding limits the damage of a noisy tenant to its shard-mates (ADR-012).
- Quorum queues, persistent messages, publisher confirms, manual acks.
- Priority is separate queues, not `x-max-priority` (ADR-005).
- Each application gets its own broker user. RabbitMQ enforces that the message `user_id` matches the connection user. The consumer maps that user to tenant and application and rejects any envelope whose `tenantId` or `applicationId` disagrees (ADR-003).

## 7. Multi-tenancy

- `tenant_id` on every tenant-owned table, first column of composite indexes.
- Repository methods take a `TenantScope` value derived from authentication. No method accepts a bare tenant ID from request bodies.
- Evaluate Postgres row-level security as defense in depth (open question O-3).
- Provider configs, templates, preferences, quotas, and rate limits are tenant- or application-scoped.
- Redis keys are prefixed with tenant ID.
- `userId` is unique per tenant (ADR-014). Realtime state (sequence, presence, in-app rows) is still scoped per application, so one application never sees another's messages or presence.

## 8. Reliability contract

- At-least-once processing with idempotent handlers. Exactly-once external delivery is not claimed.
- Inbox unique key `(application_id, event_id)`. Idempotency key unique `(application_id, idempotency_key)`.
- Outbox for every internal event publish (presence events are the exception: best effort, published directly).
- Exhausted deliveries are `DeadLettered` in Postgres and copied to `notification.dlx` (ADR-013). Broker-path rate limits and quotas are enforced in the consumer (ADR-018).
- Provider failures: per-provider timeouts, concurrency limits, circuit breaker. Fallback to a second provider only where configured and only for transient failures.
- Errors are classified transient or permanent at the provider adapter boundary.

## 9. Observability

`slog` JSON logs, OpenTelemetry traces, Prometheus metrics. `correlation_id` travels in the HTTP header, the RabbitMQ envelope, the logs, and the provider call metadata where supported. Redaction rule: never log OTPs, tokens, full device tokens, or message bodies.

## 10. Risks

| # | Risk | Mitigation |
|---|---|---|
| R1 | A .NET app commits business data and fails before publishing | Outbox helper in `NotificationPlatform.Client` |
| R2 | Duplicate notifications during SignalR migration | One active transport per user, controlled by a flag per tenant or client version |
| R3 | Tenant leakage through a missed `WHERE tenant_id` | `TenantScope` type, repository tests, possibly RLS |
| R4 | Provider outage backs up queues | Circuit breaker, bounded retries, per-priority isolation, queue depth alerts |
| R5 | Scheduler is a single point of retry | Run two instances with `SELECT ... FOR UPDATE SKIP LOCKED` |
| R6 | Shared RabbitMQ affected by other workloads | Dedicated vhost, memory and disk alarms monitored, quorum queue limits |
| R7 | WebSocket connection storms after a deploy | Jittered client reconnect, per-IP and per-tenant connection limits |
| R8 | Realtime ordering across devices | Per-user sequence numbers and replay by cursor. `latestSeq` in `pong` exposes a lost last message |
| R9 | Two relay hops (accept, then dispatch) add poll latency to `high` | Relay wakes on `LISTEN/NOTIFY`, 1 s poll fallback. Validate against the 5 s target in L3 |
| R10 | A revoked user stays connected because the Redis `revoke` message was missed | Maximum session age of 1 hour bounds the exposure |
| R11 | A noisy tenant slows its shard-mates | Pin it to its own shard, quotas, queue age alerts per shard |

## 11. Open questions

- O-1: Platform-rendered or caller-rendered templates **[A]**.
- O-2: Provider list per channel **[A]**.
- O-3: Row-level security: yes or no.
- O-4: Postgres instance and version **[A]**.
- O-5: Retention periods per table (proposed defaults in database-schema.md).
- O-6: Realtime token minting by the business backend (assumed yes).
- O-7: High availability and recovery **[A]**: Postgres HA and backup schedule, RPO/RTO, and RabbitMQ cluster size (quorum queues only replicate on a multi-node cluster). Requirements until answered: point-in-time-recovery backups, a tested restore, and a 3-node RabbitMQ cluster.
