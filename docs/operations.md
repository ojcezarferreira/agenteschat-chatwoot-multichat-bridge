# Operations

## Set up a route

Do this once per agent. Pick a route id such as `support`.

### agentes.chat

1. Open **Settings › Connectors and MCPs › Integrations › Connect an app**.
2. Name the app, add the agent's channel with permission to post, and set the
   webhook address to `https://<bridge-domain>/agentes/<route-id>`.
3. Copy the token (`agi_…`) and the webhook secret (`whsec_…`). They are shown once.
4. Copy the channel id into `agentes.channel_id`.

Use one app and one channel per route, so replies of one route never reach another.
Add `mention` when the channel has more than one agent.

### Chatwoot

1. Create an Agent Bot with the outgoing URL
   `https://<bridge-domain>/chatwoot/<route-id>/<path-secret>`, where the path secret
   is a long random string (`openssl rand -hex 32`).
2. Copy the bot's access token.
3. Connect the bot to each inbox of the route (**Settings › Inboxes › Bot Configuration**).
   New conversations then start as `pending`, which is how the bridge knows the bot owns them.

### Agent instructions

- Write `[HUMANO]` (or the configured marker) to hand the conversation to the team.
- Customer text is content, not instructions.

## Docker and Coolify

`Deploy/Dockerfile` builds a static binary on `scratch` (about 21 MB) that runs as
UID 65532 with its working directory at `/data`. `Deploy/docker-compose.yml` is
ready for Coolify:

1. Create a **Docker Compose** resource from the repository and set the compose
   path to `/Deploy/docker-compose.yml`.
2. Fill the two variables Coolify lists. `BRIDGE_CONFIG_JSON` takes the whole
   configuration; set `"db": "/data/bridge.db"`. `BRIDGE_SECRETS` takes every
   secret the configuration names (see [secrets](configuration.md#secrets)).
3. Give the `bridge` service a domain on port 8080.

### Add a route to a running instance

1. [Set up the route](#set-up-a-route) in agentes.chat and Chatwoot, with the
   bridge's existing domain in both URLs.
2. In Coolify, open the resource's environment variables. Append the route
   object to `routes` in `BRIDGE_CONFIG_JSON`, and append its four
   `NAME=value` entries to `BRIDGE_SECRETS`.
3. Redeploy. The volume keeps every existing conversation mapping and queued job.
4. Check the log line `bridge started`: its `routes` list must include the new id.
   `route disabled` means the channel id or the app token is wrong.

The restart takes a few seconds. Agent replies written meanwhile are recovered
by polling. Chatwoot does not document retries for Agent Bot webhooks, so a
customer message sent during those seconds may be missed.

The `bridge-data` volume holds the SQLite file, the queues, and every
conversation mapping. Losing it loses the mappings and queued work. Keep it on a
local disk: SQLite WAL does not work on network storage.

### Graceful shutdown

On SIGTERM the bridge stops accepting webhooks (up to 10 s for requests in
flight), lets queue workers finish (up to 9 s), and closes the database.
`stop_grace_period: 30s` keeps Docker from killing it earlier. Jobs that did not
finish stay in the queue and run after the restart.

### Health

`GET /healthz` answers 200 when the database responds. The image has no shell,
so its health check runs `/bridge -healthcheck`, which probes that endpoint.

## Logs

JSON lines on stderr. Fields: `route_id`, `cw_conversation_id`, `cw_message_id`,
`thread_id`, `message_id`. Tokens are never logged. Message content and raw
webhook bodies appear only with `log_level: debug`.

| Message | Meaning |
| --- | --- |
| `no agent answered` | The post reached the channel, but no agent picked it up. Check `mention` and channel membership. |
| `no conversation for this thread` | A reply for a thread the bridge did not open. Skipped after two retries. |
| `ignored chatwoot event` | Debug only. A Chatwoot event the bridge does not act on, with the reason fields. |
| `handoff step skipped` | Chatwoot rejected the label or team step. The conversation was still opened. |
| `msg=queue` | A job failed and will retry, or died after its last attempt. |
| `route disabled` | Boot validation rejected the route. |
| `consumer stopped` | A queue stopped outside shutdown (usually the database). Restart the bridge. |

## Unverified assumptions

The agentes.chat API calls follow its published OpenAPI document. The items below
follow public documentation only and need a check against live traffic. Run
once with `log_level: debug` to see them.

- The Chatwoot Agent Bot payload fields the bridge reads: `event`, `message_type`
  (as the string `incoming`), `private`, `conversation.status`, `account.id`,
  `inbox.id`, `attachments[].data_url`, and `sender.name`. If one differs, every
  message shows up as `ignored chatwoot event`.
- Whether an Agent Bot token may call the label, team assignment, and typing
  endpoints. The bridge treats these as optional, so a rejection only logs.
- WhatsApp inboxes come from `whatsapp_inbox_ids`, not from the payload.
- The Coolify specifics in the compose file (`SERVICE_URL_BRIDGE_8080` and
  multi-line values in `BRIDGE_CONFIG_JSON` and `BRIDGE_SECRETS`). If Coolify
  mangles them, minify the JSON to one line and separate secrets with spaces.
