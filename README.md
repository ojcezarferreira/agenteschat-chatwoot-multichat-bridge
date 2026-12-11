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

## Get started

This guide deploys the bridge on Coolify and connects one agentes.chat agent to
one Chatwoot inbox. It takes about 15 minutes.

**You need:** a Coolify server, a domain for the bridge (this guide uses
`bridge.example.com`), admin access to a Chatwoot account, and an agentes.chat
workspace whose agent sits in a channel.

### 1. Pick a route id and a path secret

A *route* is one agent serving one or more inboxes. This guide calls it `support`.
Generate a random path secret for the Chatwoot URL and keep it:

```sh
openssl rand -hex 32
```

### 2. Connect an app in agentes.chat

1. Open **Settings › Connectors and MCPs › Integrations › Connect an app**.
2. Name it, and add your agent's channel with permission to post.
3. Set the webhook address to `https://bridge.example.com/agentes/support`.
4. Copy the **token** (`agi_…`), the **webhook secret** (`whsec_…`), and the
   **channel id**. The token and the secret are shown only once.

### 3. Create an Agent Bot in Chatwoot

1. Open **Settings › Bots › Add bot**.
2. Set the webhook URL to `https://bridge.example.com/chatwoot/support/<path secret>`.
3. Copy the bot's **access token**.
4. Note your **account id** and **inbox id**. Both appear in the Chatwoot URL:
   `/app/accounts/<account id>/settings/inboxes/<inbox id>`.

Do not connect the bot to the inbox yet. That is the last step, once the bridge runs.

### 4. Deploy on Coolify

1. Create a new resource from the public repository
   `https://github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge`,
   branch `main`.
2. Choose the **Docker Compose** build pack, and set the compose file to
   `/Deploy/docker-compose.yml`.
3. Set the domain of the `bridge` service to `https://bridge.example.com:8080`.
   The `:8080` tells Coolify which container port to route to.
4. In **Environment Variables**, set `BRIDGE_CONFIG_JSON` with your Chatwoot URL,
   account id, inbox id, and channel id:

   ```json
   {
     "db": "/data/bridge.db",
     "chatwoots": {
       "main": { "base_url": "https://chat.example.com" }
     },
     "routes": [
       {
         "id": "support",
         "chatwoot": "main",
         "account_id": 1,
         "inbox_ids": [3],
         "bot_token_env": "CW_BOT_TOKEN_SUPPORT",
         "path_secret_env": "CW_PATH_SECRET_SUPPORT",
         "agentes": {
           "base_url": "https://agentes.chat",
           "channel_id": "<channel id>",
           "token_env": "AGI_TOKEN_SUPPORT",
           "webhook_secret_env": "AGI_WHSEC_SUPPORT"
         }
       }
     ]
   }
   ```

5. Set `BRIDGE_SECRETS` with the four secrets. The names match the `*_env`
   fields above:

   ```
   CW_BOT_TOKEN_SUPPORT=<Chatwoot bot access token>
   CW_PATH_SECRET_SUPPORT=<path secret from step 1>
   AGI_TOKEN_SUPPORT=agi_<agentes.chat token>
   AGI_WHSEC_SUPPORT=whsec_<agentes.chat webhook secret>
   ```

6. Click **Deploy**.

### 5. Check that it runs

- `https://bridge.example.com/healthz` answers `ok`.
- The logs show `bridge started` with `"routes":["support"]`.
- If they show `route disabled` instead, the channel id or the agentes.chat
  token is wrong. Fix the variable and redeploy.

### 6. Connect the bot to the inbox

In Chatwoot, open **Settings › Inboxes ›** your inbox **› Bot Configuration**,
select the bot from step 3, and save. New conversations now start with the bot.

Write to the inbox. The agent answers in seconds. When the agent writes
`[HUMANO]`, the conversation opens for your team and the bot stops answering it.

Next steps: add [timeouts and handoff options](docs/configuration.md#route), or
[more agents](#many-chats-many-agents).

### Run elsewhere

The same compose file runs on any Docker host. It publishes no port, because
Coolify routes traffic through its proxy. Add `ports: ["8080:8080"]` and put a
TLS proxy in front, because both webhooks need HTTPS.

```sh
export BRIDGE_CONFIG_JSON="$(cat config.json)"
export BRIDGE_SECRETS="$(cat secrets.env)"   # the NAME=value lines from step 4
docker compose -f Deploy/docker-compose.yml up -d --build
```

Without Docker, build and run the binary:

```sh
go build -o bridge .
./bridge -config config.json
```

Go 1.27.x is required, because the SQLite driver checks each new Go minor
release before it builds on it. No C compiler is needed.

## Configuration

A JSON document describes the routes. The [get started](#4-deploy-on-coolify)
example is a complete minimal configuration. Secrets never go in the document:
it only names them, and `BRIDGE_SECRETS` or the environment holds their values.
Every field, default, and the boot validation are described in
[configuration](docs/configuration.md).

### Many chats, many agents

One instance serves any number of routes. Each route links inboxes of one
Chatwoot account to one agentes.chat channel. Every route has its own Agent
Bot, app token, and webhook secret. This setup runs three agents for two
Chatwoot installations:

| Route | Chatwoot | Inboxes | Agent |
| --- | --- | --- | --- |
| `support` | `main`, account 1 | web chat 3, WhatsApp 7 | Support agent; hands off to team 2 |
| `sales` | `main`, account 1 | web chat 5 | Sales agent; hands off after 15 minutes |
| `acme-helpdesk` | `acme`, account 4 | email 1, WhatsApp 2 | `@helpdesk` in a shared channel; team replies forwarded |

The document lists both Chatwoot installations once, then one object per route:

```json
{
  "db": "/data/bridge.db",
  "chatwoots": {
    "main": { "base_url": "https://chat.example.com" },
    "acme": { "base_url": "https://support.acme.example" }
  },
  "routes": [
    { "id": "support", "...": "see below" },
    { "id": "sales", "...": "see below" },
    { "id": "acme-helpdesk", "...": "see below" }
  ]
}
```

<details>
<summary><code>support</code>: web chat and WhatsApp, hands off to a team</summary>

```json
{
  "id": "support",
  "chatwoot": "main",
  "account_id": 1,
  "inbox_ids": [3, 7],
  "whatsapp_inbox_ids": [7],
  "bot_token_env": "CW_BOT_TOKEN_SUPPORT",
  "path_secret_env": "CW_PATH_SECRET_SUPPORT",
  "agentes": {
    "base_url": "https://agentes.chat",
    "channel_id": "<support channel id>",
    "token_env": "AGI_TOKEN_SUPPORT",
    "webhook_secret_env": "AGI_WHSEC_SUPPORT"
  },
  "handoff": {
    "team_id": 2,
    "label": "needs-human"
  }
}
```

</details>

<details>
<summary><code>sales</code>: one web chat, automatic handoff after 15 minutes</summary>

```json
{
  "id": "sales",
  "chatwoot": "main",
  "account_id": 1,
  "inbox_ids": [5],
  "bot_token_env": "CW_BOT_TOKEN_SALES",
  "path_secret_env": "CW_PATH_SECRET_SALES",
  "agentes": {
    "base_url": "https://agentes.chat",
    "channel_id": "<sales channel id>",
    "token_env": "AGI_TOKEN_SALES",
    "webhook_secret_env": "AGI_WHSEC_SALES"
  },
  "timeouts": {
    "handoff_after": "15m"
  }
}
```

</details>

<details>
<summary><code>acme-helpdesk</code>: another Chatwoot, a channel shared by several agents</summary>

```json
{
  "id": "acme-helpdesk",
  "chatwoot": "acme",
  "account_id": 4,
  "inbox_ids": [1, 2],
  "whatsapp_inbox_ids": [2],
  "bot_token_env": "CW_BOT_TOKEN_ACME",
  "path_secret_env": "CW_PATH_SECRET_ACME",
  "agentes": {
    "base_url": "https://agentes.chat",
    "channel_id": "<shared channel id>",
    "token_env": "AGI_TOKEN_ACME",
    "webhook_secret_env": "AGI_WHSEC_ACME",
    "mention": "@helpdesk",
    "agent_id": "<helpdesk agent id>"
  },
  "forward_people": true
}
```

</details>

`BRIDGE_SECRETS` holds four entries per route, twelve in all:

```
CW_BOT_TOKEN_SUPPORT=…   CW_PATH_SECRET_SUPPORT=…   AGI_TOKEN_SUPPORT=…   AGI_WHSEC_SUPPORT=…
CW_BOT_TOKEN_SALES=…     CW_PATH_SECRET_SALES=…     AGI_TOKEN_SALES=…     AGI_WHSEC_SALES=…
CW_BOT_TOKEN_ACME=…      CW_PATH_SECRET_ACME=…      AGI_TOKEN_ACME=…      AGI_WHSEC_ACME=…
```

Each route gets its own URLs:

| Route | Chatwoot Agent Bot URL | agentes.chat app webhook |
| --- | --- | --- |
| `support` | `https://bridge.example.com/chatwoot/support/<secret>` | `https://bridge.example.com/agentes/support` |
| `sales` | `https://bridge.example.com/chatwoot/sales/<secret>` | `https://bridge.example.com/agentes/sales` |
| `acme-helpdesk` | `https://bridge.example.com/chatwoot/acme-helpdesk/<secret>` | `https://bridge.example.com/agentes/acme-helpdesk` |

The complete file is [`Deploy/config.multi.example.json`](Deploy/config.multi.example.json).

### Add chats and agents to a running Coolify instance

This example adds the `sales` agent to a bridge that already serves `support`.

1. Do [step 2](#2-connect-an-app-in-agenteschat) and
   [step 3](#3-create-an-agent-bot-in-chatwoot) of the get started guide with
   the route id `sales` and a new path secret.
2. In Coolify, open the bridge resource's **Environment Variables**:
   - In `BRIDGE_CONFIG_JSON`, add the [`sales` route object](#many-chats-many-agents)
     to the `routes` list.
   - In `BRIDGE_SECRETS`, add its four entries:

     ```
     CW_BOT_TOKEN_SALES=<bot token>
     CW_PATH_SECRET_SALES=<path secret>
     AGI_TOKEN_SALES=agi_<token>
     AGI_WHSEC_SALES=whsec_<secret>
     ```
3. **Redeploy.** The volume keeps every conversation and queued job.
4. Check that the `bridge started` log line lists `"routes":["sales","support"]`.
5. Connect the new bot to inbox 5 ([step 6](#6-connect-the-bot-to-the-inbox)).

To add an inbox to an existing agent, add its id to that route's `inbox_ids`,
redeploy, and connect the same bot to the inbox. No new secrets are needed. To
remove a route, delete it from both variables and redeploy. The restart takes a
few seconds; [adding a route](docs/operations.md#add-a-route-to-a-running-instance)
explains what happens to messages meanwhile.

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
