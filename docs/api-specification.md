# API Specification

Status: DRAFT. `api/openapi.yaml` becomes the source of truth and is derived from this document in Phase 1. Base path `/v1`. Content type `application/json`.

## 1. Authentication

- `Authorization: Bearer <key_id>.<secret>` on all endpoints except health.
- Tenant and application come from the credential. Any `tenantId` in a body is rejected (400) if it does not match, and is otherwise ignored.
- Scopes: `notifications:write`, `notifications:read`, `templates:read`, `templates:write`, `preferences:read`, `preferences:write`, `devices:write`, `groups:read`, `groups:write`, `realtime:token`. Each GET needs the matching `:read` scope. Missing scope returns 403.
- `GET /v1/health/live` and `/v1/health/ready` are unauthenticated and expose no tenant data.

## 2. Conventions

- IDs are UUIDs. Timestamps are RFC 3339 UTC.
- `Idempotency-Key` header (max 128 chars) on `POST /v1/notifications` and `/bulk`. Same key and same body (compared by a stored hash of the normalized request) returns the original response with 200 and header `Idempotent-Replay: true`. Same key and different body returns 409 `idempotency_conflict`. On `/bulk` the header covers the whole request. Per-item `idempotencyKey` fields are handled per item (see bulk).
- `X-Correlation-Id` request header is accepted (UUID) and returned. If absent, the server creates one.
- Pagination: `?limit=` (default 50, max 200) and `?cursor=`. Responses include `nextCursor`.
- Rate limit headers: `RateLimit-Limit`, `RateLimit-Remaining`, `RateLimit-Reset`. Over the limit returns 429 with `Retry-After`. Limits apply per credential, application and tenant, with daily quotas per application and tenant. The broker consumer applies the same limits and quotas.

### Errors

RFC 9457 `application/problem+json`:

```json
{
  "type": "https://notifications.example.com/problems/validation",
  "title": "Validation failed",
  "status": 400,
  "code": "validation_failed",
  "detail": "recipient.email is not a valid address",
  "errors": [{ "field": "recipient.email", "message": "must be a valid email" }],
  "correlationId": "0190a1d2-7c3e-7b10-9a55-aaaaaaaaaaaa"
}
```

| Status | Codes |
|---|---|
| 400 | `validation_failed`, `tenant_mismatch` |
| 401 | `unauthenticated` |
| 403 | `forbidden`, `application_disabled` |
| 404 | `not_found` (also returned for resources of another tenant, so existence is not leaked) |
| 409 | `idempotency_conflict`, `invalid_state` |
| 413 | `payload_too_large` |
| 422 | `template_not_found`, `no_deliverable_channel`, `audience_too_large` |
| 429 | `rate_limited`, `quota_exceeded` |
| 503 | `unavailable` (database or outbox write failed; safe to retry with the same key) |

## 3. Notifications

### POST /v1/notifications

Request:
```json
{
  "priority": "normal",
  "recipient": { "userId": "u-5521", "email": "user@example.com", "phone": "+15551230000" },
  "channels": ["email", "realtime"],
  "template": { "key": "order.shipped", "locale": "en" },
  "variables": { "orderNumber": "1042", "carrier": "DHL" },
  "clientPayload": { "orderId": "1042" },
  "sensitive": false,
  "category": "orders",
  "scheduledAt": null,
  "expiresAt": "2026-12-05T09:15:00Z"
}
```
Response `202 Accepted`:
```json
{ "id": "0190a1d2-8888-7000-8000-000000000001", "state": "Pending", "correlationId": "0190a1d2-7c3e-7b10-9a55-aaaaaaaaaaaa", "createdAt": "2026-12-04T09:15:00Z" }
```
202 is returned only after the database commit (notification and outbox row). It means accepted, not sent.

Validation: `priority` one of `high|normal|bulk` (default `normal`), at least one of `email`, `phone`, or `userId` matching the channels, `channels` subset of the four, `scheduledAt` not more than 30 days ahead, `expiresAt` after `scheduledAt`.

Synchronous checks are cheap and static: schema, limits, `template_not_found` (the template key exists for the tenant), and `no_deliverable_channel` (no contact data matches any requested channel). Preference suppression is evaluated by the dispatcher, so it is asynchronous: such a notification ends `Cancelled` with `stateReason: suppressed_by_preferences` and a `notification.failed` event. On the broker path the same failures are recorded as `Failed` and reported by event, because there is no HTTP response.

A notification with `scheduledAt` is stored `Pending` and is not dispatched until the scheduler enqueues it. `sensitive: true` scrubs `variables`, `clientPayload` and rendered content once the notification is final.

Broadcast: send `audience` (`{ "groupId": "team-7" }` or `{ "userIds": [...] }`, max 10,000) instead of `recipient`. Channels are limited to `realtime` and `push`. Larger audiences return 422 `audience_too_large`. The 202 body is the parent notification. Children are created asynchronously (ADR-015).

### POST /v1/notifications/bulk

Request: `{ "items": [ { ...same as single... }, ... ] }`, max 1,000 items. Priority defaults to `bulk` for this endpoint. Each item may carry its own `idempotencyKey`. An item whose key already exists returns the original id (`idempotentReplay: true`), or is rejected with `idempotency_conflict` if its body differs. Neither aborts the batch.
Response `202`:
```json
{ "accepted": 998, "rejected": 2, "items": [
  { "index": 0, "id": "0190...", "state": "Pending" },
  { "index": 5, "error": { "code": "validation_failed", "detail": "recipient.email is not a valid address" } } ] }
```
Accepted items commit in one transaction. Per-item idempotency uses `INSERT ... ON CONFLICT DO NOTHING` plus a lookup, so a duplicate key never aborts the batch. Rejected items are validation or idempotency failures only.

### GET /v1/notifications/{id}

```json
{ "id": "0190a1d2-8888-7000-8000-000000000001", "state": "Processing", "priority": "normal", "category": "orders",
  "correlationId": "...", "createdAt": "...", "scheduledAt": null, "expiresAt": "...", "completedAt": null }
```
Recipient contact data is not returned.

### GET /v1/notifications/{id}/deliveries

```json
{ "items": [
  { "id": "0190a1d2-9999-7000-8000-000000000002", "channel": "email", "state": "Delivered", "attempts": 1,
    "acceptedAt": "...", "deliveredAt": "...", "lastError": null,
    "attemptHistory": [ { "attemptNo": 1, "outcome": "accepted", "latencyMs": 212, "startedAt": "..." } ] },
  { "id": "...", "channel": "sms", "state": "Retrying", "attempts": 2, "nextAttemptAt": "...",
    "lastError": { "class": "transient", "code": "provider_timeout" } } ] }
```
Provider responses are not exposed through the API.

### POST /v1/notifications/{id}/retry

Allowed only for deliveries in `Failed` or `DeadLettered`. Optional body `{ "channels": ["sms"] }`. Moves them to `Pending` and writes the outbox row. It resets the round counter `round_attempts` but never `attempt_count`, so attempt numbers stay unique. The parent returns to `Processing`. Returns 202. Returns 409 `invalid_state` if there is nothing to retry. Requires `notifications:write`.

### POST /v1/notifications/{id}/cancel

Cancels `Pending` and `Retrying` deliveries, and a notification that is still scheduled. Returns 202 with the current state. Returns 409 `invalid_state` if nothing is cancellable. A message already handed to a provider (`Processing`, `Accepted`) cannot be recalled. Cancelling a broadcast parent cancels its non-final children.

## 4. Templates

| Method and path | Purpose |
|---|---|
| `GET /v1/templates?key=&channel=&locale=&status=` | List |
| `POST /v1/templates` | Create a draft version |
| `PUT /v1/templates/{id}` | Update a draft, or change status to `active` or `archived`. Activating a version archives the previously active one for the same key, channel, and locale |

Template body:
```json
{ "key": "order.shipped", "channel": "email", "locale": "en", "subject": "Order {{.orderNumber}} shipped", "body": "<p>Carrier: {{.carrier}}</p>", "status": "draft" }
```
Templates are validated (parse and sample render) on save. Missing variables at send time fail the delivery as `permanent` with `template_render_failed`.

## 5. Preferences

`GET /v1/preferences?userId=u-5521` returns the user's rows. `PUT /v1/preferences` replaces by key:
```json
{ "userId": "u-5521", "preferences": [
  { "channel": "email", "category": "marketing", "enabled": false },
  { "channel": "sms", "category": "*", "enabled": true, "quietHours": { "start": "22:00", "end": "07:00", "timezone": "Europe/Berlin" } } ] }
```
Applications act on behalf of their users. End users never call this API directly.

## 6. Devices

`POST /v1/devices`:
```json
{ "userId": "u-5521", "platform": "fcm", "token": "<device token>", "deviceLabel": "Pixel 8" }
```
Returns 201 `{ "id": "..." }`. Re-registering the same token is idempotent and returns 200. Registering a token that belongs to another `userId` moves it to the new user. `DELETE /v1/devices/{id}` returns 204. Tokens are never returned by any endpoint.

## 7. Groups

Group membership feeds broadcast (`audience.groupId`). The application keeps it current.

- `PUT /v1/groups/{groupId}/members` (scope `groups:write`): body `{ "add": ["u-1"], "remove": ["u-9"] }`, at most 1,000 changes per call. Returns 204. `groupId` is a caller-chosen name (max 64 chars). The conventional group `all` means tenant-wide broadcast.
- `GET /v1/groups/{groupId}/members?limit=&cursor=` (scope `groups:read`): paginated member list.

## 8. Realtime support endpoints

- `POST /v1/realtime/tokens` (scope `realtime:token`): body `{ "userId": "u-5521", "deviceId": "web-3f9a", "groups": [] }`. Returns `{ "token": "...", "expiresAt": "...", "url": "wss://.../v1/realtime" }`.
- `GET /v1/users/{userId}/inapp?unread=true&afterSeq=&limit=`: in-app notifications for a user (application scope `notifications:read`). For application backends only. Browsers hold no application credentials and use the WebSocket `replay` frame instead.
- `POST /v1/users/{userId}/inapp/read` with `{ "notificationIds": [...] }` or `{ "upToSeq": 1042 }`: mark read from the backend.
- WebSocket protocol is specified in `realtime-specification.md`.

## 9. Health

- `GET /v1/health/live`: 200 if the process runs.
- `GET /v1/health/ready`: 200 only if Postgres is reachable and, for the consumer and worker, RabbitMQ is connected. Redis failure marks `ready` false for `realtime` only. The API degrades without Redis (rate limiting falls back to a conservative local limit).

## 10. Provider webhooks

`POST /v1/webhooks/{providerConfigId}` receives delivery receipts from email, SMS and push providers. Apart from health, it is the only endpoint that does not use the bearer credential. The provider config in the URL identifies the tenant. The request is accepted only if the provider's signature verifies against that config's secret and its timestamp is inside a tolerance window (replay protection). Receipts are matched by `provider_message_id` and move deliveries from `Accepted` to `Delivered` or `Failed`. Returns 204. An invalid signature returns 401 with no detail. An unknown config returns 404. Bodies are never logged.

## 11. Admin operations (CLI, not HTTP at launch)

Tenants, applications, credentials, broker users, provider configs (with encrypted secrets), shard pins (`tenants.shard`) and the in-app history import (`import-inapp`) are managed by an admin CLI that writes to Postgres and the RabbitMQ management API. An admin HTTP API can follow if self-service is needed. Every admin action writes `audit_log`.

## 12. Security notes

- Every query includes `tenant_id` from the credential. Cross-tenant IDs return 404.
- Bodies are size-limited and decoded with unknown fields rejected on write endpoints.
- Logs record IDs, status, and latency. They do not record bodies, `variables`, tokens, or contact data.
