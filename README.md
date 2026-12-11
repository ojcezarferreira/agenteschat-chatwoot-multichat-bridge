# Chatwoot ↔ agentes.chat bridge

[![ci](https://github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/actions/workflows/ci.yml/badge.svg)](https://github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/actions/workflows/ci.yml)
![coverage 100%](https://img.shields.io/badge/coverage-100%25-brightgreen)
![dependencies 1](https://img.shields.io/badge/dependencies-1-blue)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

> [!WARNING]
> **Experimental.** This project has not yet carried production traffic. Its
> agentes.chat calls follow the published OpenAPI document. Some Chatwoot details
> come from public documentation and are not yet checked against live traffic;
> see [unverified assumptions](docs/operations.md#unverified-assumptions).
> Configuration and behavior may change without notice. Try it on a test inbox
> before you put customers on it.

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
# Every secret the configuration names, as NAME=value entries:
export BRIDGE_SECRETS="
CW_BOT_TOKEN_SUPPORT=...       # Chatwoot Agent Bot token
CW_PATH_SECRET_SUPPORT=...     # the <random-secret> from step 2
AGI_TOKEN_SUPPORT=agi_...      # agentes.chat app token
AGI_WHSEC_SUPPORT=whsec_...    # agentes.chat webhook secret
"
docker compose -f Deploy/docker-compose.yml up -d --build
```

Both webhooks must reach the bridge over HTTPS. The compose file publishes no
port, because Coolify routes traffic through its proxy. Elsewhere, add
`ports: ["8080:8080"]` and put a TLS proxy in front. Then write to your inbox:
the agent replies in seconds.

### Deploy on Coolify

Create a **Docker Compose** resource from this repository with the compose path
`/Deploy/docker-compose.yml`. Fill its two variables, `BRIDGE_CONFIG_JSON` and
`BRIDGE_SECRETS`, and give the `bridge` service a domain on port 8080. The compose file already sets the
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

### Many chats, many agents

One instance serves any number of routes. Each route links inboxes of one
Chatwoot account to one agentes.chat channel, and every route has its own app
token, webhook secret, and Agent Bot. This setup runs three agents for two
Chatwoot installations:

| Route | Chatwoot | Inboxes | Agent |
| --- | --- | --- | --- |
| `support` | `main`, account 1 | web chat 3, WhatsApp 7 | Support agent; hands off to team 2 |
| `sales` | `main`, account 1 | web chat 5 | Sales agent; hands off after 15 minutes |
| `acme-helpdesk` | `acme`, account 4 | email 1, WhatsApp 2 | `@helpdesk` in a shared channel, and team replies forwarded |

```json
{
  "db": "/data/bridge.db",
  "chatwoots": {
    "main": { "base_url": "https://chat.example.com" },
    "acme": { "base_url": "https://support.acme.example" }
  },
  "routes": [
    { "id": "support", "chatwoot": "main", "account_id": 1,
      "inbox_ids": [3, 7], "whatsapp_inbox_ids": [7],
      "bot_token_env": "CW_BOT_TOKEN_SUPPORT", "path_secret_env": "CW_PATH_SECRET_SUPPORT",
      "agentes": { "base_url": "https://agentes.chat", "channel_id": "<support channel>",
                   "token_env": "AGI_TOKEN_SUPPORT", "webhook_secret_env": "AGI_WHSEC_SUPPORT" },
      "handoff": { "team_id": 2, "label": "needs-human" } },

    { "id": "sales", "chatwoot": "main", "account_id": 1, "inbox_ids": [5],
      "bot_token_env": "CW_BOT_TOKEN_SALES", "path_secret_env": "CW_PATH_SECRET_SALES",
      "agentes": { "base_url": "https://agentes.chat", "channel_id": "<sales channel>",
                   "token_env": "AGI_TOKEN_SALES", "webhook_secret_env": "AGI_WHSEC_SALES" },
      "timeouts": { "handoff_after": "15m" } },

    { "id": "acme-helpdesk", "chatwoot": "acme", "account_id": 4,
      "inbox_ids": [1, 2], "whatsapp_inbox_ids": [2],
      "bot_token_env": "CW_BOT_TOKEN_ACME", "path_secret_env": "CW_PATH_SECRET_ACME",
      "agentes": { "base_url": "https://agentes.chat", "channel_id": "<shared channel>",
                   "token_env": "AGI_TOKEN_ACME", "webhook_secret_env": "AGI_WHSEC_ACME",
                   "mention": "@helpdesk", "agent_id": "<helpdesk agent id>" },
      "forward_people": true }
  ]
}
```

`BRIDGE_SECRETS` then holds twelve entries, four per route: `CW_BOT_TOKEN_*`,
`CW_PATH_SECRET_*`, `AGI_TOKEN_*`, and `AGI_WHSEC_*`. The full file is
[`Deploy/config.multi.example.json`](Deploy/config.multi.example.json). Each
route gets its own URLs:

| Route | Chatwoot Agent Bot URL | agentes.chat app webhook |
| --- | --- | --- |
| `support` | `https://bridge.example.com/chatwoot/support/<secret>` | `https://bridge.example.com/agentes/support` |
| `sales` | `https://bridge.example.com/chatwoot/sales/<secret>` | `https://bridge.example.com/agentes/sales` |
| `acme-helpdesk` | `https://bridge.example.com/chatwoot/acme-helpdesk/<secret>` | `https://bridge.example.com/agentes/acme-helpdesk` |

### Add chats and agents to a running Coolify instance

This example adds the `sales` agent to a bridge that already serves `support` at
`https://bridge.example.com`.

1. **agentes.chat.** Connect a new app with the sales agent's channel (permission
   to post). Set its webhook to `https://bridge.example.com/agentes/sales`, then
   copy the token, the webhook secret, and the channel id.
2. **Chatwoot.** Create an Agent Bot with the outgoing URL
   `https://bridge.example.com/chatwoot/sales/<secret>`, where `<secret>` comes from
   `openssl rand -hex 32`. Copy its token, and connect it to inbox 5.
3. **Coolify.** Open the bridge resource and go to **Environment Variables**.
   - In `BRIDGE_CONFIG_JSON`, append the `sales` route object to `routes`.
   - In `BRIDGE_SECRETS`, append the four new entries:

     ```
     CW_BOT_TOKEN_SALES=<bot token> CW_PATH_SECRET_SALES=<secret>
     AGI_TOKEN_SALES=agi_<token> AGI_WHSEC_SALES=whsec_<secret>
     ```
4. **Redeploy** the resource. The volume keeps every conversation and queued job.
5. **Check the logs.** The line `bridge started` must list
   `"routes":["sales","support"]`. If it says `route disabled`, the channel id or
   the app token is wrong. Write to inbox 5 to see the sales agent answer.

To add another inbox to an existing agent, add its id to that route's
`inbox_ids` and connect the same Agent Bot to the inbox in Chatwoot. No new
secrets are needed. To remove a route, delete it from both variables and
redeploy. The redeploy takes a few seconds; see
[adding a route](docs/operations.md#add-a-route-to-a-running-instance) for what
happens to messages during the restart.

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
