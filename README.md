# go-notification-service

Centralized, multi-tenant notification platform in Go. It delivers email, SMS, push and realtime (WebSocket) notifications for many applications, so business apps only submit a request over HTTP or RabbitMQ and never touch providers.

**Status: design phase. Docs are drafts pending approval. No application code yet.**

## Design

| Doc | Contents |
|---|---|
| [architecture.md](docs/architecture.md) | Components, data flow, deployment, risks, open questions |
| [technical-specification.md](docs/technical-specification.md) | Requirements, security, reliability, load tests |
| [event-contracts.md](docs/event-contracts.md) | RabbitMQ topology, routing keys, event payloads |
| [database-schema.md](docs/database-schema.md) | Tables, constraints, state machines, retention |
| [realtime-specification.md](docs/realtime-specification.md) | WebSocket protocol, presence, replay, SignalR migration |
| [api-specification.md](docs/api-specification.md) | HTTP endpoints, auth, errors |
| [implementation-roadmap.md](docs/implementation-roadmap.md) | 14 phases with acceptance criteria |
| [architecture-decisions.md](docs/architecture-decisions.md) | ADRs with alternatives |

## Shape

- Modular monolith: one Go module, five binaries (`api`, `consumer`, `worker`, `scheduler`, `realtime`) sharing `internal/` packages.
- PostgreSQL is the source of truth, RabbitMQ carries work, Redis holds presence and routing only.
- At-least-once processing with transactional outbox, inbox and idempotency keys. No exactly-once claim.
- Priorities (`high`, `normal`, `bulk`) use separate queues, and `normal`/`bulk` are sharded by tenant for fair sharing.

Open questions that block implementation are listed in `docs/architecture.md` (section 11).