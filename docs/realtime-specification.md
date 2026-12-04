# Realtime Specification

Status: DRAFT. Current SignalR hub design, client library, and connection counts are unverified **[A]**.

## 1. Architecture

- Binary: `realtime`. Endpoint: `wss://notifications.example.com/v1/realtime`.
- Library: `coder/websocket` (ADR-007).
- Each gateway instance keeps an in-memory hub: connection ID to connection, user to connections. Each connection has a bounded send buffer and a writer goroutine. A slow client whose buffer fills is disconnected (close code 1008 with reason `slow_consumer`), not allowed to block others.
- Redis holds only live routing and presence state:
  - `rt:{tenant}:{app}:conn:{user}`: sorted set. Member = `connectionId|instanceId|deviceId`, score = last heartbeat (unix seconds). A heartbeat updates only that member's score. Readers ignore members older than 90 s and prune them. The key expires after 24 h of inactivity. (A plain hash with one TTL would let a live device keep a crashed device's entry alive.)
  - Presence is derived: a user is online in an application while at least one member of that set is fresh. Presence is per application, so one application never learns that a user is online in another.
  - `rt:inst:{instanceId}`: Pub/Sub channel per instance for forwarded messages.
- Postgres holds everything that must survive: `inapp_notifications` (content, sequence, ack and read timestamps), delivery state.

### Delivery path (channel `realtime`)

1. Dispatcher creates a delivery for `realtime` and enqueues `dispatch.realtime.{priority}`.
2. A `realtime` instance consumes the message. In one transaction it takes the next sequence for the user and application, inserts `inapp_notifications`, and sets the delivery `Accepted`. (This clarifies `architecture.md` section 4.4: the realtime binary consumes the realtime queues. Channel workers do not.)
3. After commit it looks up the user's connections in Redis. Local connections get the message directly. Remote ones get a Pub/Sub message on `rt:inst:{instanceId}`.
4. If the user has no connection, nothing else happens. The row waits for replay.
5. The client acks. The gateway sets `acknowledged_at`, moves the delivery to `Delivered`, and publishes `delivery.delivered` through the outbox.

Steps 3 and 4 are best effort by design. Correctness comes from step 2 plus replay.

## 2. Definitions

| Term | Meaning | Where recorded |
|---|---|---|
| Accepted | Platform stored the notification durably | `notifications.state`, `inapp_notifications` row |
| Delivered (realtime) | A client acknowledged receipt | `acknowledged_at`, delivery `Delivered` |
| Acknowledged | Same event as realtime Delivered: client protocol `ack` | `acknowledged_at` |
| Read | User opened or marked it read | `read_at` |

A successful WebSocket write is not recorded as delivery. It is an attempt-level metric (`realtime_sends_total`) only, because TCP accepting bytes does not mean the client processed them.

## 3. Authentication

1. The business backend calls `POST /v1/realtime/tokens` with application credentials and body `{ "userId": "u-5521", "deviceId": "web-3f9a", "groups": ["team-7"] }`.
2. Response: `{ "token": "<signed>", "expiresAt": "...", "url": "wss://.../v1/realtime" }`. Lifetime 60 s. Claims: `tid`, `aid`, `sub` (user), `did`, `groups`, `jti`, `exp`. Signed HS256 with a key from a Docker secret. The header `kid` selects the key during rotation (ADR-017).
3. The browser opens the socket. The server checks the `Origin` header against `applications.allowed_origins` before upgrading. If the origin is not allowed, it replies 403.
4. The first client message must be `auth` within 5 s, carrying the token. (The token is not placed in the URL, to keep it out of access logs.) The server verifies the signature and expiry, and consumes the `jti` in Redis with `SET NX` (single use).
5. On success the server replies `auth.ok`. On failure it replies `error` and closes with code 4401.

Long-lived sessions: a connection may outlive its token, but not for long. The server closes it with `session_expired` (close 4402) after a maximum session age of 1 hour (±10% jitter). The client reconnects with a fresh token from its own backend, which is also where revocation takes effect. Revoking a user or credentials additionally publishes a Redis `revoke` message so gateways close matching connections at once. Pub/Sub can miss that message, so the session age is what bounds the exposure.

Group membership comes only from signed token claims. A client cannot join a group by message.

## 4. Protocol v1

All frames are JSON text. Binary frames are rejected. Maximum frame size 16 KiB.

Envelope:

```json
{ "v": 1, "type": "<type>", "id": "<message id>", "ts": "2026-12-04T09:15:02Z", "data": {} }
```

- `v` is the protocol version. The server selects behavior from the subprotocol `notif.v1` offered by the client. An unsupported version gets `error` code `unsupported_version` and close 4400.
- `id` is a UUID for client-originated frames (for correlating `error` responses) and the notification's own ID for `notification` frames.
- Unknown `type`: ignored with an `error` frame (code `unknown_type`), connection stays open. Unknown fields are ignored.

### 4.1 Authentication

Client:
```json
{ "v": 1, "type": "auth", "id": "7d2c...", "data": { "token": "eyJ...", "lastSeq": 1041 } }
```
Server:
```json
{ "v": 1, "type": "auth.ok", "id": "7d2c...", "ts": "2026-12-04T09:10:00Z",
  "data": { "connectionId": "c-91a", "heartbeatSec": 25, "serverTime": "2026-12-04T09:10:00Z", "unread": 3 } }
```
`lastSeq` is optional. If present, the server starts replay right after `auth.ok` (section 6).

### 4.2 Notification delivery

Server:
```json
{ "v": 1, "type": "notification", "id": "0190a1d2-8888-7000-8000-000000000001", "ts": "2026-12-04T09:15:01Z",
  "data": { "seq": 1042, "title": "Order shipped", "body": "Order 1042 is on its way", "category": "orders",
            "payload": { "orderId": "1042" }, "replayed": false, "expiresAt": "2026-12-05T09:15:00Z" } }
```

### 4.3 Acknowledgement

Client:
```json
{ "v": 1, "type": "ack", "id": "b1c...", "data": { "notificationId": "0190a1d2-8888-7000-8000-000000000001", "seq": 1042 } }
```
Server confirms: `{ "type": "ack.ok", "data": { "notificationId": "..." } }`. Acks are idempotent. A repeat ack returns `ack.ok` and changes nothing.

The client acks after it has processed the message (stored it or rendered it), not on socket receipt.

### 4.4 Heartbeat

Client sends every `heartbeatSec` (25 s):
```json
{ "v": 1, "type": "ping", "id": "p-1", "data": {} }
```
Server replies `{ "type": "pong", "id": "p-1", "data": { "serverTime": "...", "latestSeq": 1042 } }`. `latestSeq` is the newest sequence for this user and application, so the client can detect a lost last message. Each ping updates this connection's heartbeat score in Redis. The server also sends WebSocket protocol pings. If neither frame arrives for 60 s, the server closes the connection.

### 4.5 Presence

Clients may subscribe to presence only for users the token allows (default: itself, and users in its groups if the application enabled it).

Server:
```json
{ "v": 1, "type": "presence", "id": "e-77", "ts": "2026-12-04T09:10:00Z",
  "data": { "userId": "u-8001", "status": "online" } }
```
Subscribe with `{ "v": 1, "type": "presence.subscribe", "id": "e-1", "data": { "userIds": ["u-8001"] } }`. The server answers `presence.subscribe.ok`, or `error` `forbidden` for users the token does not allow, then sends the current status of each user followed by changes. `presence.unsubscribe` stops it.

Presence is also published to `notification.realtime` as `realtime.presence.{applicationId}` (best effort, not through the outbox). Going offline is delayed by a 10 s grace period.

### 4.6 Read status

Client:
```json
{ "v": 1, "type": "read", "id": "r-5", "data": { "notificationIds": ["0190a1d2-8888-7000-8000-000000000001"] } }
```
Or mark everything up to a sequence: `{ "data": { "upToSeq": 1042 } }`.

Server confirms to the sender (`read.ok`) and sends `read.sync` to the user's other connections so every device updates:
```json
{ "v": 1, "type": "read.sync", "id": "s-9", "data": { "notificationIds": ["..."], "readAt": "2026-12-04T09:20:00Z" } }
```

### 4.7 Replay request

Client: `{ "type": "replay", "id": "q-1", "data": { "afterSeq": 1041, "limit": 100, "unreadOnly": false } }`.
Server sends `notification` frames with `replayed: true` in sequence order, then `{ "type": "replay.done", "data": { "lastSeq": 1042, "hasMore": false } }`. `lastSeq` is the highest sequence the server examined, expired rows included, and the client adopts it as its cursor. `unreadOnly: true` returns only unread rows.

### 4.8 Errors

```json
{ "v": 1, "type": "error", "id": "b1c...", "ts": "2026-12-04T09:15:03Z",
  "data": { "code": "invalid_message", "message": "ack requires notificationId", "retryable": false } }
```

| Code | Meaning | Close code |
|---|---|---|
| `unauthenticated` | Frame before `auth` or token invalid | 4401 |
| `forbidden` | Not allowed for this user or group | none |
| `invalid_message` | Schema or size violation | none (1008 after repeated) |
| `rate_limited` | Too many frames | none (1008 if persistent) |
| `unsupported_version` | Unknown protocol version | 4400 |
| `slow_consumer` | Send buffer full | 1008 |
| `server_shutdown` | Graceful restart | 1012 |
| `session_expired` | Maximum session age reached. Reconnect with a fresh token | 4402 |

## 5. Presence, multi-device, ordering

- **Multiple devices:** every connection of the user receives each message. An ack from any device sets `Delivered` (first ack wins). `read.sync` keeps devices consistent. Messages are not duplicated in storage.
- **Presence:** online (per application) while at least one member of the user's sorted set has a fresh heartbeat score. A crashed instance's members stop updating and are ignored after 90 s, so presence can lag by up to that time after a hard crash. A second live device does not keep them alive, because each member has its own score. Graceful shutdown removes the instance's members immediately.
- **Ordering:** `seq` is assigned per `(tenant, application, user)` inside the database transaction, so it is contiguous at assignment. Live delivery from several instances can arrive out of order in rare cases. Expired or deleted rows leave gaps a client can see, so `seq` is a cursor, not a contiguity guarantee. The client keeps `lastSeq`. If a live frame arrives with `seq > lastSeq + 1`, it waits briefly (for example 2 s) and sends `replay` from `lastSeq`. `replay.done.lastSeq` is authoritative and the client adopts it, so gaps left by expired rows do not cause endless replays. `pong.latestSeq` exposes a lost last message: if it exceeds `lastSeq` after a short grace, the client replays. Order across different users or categories is not guaranteed.
- **Duplicates:** the client deduplicates by notification `id`. Duplicates can occur from live delivery plus replay. The client must handle them. The server's own ack handling is idempotent.

## 6. Reconnect and replay

1. Connection drops. The client reconnects with exponential backoff and full jitter (base 1 s, cap 30 s).
2. The client gets a new token from its backend and sends `auth` with `lastSeq` from local storage.
3. After `auth.ok` the server streams every `inapp_notifications` row with `seq > lastSeq` that is unexpired, in batches (default 100), ending with `replay.done`.
4. The client acks each message as usual. Unacked messages simply replay again next time.
5. If the client has no local state (new device), it calls `replay` with `afterSeq: 0` and `unreadOnly: true`. The REST in-app endpoints (`api-specification.md`) are for application backends only, because browsers hold no application credentials.

## 7. Group and tenant broadcast

- Group send: the application submits a notification with `audience` (`{ "groupId": "team-7" }` or `{ "userIds": [...] }`). Membership is stored in `group_members`, which the application keeps current through `PUT /v1/groups/{groupId}/members`. Channels are limited to `realtime` and `push`. The dispatcher expands the audience into one child notification per user (ADR-015), in batches, on the `bulk` queue by default.
- Tenant-wide: send to the conventional group `all`. The platform only knows users the application has put into a group, so the application owns that list.
- Each child has its own delivery and its own `inapp_notifications` row. This is simple and gives correct read, ack and replay state per user, but costs rows. Limit: 10,000 recipients per broadcast at launch. Larger audiences need a separate design (shared message plus per-user cursor), noted as future work.
- A group name in a token claim only restricts which presence topics the connection may subscribe to. It does not decide who receives a broadcast.

## 8. Graceful shutdown

1. Instance marks itself draining (readiness fails, no new upgrades).
2. It stops consuming `dispatch.realtime.*`.
3. It sends each connection `error` with code `server_shutdown` and closes with 1012. Redis connection keys for the instance are deleted.
4. Clients reconnect with jitter and replay from `lastSeq`. A rolling deploy staggers instance restarts (one at a time with a pause) to avoid a reconnect storm.

## 9. Limits (defaults, configurable)

Max connections per user 10, per tenant 20,000 **[A]**, per IP 50. Auth timeout 5 s. Frame size 16 KiB. Client frames per second per connection 10. Send buffer 256 messages. Maximum session age 1 hour (±10% jitter).

## 10. Frontend migration from SignalR

Steps (extends the brief):

1. **Build Go gateway** to this protocol. Add a small frontend adapter exposing the same internal interface the app already uses for SignalR events, so UI code does not change.
2. **Token endpoint** in the .NET backend wrapping `POST /v1/realtime/tokens`.
3. **Routing flag** per tenant, plus a stable percentage of users inside the tenant (`realtimeTransport: signalr | go`; a user's bucket is a hash of `userId`). The flag is never per client version: a user with two devices on different versions would lose one of them. A client that cannot speak WebSocket must be upgraded before its tenant reaches a stage. The .NET side reads the flag from configuration or a table when it submits a notification. Exactly one transport is chosen per user at send time, so a notification is never sent on both (ADR-011).
   - **History import:** before the pilot, import existing in-app notifications and read state into `inapp_notifications` with the admin CLI (`import-inapp`), assigning sequence numbers in creation order. Otherwise users lose their history and unread counts at cutover.
4. **Shadow phase:** the frontend connects to both transports but only the flagged one delivers. The other stays connected and silent, to compare connection stability.
5. **Pilot:** switch one internal tenant to `go`. Watch active connections, connection failures, delivery latency, ack latency, replay counts, and error rates against SignalR baselines.
6. **Gradual rollout** in stages (for example 5%, 25%, 100% of users within a tenant). Roll back by flipping the flag. Messages sent during the switch are covered by replay because they are stored as inapp rows when sent via Go. Messages sent via SignalR before the flip are already delivered or lost as before.
7. **Cutover:** all tenants on `go`. Keep SignalR deployed but idle for one release cycle.
8. **Remove SignalR** hub, client package, and infrastructure (including any backplane).

Exit criteria for each stage: connection success rate and ack latency within agreed thresholds of the SignalR baseline, no duplicate complaints, replay tested with forced disconnects.
