# Configuration

The bridge reads one JSON document and takes every secret from the environment.

- `BRIDGE_CONFIG_JSON` holds the whole document inline. When set, it wins.
- Otherwise `-config` (default: env `BRIDGE_CONFIG`, then `config.json`) names a file.

Unknown fields are errors. [`Deploy/config.example.json`](../Deploy/config.example.json)
shows one route with every field, and
[`Deploy/config.multi.example.json`](../Deploy/config.multi.example.json) shows
three routes across two Chatwoot installations. A test keeps both loadable.

## Secrets

The configuration names each secret with a `*_env` field. The bridge looks each
name up in two places, in this order:

1. `BRIDGE_SECRETS`: `NAME=value` entries separated by spaces or newlines, for
   example `CW_BOT_TOKEN_SUPPORT=abc AGI_TOKEN_SUPPORT=agi_x`. The value is
   everything after the first `=`, so base64 padding is fine. A malformed entry
   stops the bridge with an error that names its position, never its content.
2. An environment variable with that name.

Use `BRIDGE_SECRETS` in deployments where adding a variable means editing the
deployment file, such as the Coolify compose file.

## Top level

| Field | Default | Meaning |
| --- | --- | --- |
| `listen` | `:8080` | HTTP listen address. |
| `db` | `bridge.db` | SQLite file. In the image use `/data/bridge.db` on the persistent volume. |
| `log_level` | `info` | `debug`, `info`, `warn`, or `error`. `debug` logs message content and raw webhook bodies. |
| `poll_interval` | `30s` | Go duration between polls of each route. Must be positive. |
| `chatwoots` | – | Map of Chatwoot installations: `{"name": {"base_url": "https://…"}}`. |
| `routes` | – | At least one route. |

## Route

| Field | Required | Meaning |
| --- | --- | --- |
| `id` | yes | `^[a-z0-9][a-z0-9-]{0,62}$`. Used in URLs and queue names. Unique. |
| `chatwoot` | yes | Key into `chatwoots`. |
| `account_id` | yes | Chatwoot account id. |
| `inbox_ids` | yes | Inboxes this route serves. An inbox belongs to one route only. |
| `whatsapp_inbox_ids` | no | Subset of `inbox_ids` that get WhatsApp Markdown conversion. |
| `bot_token_env` | yes | Env var with the Agent Bot `api_access_token`. |
| `path_secret_env` | yes | Env var with the random secret in the Agent Bot URL. |
| `agentes.base_url` | yes | Usually `https://agentes.chat`. |
| `agentes.token_env` | yes | Env var with the integration app token (`agi_…`). |
| `agentes.webhook_secret_env` | yes | Env var with the app's webhook secret (`whsec_…`). |
| `agentes.channel_id` | yes | Channel the app posts to. Boot validation requires `can_post`. |
| `agentes.mention` | no | Prefix such as `@support` when the channel has several agents. |
| `agentes.agent_id` | no | Accept replies from this agent only. |
| `forward_people` | no | Also deliver team members' replies written in the thread. |
| `handoff.marker` | no | Default `[HUMANO]`. Text the agent writes to hand off. |
| `handoff.team_id` | no | Chatwoot team to assign on handoff. `0` skips. |
| `handoff.label` | no | Label to add on handoff. Empty skips. |
| `handoff.note` | no | Private note posted on handoff. Has an English default. |
| `timeouts.nudge_after` | no | Duration before `nudge_text` is sent. `0` or empty text disables. |
| `timeouts.nudge_text` | no | The waiting message. |
| `timeouts.handoff_after` | no | Duration before an automatic handoff. `0` disables. |

Every secret a route names must resolve to a non-empty value, or the bridge refuses to start.

## Boot validation

For each route the bridge calls `GET /api/v1/channels` with the app token.

- The channel is missing, cannot post, or the token is rejected (4xx): the route is
  disabled and an error is logged.
- agentes.chat is unreachable or answers 5xx: the route stays enabled and a
  warning is logged, so a network blip does not disable it until restart.
- No route is left: the process exits with code 1.
