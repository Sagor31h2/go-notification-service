# Technical Specification

Status: DRAFT. Builds on `architecture.md` and `architecture-decisions.md`. Items marked **[A]** are unverified assumptions.

## 1. Functional requirements

| ID | Requirement |
|---|---|
| FR-1 | Accept notification requests over HTTP (`POST /v1/notifications`, `/bulk`) and RabbitMQ (`notification.ingress`) through one shared service. |
| FR-2 | Return HTTP 202 only after the notification, its idempotency record, and its outbox row are committed. |
| FR-3 | Deliver through email, SMS, push, and realtime (in-app). Channels are independent and replaceable behind a provider interface. |
| FR-4 | Resolve templates (key, channel, locale, version) and apply user preferences before creating deliveries. |
| FR-5 | Three priorities: `high`, `normal`, `bulk`, with isolated queues and consumers. |
| FR-6 | Scheduled and delayed notifications, expiry, cancel, and manual retry. |
| FR-7 | Track notification state, delivery state, every attempt, and the provider response. |
| FR-8 | Publish delivery events (`notification.events`) for callers to consume. |
| FR-9 | Multi-tenant, multi-application: credentials, templates, preferences, provider configs, quotas, and rate limits are scoped. |
| FR-10 | Realtime: WebSocket gateway, scoped short-lived tokens, multi-device, presence, ack, read state, replay, group and tenant broadcast. |
| FR-11 | Device registration and invalid-token cleanup for push. |
| FR-12 | Usage tracking per tenant and application. Audit log for administrative actions. |
| FR-13 | OpenAPI document at `api/openapi.yaml` is the source of truth for the HTTP contract. |
| FR-14 | Broadcast to a group or an explicit user list (max 10,000) as one child notification per user, over `realtime` and `push`. |
| FR-15 | Fair sharing: tenants are hashed into queue shards, with an optional pin, so one tenant cannot delay all others. |

## 2. Non-functional requirements

| ID | Requirement | Validation |
|---|---|---|
| NFR-1 | HTTP acceptance latency p95 < 200 ms at the 1x and 5x load profiles. | Load test L1, L2 |
| NFR-2 | 99.9% monthly API availability. | Uptime metric on `/v1/health/ready` |
| NFR-3 | No acknowledged work lost on graceful shutdown or broker restart. | Tests L5, S-6 |
| NFR-4 | At-least-once processing with idempotent handlers. No exactly-once claim for external providers. | Duplicate-injection tests |
| NFR-5 | Bulk load must not delay `high` delivery beyond the target in section 6. | Test L3 |
| NFR-6 | Each binary scales independently and holds no local state needed after restart. | Restart tests |
| NFR-7 | All timestamps UTC. External IDs are UUIDs. | Schema review |

## 3. Capacity assumptions

- 100,000 notifications/day average is about 1.2/s. Assume a peak hour of 10% of daily volume, about 2.8/s, and design the test profiles on that.
- Average 1.5 deliveries per notification **[A]**, so about 4 deliveries/s at peak hour and 40/s at a 10x burst.
- Realtime: concurrent connections are unknown **[A]**. Start with a target of 5,000 concurrent connections and 3 devices per active user, and confirm with the current SignalR connection counts.
- Provider limits (emails/s, SMS/s) are unknown **[A]** and usually set the real ceiling.

These are assumptions, not measurements. No benchmark results are claimed.

## 4. Security

- **Application auth:** `Authorization: Bearer <key_id>.<secret>`. The secret is 32 random bytes. Only a hash is stored (SHA-256 is acceptable for high-entropy secrets; use a server-side pepper). Multiple active credentials per application support rotation. Tenant and application come from the credential.
- **Realtime tokens:** minted by the business backend through `POST /v1/realtime/tokens`. Signed HS256 with a key from a Docker secret (`kid` header for rotation, ADR-017), 60-second lifetime, single-use (`jti` stored in Redis), scoped to tenant, application, user, and optionally device. Browsers never see application credentials.
- **Tenant isolation:** `TenantScope` in every repository call, `tenant_id` in every composite index, Redis key prefixes, tests that run each query as two tenants. Postgres RLS is open question O-3.
- **Transport:** TLS for HTTP, WebSocket (`wss`), RabbitMQ (`amqps`), Postgres, and Redis where the network is not private.
- **Secrets at rest:** provider credentials encrypted with AES-256-GCM. The master key is a Docker secret. `key_version` names the key. Old keys stay readable during a rotation window, new writes use the newest key, and a background job re-encrypts old rows (ADR-017).
- **Input limits:** body size cap (default 256 KiB, 1 MiB for bulk), maximum recipients per bulk call (1,000), maximum template variables size, validator tags on every request type.
- **Rate limiting:** token buckets in Redis per credential, per application and per tenant, plus daily quotas per application (`applications.daily_quota`) and per tenant. Quotas are enforced from Redis counters and reconciled from `usage_counters`, so they are soft by a small margin. The HTTP API and the broker consumer apply the same checks (ADR-018).
- **WebSocket:** origin allow-list per application, maximum connections per user (default 10), per tenant, and per IP, message size cap (16 KiB), auth timeout 5 seconds, per-connection message rate limit, maximum session age of 1 hour (this also bounds how long a revoked user can stay connected).
- **Message authorization:** a connection can only receive rows matching its token's tenant, application, and user. Presence subscriptions are checked server-side.
- **Logging:** never log OTPs, tokens, full device tokens, or notification bodies. Log IDs and states. A redaction helper wraps every log call that handles payloads.
- **Retention and deletion:** see `database-schema.md` section 4. A per-user deletion job removes in-app rows (`inapp_notifications`), devices, preferences and group memberships, and clears recipient data, `variables`, `client_payload` and `recipient_user_id` on that user's notifications. `sensitive` notifications are scrubbed shortly after they become final.
- **References:** OWASP API Security Top 10 (object-level authorization, broken auth, unrestricted resource consumption) and the OWASP WebSocket guidance (origin check, token auth, message validation).

## 5. Reliability

- **Outbox:** every internal event publish goes through `outbox_messages`, relayed by the scheduler with publisher confirms.
- **Inbox:** unique `(application_id, event_id)`. A duplicate is acked and dropped without side effects.
- **Idempotency:** `Idempotency-Key` header or `idempotencyKey` field, unique `(application_id, idempotency_key)`. A repeat returns the original notification with HTTP 200 and the same body.
- **Retry:** delays 5s, 30s, 2m, 10m with +/-20% jitter, stored as `next_attempt_at`. After the fourth retry the delivery moves to `DeadLettered`. Permanent errors skip retries and move to `Failed`.
- **Error classes:** `transient` (timeouts, 5xx, throttling) and `permanent` (invalid recipient, rejected content, unregistered token). Each provider adapter maps its errors to a class.
- **DLQ:** messages that cannot be parsed or fail validation go to `notification.dlx` with a reason header. A delivery that exhausts its retries becomes `DeadLettered` in Postgres, and a copy (delivery ID only) goes to `dead.exhausted.{channel}` (ADR-013). Operators inspect in the broker and replay with `POST /retry`.
- **Backpressure:** bounded concurrency per pool, prefetch per queue, provider rate limiters, per-tenant quotas.
- **Provider protection:** per-provider timeout, concurrency cap, circuit breaker (open on error ratio, half-open probe). Fallback provider only for transient failures and only when configured.
- **Graceful shutdown:** stop consuming, finish in-flight work within a deadline, nack the rest, flush outbox, close WebSockets with close code 1012 (service restart) so clients reconnect with jitter.

## 6. Scalability and priority targets

Targets, to be confirmed by load tests:

- `high` queue: p95 time from accepted to provider call < 5 s while `bulk` is saturated.
- `normal`: p95 < 30 s at the 5x profile.
- `bulk`: no latency target, but makes steady progress.

Scaling signals: queue depth and age per queue (workers), connection count and send-buffer fullness (realtime), API CPU and p95 latency (api). Postgres is the shared bottleneck, so indexes are designed for the outbox relay, the retry poll, and the per-user inbox query.

### Availability and recovery

Open question O-7. Requirements until it is answered: Postgres with point-in-time-recovery backups and a restore that is tested, not assumed; RabbitMQ as a 3-node cluster, since quorum queues only replicate on a multi-node cluster **[A]**; RPO and RTO to be set once the existing infrastructure is inspected. The 99.9% target (NFR-2) cannot be claimed before this is settled.

## 7. Load test plan

| ID | Scenario | Pass criteria |
|---|---|---|
| L1 | Normal: peak-hour rate for 1 hour | NFR-1 met, zero lost, queue age stable |
| L2 | 5x burst for 15 minutes | NFR-1 met, backlog drains within 15 minutes after the burst |
| L3 | 10x burst plus saturated `bulk` | `high` target met |
| L4 | Provider outage (stub returns 5xx or hangs) for 10 minutes | Circuit opens, retries bounded, other channels unaffected, recovery without manual action |
| L5 | RabbitMQ stopped for 2 minutes | API still returns 202 (outbox buffers), no loss, no duplicate sends beyond at-least-once semantics |
| L6 | Realtime connection spike (all clients reconnect within 30 s) | Auth rate holds, no connection leak, replay completes |
| L7 | Multi-device: 3 connections per user, 10,000 users | Per-user fan-out correct, presence correct |
| L8 | One large tenant sending 80% of volume | Tenants on other shards unaffected. Shard-mates stay within the `normal` target, or the large tenant is pinned to its own shard. Quotas stop it |

Provider stubs replace real email, SMS, and push in tests. Record environment, versions, and raw results with each run.

## 8. Repository layout

Starts from the layout in the brief. Changes:

- `internal/delivery/*` and `internal/provider` merge: each channel package (`email`, `sms`, `push`) contains its provider adapters. A separate top-level `provider` package would only hold the shared interface and error classification, so it becomes `internal/delivery/provider`.
- Add `internal/outbox` (relay, enqueue helper) and `internal/inbox` (dedupe) as small packages used by both `notification` and `messaging`.
- Add `internal/ratelimit` (Redis token bucket, quotas).
- Realtime sub-packages are kept as proposed. `router` and `hub` may merge if they stay small.
- `cmd/` has five binaries. Wiring is manual in each `main.go`.

## 9. .NET integration

`NotificationPlatform.Client` provides:

- Typed HTTP client (submit, get, deliveries, retry, cancel, realtime token).
- RabbitMQ publisher that sets `user_id`, `message_id` (= `eventId`), `correlation_id`, persistent delivery mode, and publisher confirms. It also generates `notificationId` (UUIDv7), so a cancel can be sent without waiting for an event.
- Event contract models (submission, delivery succeeded, delivery failed).
- Correlation ID propagation from `Activity` and the incoming request.
- Idempotency key support.
- An optional outbox helper (EF Core table plus a background relay) so a business transaction and the notification submission commit together. Without it, risk R1 stays open.

Migration steps for each existing .NET application:

1. Register the application and obtain credentials and a broker user.
2. Replace direct email/SMS/push/SignalR calls with client calls behind the existing notification interface (adapter pattern, so business code does not change).
3. Run both paths for one tenant behind a flag, compare delivery counts.
4. Move templates into the platform (if O-1 is "platform renders").
5. Remove the old provider code.
