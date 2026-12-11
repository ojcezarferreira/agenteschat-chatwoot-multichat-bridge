# Architecture

One static Go binary, one SQLite file, no other services.

## Packages

| Package | Owns |
| --- | --- |
| `main.go` | Signal handling; calls `app.Run`. Excluded from coverage (one line of wiring). |
| `internal/app` | Flags, configuration loading, logger, HTTP server, graceful shutdown, `-healthcheck`. |
| `internal/config` | JSON parsing, defaults, validation, secret resolution from the environment. |
| `internal/store` | The SQLite schema, queries, and durable queues. The only importer of `github.com/liustack/sqlite`. |
| `internal/remote` | JSON over HTTP and `StatusError` for non-2xx answers. |
| `internal/chatwoot` | Agent Bot event type and the Chatwoot API client. |
| `internal/agentes` | agentes.chat API client, Standard Webhooks verification, tolerant webhook parsing. |
| `internal/bridge` | The domain: webhook handlers, queue handlers, polling, timers, handoff, formatting. |

Dependencies point downward: `app` → `bridge` → `store`, `chatwoot`, `agentes` → `remote`.
`bridge` holds concrete clients, not interfaces; tests use real `httptest` servers.

## Data flow

```
Chatwoot ──POST /chatwoot/{route}/{secret}──▶ queue in:{route} ──▶ agentes.chat POST /api/v1/messages
agentes.chat ──POST /agentes/{route}──▶ wake poller ──GET /api/v1/messages──▶ queue out:{route} ─▶ Chatwoot
                                         (also every poll_interval)        (deduplicated by message id)
                                             queue timers ──────▶ nudge or handoff
```

HTTP handlers only validate and enqueue, so Chatwoot and agentes.chat get an
answer in milliseconds. The queues live in the SQLite file, so a crash, deploy,
or outage resumes work instead of losing it. See [bridge contracts](bridge.md).

## Scaling model

SQLite means one instance per database file. Scale by adding routes: each route
has its own two queues with one worker each, which keeps message order inside
a route and stops one failing Chatwoot or agentes.chat app from stalling the
others. When a route outgrows one worker, split its inboxes across routes.

## Storage

| Table | Purpose |
| --- | --- |
| `conversations` | `(route_id, cw_conversation_id)` → `thread_id` and inbox. Unique per `(route_id, thread_id)`. |
| `waits` | `(route_id, cw_conversation_id)` → time of the first unanswered customer message (ms). Drives the timers. |
| `cursors` | Last agentes.chat message id the poller read, per route. |
| `_liustack_queue*` | The driver's queue tables. Messages, retries, dedup keys, and dead messages. |
