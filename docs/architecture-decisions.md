# Architecture Decision Records

Status of all ADRs: PROPOSED until approved.

## ADR-001: Modular monolith with multiple binaries

**Decision:** One Go module and repository. Five binaries (`api`, `consumer`, `worker`, `scheduler`, `realtime`) share `internal/` packages.
**Alternatives:** Microservice per channel; single binary running everything.
**Reasons:** At about 1.2 msg/s average, separate services add deployment and contract overhead with no throughput benefit. A single binary cannot scale realtime separately from delivery. Multiple binaries give independent scaling and restarts at near-zero extra code.
**Consequences:** Module boundaries must be enforced by package visibility and review, not by the network.

## ADR-002: Channel workers share one binary at launch

**Decision:** One `worker` binary. Channel pools are enabled by configuration. Split into per-channel containers only when metrics show interference.
**Alternatives:** Separate email, SMS, push containers from day one (the brief's list).
**Reasons:** Three containers for about 1 msg/s add health checks, configs, and dashboards with no benefit yet.
**Consequences:** A bug in one channel's code can crash the shared process, so each pool recovers from panics and has its own concurrency limit.

## ADR-003: Per-application RabbitMQ users with publisher identity check

**Decision:** Each application gets a broker user. RabbitMQ validates the message `user_id` property against the connection user. The consumer maps that user to tenant and application and rejects envelopes whose `tenantId` or `applicationId` differ.
**Alternatives:** Trust IDs in the envelope; sign every envelope with an application secret.
**Reasons:** The brief forbids trusting client-supplied tenant IDs. Broker-level identity needs no custom crypto and is enforced before our code runs. Envelope signing is a fallback if per-application broker users prove too heavy to manage.
**Consequences:** Onboarding an application creates a broker user (script or API). Credential rotation covers both HTTP and broker credentials.

## ADR-004: Retry timing in PostgreSQL, not RabbitMQ delay queues

**Decision:** Failed transient deliveries get `next_attempt_at`. The scheduler republishes due rows. RabbitMQ keeps only main queues and the DLQ.
**Alternatives:** TTL wait queues with dead-letter back to the main queue (one per delay per channel per priority); the delayed-message plugin.
**Reasons:** TTL queues multiply topology (4 delays × channels × priorities). Per-message TTL causes head-of-line blocking. The plugin adds an infrastructure dependency on a shared broker. The scheduler already exists for scheduled sends, and Postgres is already the source of truth. Retry state is visible and queryable in SQL.
**Consequences:** The scheduler becomes critical for retries. Run at least two instances using `FOR UPDATE SKIP LOCKED`. Polling interval (about 1 second) adds small latency. The scheduler claims a due retry by moving it to `Pending` and writing the outbox row in one transaction, so it is published once. Exhausted deliveries are also copied to `notification.dlx` (ADR-013).

## ADR-005: Priority through separate queues

**Decision:** Queues per channel and priority (`high`, `normal`, `bulk`) with independent consumers and prefetch.
**Alternatives:** `x-max-priority` on one queue per channel.
**Reasons:** RabbitMQ priority queues cost CPU and give weaker isolation. Separate queues give hard capacity reservation, so bulk traffic cannot starve OTPs.
**Consequences:** Thirty dispatch queues once sharded (ADR-012). Provider rate limiters are shared across priorities, with a reserved share for `high`.

## ADR-006: Persist first, then route realtime messages

**Decision:** Every realtime notification is written to Postgres with a per-user monotonic sequence number before routing. Redis Pub/Sub carries routing hints only. Reconnecting clients replay from a cursor.
**Alternatives:** Redis Streams as the durable store; fire-and-forget Pub/Sub.
**Reasons:** The brief requires Pub/Sub not be durable and Postgres be the source of truth. A second durable store would add consistency problems.
**Consequences:** A per-(tenant, application, user) sequence needs an atomic counter (a row updated in the same transaction, ADR-014). Contention is low at this scale.

## ADR-007: WebSocket library

**Decision:** `coder/websocket` (maintained fork lineage of `nhooyr.io/websocket`).
**Alternatives:** `gorilla/websocket`; `gobwas/ws`.
**Reasons:** Context-aware API, built-in ping/pong and close handling, `net/http` compatible, small surface. `gobwas/ws` is faster but lower-level, which is unnecessary at this scale.
**Consequences:** Verify current maintenance status and release cadence at implementation time.

## ADR-008: Delivery state separate from notification state

**Decision:** Two state machines. The notification state is derived from its delivery states.
**Alternatives:** One state on the notification only.
**Reasons:** Channels fail independently. Provider acceptance is not delivery. Derived parent state avoids contradictory writes.
**Consequences:** Parent state is recomputed in the same transaction as each delivery transition (rule table in database-schema.md).

## ADR-009: Transactional outbox and inbox in Postgres

**Decision:** All internal event publishing goes through `outbox_messages`. All broker ingestion goes through `inbox_messages` with a unique key.
**Alternatives:** Publish directly after commit; rely on broker deduplication.
**Reasons:** Direct publish loses events on a crash between commit and publish. RabbitMQ has no native deduplication.
**Consequences:** Outbox rows need retention cleanup and an index on unsent rows.

## ADR-010: Dependencies

**Decision:** `chi`, `pgx`, `sqlc`, `amqp091-go`, `go-playground/validator`, `koanf` or `envconfig`, `slog`, Prometheus client, OpenTelemetry SDK, `coder/websocket`, `go-redis`. No DI framework. Manual wiring in each `cmd/*/main.go`.
**Reasons:** Each is standard for its job. `chi` is `net/http` compatible. `sqlc` keeps SQL explicit and type-safe.
**Consequences:** Confirm current versions and maintenance at implementation time. Final config library pick deferred (both fit).

## ADR-011: Gradual SignalR migration with one active transport per user

**Decision:** A flag per tenant, plus a stable percentage of the tenant's users, selects SignalR or Go WebSocket. It is never per client version, because a user with devices on two versions would lose one. Routing sends to exactly one transport. Clients are upgraded before their tenant's stage, and existing in-app history is imported before the pilot. SignalR is removed after metrics confirm parity.
**Alternatives:** Big-bang cutover; sending to both transports and deduplicating on the client.
**Reasons:** Dual delivery needs client-side dedup in two stacks and hides bugs. A single active transport per user makes duplicates impossible by construction.
**Consequences:** Needs a routing table (flag source) readable by the .NET side during migration.

## ADR-012: Sharded dispatch queues for fair sharing

**Decision:** Dispatch queues for email, sms and push are split into N=4 shards for `normal` and `bulk` (`high` and realtime are not sharded). A tenant maps to a shard by `hash(tenant_id) mod N`, or by `tenants.shard`. Routing key: `dispatch.{channel}.{priority}.{shard}`.
**Alternatives:** A per-tenant admission cap in the dispatcher (Redis counter); quotas only; a queue per tenant (excluded by the brief).
**Reasons:** Sharding needs no new moving parts and limits a noisy tenant's impact to its shard-mates. Pinning removes even that for a known large tenant.
**Consequences:** Isolation is partial, not per tenant. The queue count rises to 30. Queue-age alerts per shard. Changing N remaps tenants, so drain the queues first. An admission cap can be added if sharding proves too coarse.

## ADR-013: Exhausted deliveries also go to the RabbitMQ DLQ

**Decision:** After retries are exhausted the delivery is `DeadLettered` in Postgres, and an outbox row publishes a copy (delivery ID only) to `notification.dlx` with key `dead.exhausted.{channel}`.
**Alternatives:** Postgres only; dead-letter the broker message itself (needs retry by requeue, see ADR-004).
**Reasons:** The brief asks for a DLQ after exhaustion. Postgres stays the source of truth, and the broker copy gives operators broker tooling and queue-depth alerts.
**Consequences:** Two places show the failure. The copy is informational: replay uses `POST /retry`, not requeueing the copy.

## ADR-014: User identity per tenant, realtime state per application

**Decision:** `userId` is unique per tenant. Preferences and device tokens use it across the tenant's applications. Sequence numbers, presence, Redis routing keys and in-app rows are scoped by tenant, application and user, and message authorization checks the application.
**Alternatives:** `userId` per application; realtime state shared per tenant.
**Reasons:** A person is one identity inside a tenant, but one application must not read another's messages or learn its presence. Per-application sequences also stay contiguous for each connection.
**Consequences:** Tenant-wide preferences apply across applications. A user connected to two applications has two independent sequences.

## ADR-015: Broadcast as child notifications

**Decision:** A broadcast creates a parent notification and one child per user (`parent_notification_id`). Group membership is stored in `group_members`. Channels are limited to `realtime` and `push`. Cap: 10,000 users.
**Alternatives:** A broadcast table with per-user rows pointing at one delivery; deferring broadcast.
**Reasons:** Reuses the one-delivery-per-user state model, retries, acks and read state unchanged.
**Consequences:** More notification rows per broadcast. The parent state is derived from its children. Email and SMS go through `/bulk` with explicit recipients.

## ADR-016: One push delivery per device token

**Decision:** Push creates one delivery per active device token. The unique key is `(notification_id, channel, device_token_id)`.
**Alternatives:** One delivery with per-token results in the attempt row.
**Reasons:** State, retry and invalid-token cleanup are per device, and a retry cannot re-send to devices that already got the message.
**Consequences:** More delivery rows for multi-device users. Push delivery events carry `deviceTokenId`.

## ADR-017: Key management with Docker secrets

**Decision:** The AES-256-GCM master key and the HMAC key for realtime tokens are Docker secrets. `key_version` (provider secrets) and the token header `kid` identify the key. During rotation old keys stay readable, new writes use the newest, and a job re-encrypts old rows.
**Alternatives:** External KMS or Vault.
**Reasons:** No new infrastructure, as the brief requires. A KMS can replace the key source later behind the same interface.
**Consequences:** Anyone who can read the secret files can decrypt provider credentials. Restrict access and rotate on staff changes.

## ADR-018: Broker-path limits are enforced in the consumer

**Decision:** The consumer applies the same per-application and per-tenant rate limits and daily quotas as HTTP. Over the limit, it acks, stores the notification `Failed` (`rate_limited` or `quota_exceeded`) and publishes `notification.failed`.
**Alternatives:** Broker-level limits only; both.
**Reasons:** Exact quota enforcement and one policy for both ingestion paths. Slower ingestion also protects Postgres.
**Consequences:** A rejected submit still costs one database write. Broker-level connection limits can be added later as a safety net.
