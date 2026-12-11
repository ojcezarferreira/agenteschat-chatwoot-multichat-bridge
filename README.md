# Chatwoot ↔ agentes.chat bridge

[![ci](https://github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/actions/workflows/ci.yml/badge.svg)](https://github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/actions/workflows/ci.yml)
![coverage 100%](https://img.shields.io/badge/coverage-100%25-brightgreen)
![dependencies 1](https://img.shields.io/badge/dependencies-1-blue)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

Put [agentes.chat](https://agentes.chat) AI agents in front of your
[Chatwoot](https://www.chatwoot.com) inboxes. Customers write on WhatsApp, web
chat, email, or any other Chatwoot channel. An agent answers. When the agent
needs a person, it hands the conversation to your team in Chatwoot.

One small Go binary serves many Chatwoot accounts, inboxes, and agents. It keeps
its state and its work queues in a single SQLite file, so nothing is lost when
it restarts.

```mermaid
sequenceDiagram
    participant C as Customer
    participant CW as Chatwoot
    participant B as Bridge
    participant A as agentes.chat
    C->>CW: "Hi, my invoice failed"
    CW->>B: Agent Bot webhook
    B->>A: POST /api/v1/messages (new thread)
    A-->>B: Signed webhook (trigger)
    B->>A: GET /api/v1/messages (new replies)
    B->>CW: Outgoing message
    CW->>C: "Let me check that for you…"
    Note over B,CW: Reply contains [HUMANO] → conversation opens for the team
```

## Features

- **Many agents, one instance.** A *route* links Chatwoot inboxes to one
  agentes.chat channel. Add a route for each agent.
- **Nothing lost.** Every step runs from a durable queue in SQLite. Retries
  respect `Retry-After`. Polling catches replies missed while webhooks were down.
- **Exactly one thread per conversation.** One worker per route keeps order, and
  idempotency keys stop Chatwoot retries from posting twice.
- **Human handoff.** The agent writes `[HUMANO]`. The bridge then opens the
  conversation, adds a label, assigns a team, and leaves a private note. If
  agentes.chat cannot be reached, the timeout still hands the customer to your team.
- **Timeouts.** It sends a waiting message after N minutes and hands off
  automatically after M minutes.
- **WhatsApp formatting.** Markdown bold and links are converted for WhatsApp inboxes.
- **Secure by default.** Standard Webhooks signatures are verified, Chatwoot URLs
  use per-route secrets compared in constant time, secrets come from the
  environment, and tokens never reach the logs.
- **Small and boring.** It uses the Go standard library plus one pure-Go SQLite
  driver, with no cgo. The `scratch` image is about 21 MB and runs as a non-root user.

## Quick start

You need Docker, a Chatwoot account with admin access, and an agentes.chat workspace.

**1. Connect an app in agentes.chat.** Go to Settings › Connectors and MCPs ›
Integrations › Connect an app. Give it your agent's channel with permission to
post. Set the webhook to `https://<your-bridge>/agentes/support`, then copy the
token and the webhook secret.

**2. Create an Agent Bot in Chatwoot.** Set its outgoing URL to
`https://<your-bridge>/chatwoot/support/<random-secret>` and copy its access
token. Then connect the bot to your inbox under Settings › Inboxes › Bot Configuration.

**3. Configure and run.** Copy [`Deploy/config.example.json`](Deploy/config.example.json),
fill in your URLs, ids, and channel, and start the bridge:

```sh
export BRIDGE_CONFIG_JSON="$(cat config.json)"
export CW_BOT_TOKEN_SUPPORT=...      # Chatwoot Agent Bot token
export CW_PATH_SECRET_SUPPORT=...    # the <random-secret> from step 2
export AGI_TOKEN_SUPPORT=agi_...     # agentes.chat app token
export AGI_WHSEC_SUPPORT=whsec_...   # agentes.chat webhook secret
docker compose -f Deploy/docker-compose.yml up -d --build
```

Both webhooks must reach the bridge over HTTPS. The compose file publishes no
port, because Coolify routes traffic through its proxy. Elsewhere, add
`ports: ["8080:8080"]` and put a TLS proxy in front. Then write to your inbox:
the agent replies in seconds.

### Deploy on Coolify

Create a **Docker Compose** resource from this repository with the compose path
`/Deploy/docker-compose.yml`. Fill the variables Coolify lists, and give the
`bridge` service a domain on port 8080. The compose file already sets the
persistent volume, the health check, and a 30-second graceful shutdown. See
[operations](docs/operations.md#docker-and-coolify) for the details.

### Run without Docker

```sh
go build -o bridge .
./bridge -config config.json      # or set BRIDGE_CONFIG_JSON
```

Go 1.27.x is required: the SQLite driver checks each new Go minor release before
it builds on it. No C compiler is needed.

## Configuration

A JSON document describes the routes. Secrets stay in environment variables,
and the document names them. Here is a minimal route:

```json
{
  "db": "/data/bridge.db",
  "chatwoots": { "main": { "base_url": "https://chat.example.com" } },
  "routes": [{
    "id": "support",
    "chatwoot": "main",
    "account_id": 1,
    "inbox_ids": [3],
    "bot_token_env": "CW_BOT_TOKEN_SUPPORT",
    "path_secret_env": "CW_PATH_SECRET_SUPPORT",
    "agentes": {
      "base_url": "https://agentes.chat",
      "token_env": "AGI_TOKEN_SUPPORT",
      "webhook_secret_env": "AGI_WHSEC_SUPPORT",
      "channel_id": "<channel uuid>"
    }
  }]
}
```

Every field, default, and the boot validation are described in
[configuration](docs/configuration.md).

## Endpoints

| Method | Path | Caller |
| --- | --- | --- |
| `POST` | `/chatwoot/{route_id}/{path_secret}` | Chatwoot Agent Bot |
| `POST` | `/agentes/{route_id}` | agentes.chat integration app webhook |
| `GET` | `/healthz` | Health checks: `200` when the database responds |

## How it works

The webhook handlers only validate and enqueue, then answer at once. Queue
workers do the remote calls, and failures retry with backoff. The agentes.chat
webhook is only a signed trigger: it wakes the route's poller, which reads new
replies through the documented `GET /api/v1/messages` API. The same poller also
runs every 30 seconds as a safety net, and each reply is queued once by
message id. The full contracts are in [bridge contracts](docs/bridge.md), and the
package layout is in [architecture](docs/architecture.md).

**Limits.** SQLite means one instance per database file. You scale by adding
routes, not replicas. Delivery is at least once, so a crash in the instant
between sending a reply and recording it can repeat that one reply.

## Development

This project is developed **test first** and keeps **100% statement coverage**.

```sh
./scripts/check    # gofmt, go vet, race tests, 100% coverage gate
```

Read [AGENTS.md](AGENTS.md) for the rules, which apply to humans and to coding
agents, and [testing](docs/testing.md) for the test style. The
[documentation index](docs/README.md) maps tasks to guides.

## License

[MIT](LICENSE) © Cezar Ferreira
