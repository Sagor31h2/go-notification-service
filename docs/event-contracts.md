# Event Contracts and RabbitMQ Topology

Status: DRAFT. Vhost name, user names, and queue arguments are proposals **[A]** until the existing broker is inspected.

## 1. Topology

- Vhost: `/notifications`. Own users and permissions. Platform user can configure only its own exchanges and queues. Application users can only publish to `notification.ingress` and read from their own events and realtime-events queues.
- All queues are quorum queues, durable. All messages are persistent. Publishers use confirms. Consumers use manual acks.

### Exchanges

| Exchange | Type | Purpose |
|---|---|---|
| `notification.ingress` | topic | Applications submit requests |
| `notification.dispatch` | topic | Internal work for dispatcher and channel workers |
| `notification.events` | topic | Lifecycle events for applications |
| `notification.realtime` | topic | Realtime lifecycle events (presence, ack, read) for applications |
| `notification.dlx` | topic | Dead letters |

### Routing keys

| Exchange | Routing key | Meaning |
|---|---|---|
| ingress | `notification.submit.v1` | Submit one notification |
| ingress | `notification.cancel.v1` | Cancel by notification ID |
| dispatch | `dispatch.plan` | Dispatcher input (accepted notification) |
| dispatch | `dispatch.{channel}.{priority}.{shard}` | Channel work. `channel`: `email`, `sms`, `push`, `realtime`. `priority`: `high`, `normal`, `bulk`. `shard`: `hash(tenant_id) mod N` for `normal` and `bulk` of email, sms, push (N=4, or `tenants.shard`); `0` otherwise |
| events | `notification.accepted`, `notification.completed`, `notification.failed`, `delivery.accepted`, `delivery.delivered`, `delivery.failed`, `delivery.retrying` | Lifecycle. Event routing key adds `.{applicationId}` as a final segment so applications bind to their own events |
| realtime | `realtime.presence.{applicationId}`, `realtime.ack.{applicationId}`, `realtime.read.{applicationId}` | Realtime lifecycle |
| dlx | `dead.{queue}` | Dead letters (unparseable or invalid messages), one queue per source queue |
| dlx | `dead.exhausted.{channel}` | Copy of a delivery that exhausted its retries (delivery ID only) |

### Queues

| Queue | Binding | Consumers | Prefetch (start) |
|---|---|---|---|
| `ingress.submit` | ingress `notification.*.v1` | `consumer` | 50 |
| `dispatch.plan` | dispatch `dispatch.plan` | `worker` dispatcher | 50 |
| `dispatch.email.high.0`, `dispatch.email.{normal,bulk}.{0..3}` | dispatch `dispatch.email.<p>.<shard>` | `worker` email pool | 20 / 20 / 10 |
| `dispatch.sms.high.0`, `dispatch.sms.{normal,bulk}.{0..3}` | dispatch `dispatch.sms.<p>.<shard>` | `worker` sms pool | 10 / 10 / 5 |
| `dispatch.push.high.0`, `dispatch.push.{normal,bulk}.{0..3}` | dispatch `dispatch.push.<p>.<shard>` | `worker` push pool | 50 / 50 / 20 |
| `dispatch.realtime.{high,normal,bulk}` | dispatch `dispatch.realtime.<p>.0` | `realtime` | 100 / 100 / 50 |
| `events.{applicationId}` | events `*.*.{applicationId}` and `notification.*.{applicationId}` | application | per application |
| `realtime.{applicationId}` | realtime `realtime.*.{applicationId}` | application | per application |
| `dead.*` | dlx `dead.<queue>` | operators | none |
| `dead.exhausted.{email,sms,push,realtime}` | dlx `dead.exhausted.<channel>` | operators | none |

That is 30 dispatch queues (email, sms, push: 1 `high` + 4 `normal` + 4 `bulk` each; realtime: 3) plus the plan, ingress, per-application, and dead-letter queues. There are no per-tenant queues. Prefetch values are starting points to tune under load tests.

Per-application queues (`events.*`, `realtime.*`) are bounded: `x-message-ttl` of 7 days and `x-max-length` with `x-overflow: drop-head`. An application that stops consuming therefore cannot fill the broker or block the outbox relay. Dropped events remain available through the API. These are per application, not per tenant, and carry little traffic.

Workers reserve consumers per priority: the `high` consumer count never drops to zero when `bulk` is busy, because each priority has its own consumer set with its own concurrency limit. Each shard also has its own consumers, so a tenant that floods its shard delays only the tenants hashed into it.

### Failure handling

- Unparseable or invalid message: reject without requeue, so it goes to `notification.dlx` with headers `x-reason` and `x-original-queue`.
- Handler error (transient): the worker records the failure on the delivery row and acks the broker message. Retry is scheduled in Postgres (ADR-004), not by requeueing.
- Handler crash before commit: message is redelivered. Idempotent handlers (conditional state updates, inbox unique key) absorb the duplicate.
- Quorum queue `x-delivery-limit` is set (for example 5) to catch poison messages that crash the consumer repeatedly.
- Retries exhausted: the delivery becomes `DeadLettered` in Postgres, and an outbox row publishes a copy (delivery ID only) to `notification.dlx` with key `dead.exhausted.{channel}`. Operators see it in the broker. Replay goes through `POST /v1/notifications/{id}/retry`.
- Over the rate limit or quota on ingress: the consumer acks, stores the notification as `Failed` (`rate_limited` or `quota_exceeded`) and publishes `notification.failed`. It does not requeue.
- Cancel before submit: if the `notificationId` is unknown, the consumer stores a tombstone `Cancelled` notification (`cancelled_before_submit`). The later submit with that ID is dropped as a duplicate.

## 2. Message properties

| Property | Value |
|---|---|
| `content_type` | `application/json` |
| `delivery_mode` | 2 (persistent) |
| `message_id` | same as `eventId` |
| `correlation_id` | same as `correlationId` |
| `user_id` | publisher's broker user. Must match the connection (RabbitMQ enforces this). Consumer maps it to tenant and application (ADR-003) |
| `type` | `eventType` |
| `headers.traceparent` | W3C trace context |
| `headers.schema_version` | same as `version` |

## 3. Event envelope

```json
{
  "eventId": "0190a1d2-7c3e-7b10-9a55-1f2e3d4c5b6a",
  "eventType": "notification.submit",
  "version": 1,
  "tenantId": "0190a1d0-0000-7000-8000-00000000a001",
  "applicationId": "0190a1d0-0000-7000-8000-00000000b001",
  "correlationId": "0190a1d2-7c3e-7b10-9a55-aaaaaaaaaaaa",
  "occurredAt": "2026-12-04T09:15:00Z",
  "data": {}
}
```

Rules:

- `eventId` is a UUID unique per event and is the deduplication key.
- `version` is an integer per `eventType`. Consumers ignore unknown fields. A breaking change adds a new version and a new routing key (`.v2`) so both can run during migration.
- For ingress events, `tenantId` and `applicationId` are checked against the publisher identity and rejected on mismatch. For events the platform publishes, they are authoritative.
- `occurredAt` is UTC, RFC 3339.
- Events the platform publishes are not strictly ordered (several relays run in parallel). Consumers compare `occurredAt` and treat states as monotonic: `Delivered` after `Accepted`, never the reverse.

## 4. Payloads

### 4.1 `notification.submit` v1 (application to platform)

```json
{
  "eventId": "0190a1d2-7c3e-7b10-9a55-1f2e3d4c5b6a",
  "eventType": "notification.submit",
  "version": 1,
  "tenantId": "0190a1d0-0000-7000-8000-00000000a001",
  "applicationId": "0190a1d0-0000-7000-8000-00000000b001",
  "correlationId": "0190a1d2-7c3e-7b10-9a55-aaaaaaaaaaaa",
  "occurredAt": "2026-12-04T09:15:00Z",
  "data": {
    "notificationId": "0190a1d2-8888-7000-8000-000000000001",
    "idempotencyKey": "order-1042-shipped",
    "priority": "normal",
    "recipient": {
      "userId": "u-5521",
      "email": "user@example.com",
      "phone": "+15551230000"
    },
    "channels": ["email", "realtime"],
    "template": { "key": "order.shipped", "locale": "en" },
    "variables": { "orderNumber": "1042", "carrier": "DHL" },
    "clientPayload": { "orderId": "1042" },
    "category": "orders",
    "sensitive": false,
    "scheduledAt": null,
    "expiresAt": "2026-12-05T09:15:00Z"
  }
}
```

`channels` is optional. If omitted the dispatcher uses template channels and user preferences. Raw `content` can replace `template` only if O-1 allows caller-rendered content.

`notificationId` is required on the broker path. The publisher generates it (UUIDv7), so it can send a cancel without waiting for an event. It is the notification's primary key. Reusing an ID that belongs to another application is rejected as `invalid_notification_id`.

For a broadcast, `recipient` is replaced by `audience`: `{ "groupId": "team-7" }` or `{ "userIds": ["u-1", "u-2"] }`, at most 10,000 users. Broadcast channels are limited to `realtime` and `push`, because the platform holds no email or phone for group members. The dispatcher creates one child notification per user (ADR-015). `sensitive: true` scrubs `variables`, `clientPayload` and rendered content once the notification is final.

### 4.2 `notification.cancel` v1

```json
{ "data": { "notificationId": "0190a1d2-8888-7000-8000-000000000001" } }
```

(Envelope fields as in section 3.)

### 4.3 `delivery.delivered` v1 (platform to application)

```json
{
  "eventId": "0190a1d3-0001-7000-8000-000000000010",
  "eventType": "delivery.delivered",
  "version": 1,
  "tenantId": "0190a1d0-0000-7000-8000-00000000a001",
  "applicationId": "0190a1d0-0000-7000-8000-00000000b001",
  "correlationId": "0190a1d2-7c3e-7b10-9a55-aaaaaaaaaaaa",
  "occurredAt": "2026-12-04T09:15:07Z",
  "data": {
    "notificationId": "0190a1d2-8888-7000-8000-000000000001",
    "deliveryId": "0190a1d2-9999-7000-8000-000000000002",
    "channel": "email",
    "state": "Delivered",
    "providerMessageId": "prov-abc-123",
    "attempts": 1,
    "deliveredAt": "2026-12-04T09:15:07Z"
  }
}
```

`delivery.accepted` has the same shape with `state: "Accepted"` and no `deliveredAt`. Accepted means the provider took the message. It is not proof of delivery.

### 4.4 `delivery.failed` v1

```json
{
  "data": {
    "notificationId": "0190a1d2-8888-7000-8000-000000000001",
    "deliveryId": "0190a1d2-9999-7000-8000-000000000003",
    "channel": "sms",
    "state": "DeadLettered",
    "errorClass": "transient",
    "errorCode": "provider_timeout",
    "attempts": 5,
    "lastAttemptAt": "2026-12-04T09:30:00Z",
    "willRetry": false
  }
}
```

`state` is `Failed` (permanent error) or `DeadLettered` (retries exhausted). `errorCode` is a platform code, not a raw provider message, so no provider internals or personal data leak.

### 4.5 `delivery.delivered` for realtime (client acknowledged)

```json
{
  "data": {
    "notificationId": "0190a1d2-8888-7000-8000-000000000001",
    "deliveryId": "0190a1d2-9999-7000-8000-000000000004",
    "channel": "realtime",
    "state": "Delivered",
    "acknowledgedAt": "2026-12-04T09:15:02Z",
    "deviceId": "web-3f9a"
  }
}
```

For realtime, `Delivered` is set only by a client acknowledgement, never by a successful socket write (see `realtime-specification.md`).

### 4.6 Internal: `dispatch.{channel}.{priority}` v1

```json
{
  "data": { "deliveryId": "0190a1d2-9999-7000-8000-000000000002" }
}
```

Internal work messages carry only the delivery ID. The worker loads everything else from Postgres, so the message cannot go stale and holds no personal data.

### 4.7 `realtime.presence` v1

```json
{
  "data": { "userId": "u-5521", "status": "online", "connections": 2, "changedAt": "2026-12-04T09:10:00Z" }
}
```

`status` is `online` or `offline`. A short grace period (default 10 s) avoids flapping on reconnect. Presence is per application. Presence events are best effort: they are published directly with confirms and do not go through the outbox, so a presence flap does not add Postgres writes.

### 4.8 Notification lifecycle events (platform to application)

`notification.accepted`, `notification.completed`, `notification.failed` share one `data` shape. The `data` payload for `notification.accepted`:

```json
{
  "data": {
    "notificationId": "0190a1d2-8888-7000-8000-000000000001",
    "state": "Pending",
    "priority": "normal",
    "parentNotificationId": null,
    "scheduledAt": null
  }
}
```

`notification.completed` carries `state` `Completed` or `PartiallyFailed` and `completedAt`. `notification.failed` carries `state` `Failed` or `Cancelled`, plus `stateReason` (for example `rate_limited`, `quota_exceeded`, `template_not_found`, `suppressed_by_preferences`). Delivery events for push also carry `deviceTokenId`.

### 4.9 `dead.exhausted.{channel}` (internal, operators)

```json
{
  "data": { "deliveryId": "0190a1d2-9999-7000-8000-000000000003", "notificationId": "0190a1d2-8888-7000-8000-000000000001", "channel": "sms", "attempts": 5, "errorCode": "provider_timeout" }
}
```

Carries IDs and the platform error code only, no contact data or content.
