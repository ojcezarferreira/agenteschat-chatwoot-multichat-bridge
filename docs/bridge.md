# Bridge contracts

The authoritative behavior of `internal/bridge`. A **route** links Chatwoot
inboxes of one account to one agentes.chat channel and one integration app.
A Chatwoot conversation maps 1:1 to an agentes.chat thread.

## Delivery guarantees

Every step runs from a durable queue in the SQLite file and is delivered
**at least once**.

| Queue | Workers | Job |
| --- | --- | --- |
| `in:{route}` | 1 | Post one customer message to agentes.chat. |
| `out:{route}` | 1 | Deliver one reply to Chatwoot. |
| `timers` | 4 | Send the waiting message or hand off. |

- A handler makes at most one non-idempotent call. Later steps become new jobs
  published in the transaction that records the first step.
- Remote errors map to queue decisions in `classify`: 429 retries after
  `Retry-After` (at least 5 s); other 4xx, except 408, drop the job; the rest retry.
- Retries wait n⁴ seconds after attempt n. After `store.MaxAttempts` (8 attempts,
  about 80 minutes) a job is dead and logged with `msg=queue`.
- A crash between a successful send and its commit can repeat that one send.

## Incoming: Chatwoot → agentes.chat

`POST /chatwoot/{route}/{path_secret}` receives the Agent Bot webhook.

1. An unknown route or a wrong secret (constant-time comparison) answers 404.
   Chatwoot does not sign Agent Bot calls; the secret path segment authenticates them.
2. Only `event=message_created`, `message_type=incoming`, `private=false`, and
   `conversation.status=pending` are processed. Anything else answers 200 and is ignored.
   `open` means a human took over.
3. `account.id` and `inbox.id` must belong to the route, or the answer is 404.
4. The text is `mention + " " + content`, then one `[anexo {file_type}] {data_url}`
   line per attachment, cut to 8000 UTF-16 units. An empty text is ignored.
5. The job is queued with the dedup key `cw:{account}:{message_id}`, so a
   Chatwoot retry queues once. The handler answers 200.

The `in` job posts to `POST /api/v1/messages` with `sender` (contact name, at
most 80 units) and `idempotency_key` = `cw:{account}:{message_id}`. Without a
mapping it posts without `thread_id` and stores the returned thread (a thread's
id is its first message's id). With a mapping it posts in that thread. A retry
after a successful post gets the same message back from agentes.chat, so the
mapping is still stored. An empty `answering` list logs a warning: the mention is
missing or the agent is not in the channel. Then the conversation starts
waiting (see [timeouts](#timeouts)) and typing is turned on (best effort).

## Outgoing: agentes.chat → Chatwoot

`POST /agentes/{route}` receives the integration app webhook.

1. The Standard Webhooks signature is verified: HMAC-SHA256 of
   `{webhook-id}.{webhook-timestamp}.{body}` with the base64 secret (the
   `whsec_` prefix is removed), compared with each `v1,` signature. A timestamp
   more than 5 minutes away is rejected. Failure answers 401.
2. At debug level the raw body is logged.
3. The message is searched at the root, `data`, `message`, or `data.message`.
   A body without one answers 200 and logs `agentes webhook without a message`.
4. Accepted messages are queued with the dedup key `ag:{message.id}`. The poller
   uses the same key, so a reply arrives once by either path.

A message is accepted when its channel is the route's (or absent) and its author is:

- `agent`, and either no `agent_id` is configured or it matches;
- `person`, only with `forward_people: true`.

`app` messages are the bridge's own posts echoed back and are never accepted.

The `out` job finds the conversation by `thread_id`, falling back to
`in_reply_to`. An unknown thread logs a warning and is skipped. It removes the
handoff marker, converts Markdown for WhatsApp inboxes (`**x**` → `*x*`,
`[t](u)` → `t: u`), posts the text as an outgoing message unless it is empty,
turns typing off (best effort), and clears the wait. With the marker, the same
transaction queues a `handoff` timer job.

## Polling

Every `poll_interval`, per route, `GET /api/v1/messages?channel_id=…&after={cursor}&limit=100`
returns messages oldest first. Each page is queued and the cursor (the last id
read) is saved in one transaction. A full page reads the next page at once.
The first poll of a route only stores the latest message id, so channel history
is never replayed. Polling covers lost webhooks and downtime.

## Timeouts

`awaiting_since` holds the time of the first unanswered customer message.
Later customer messages keep it. Any delivered reply clears it. When a wait
starts, timer jobs are scheduled:

- `nudge` after `nudge_after` sends `nudge_text` once (needs both set).
- `handoff` after `handoff_after` hands the conversation off.

A timer acts only while `awaiting_since` still equals the wait it was set for.

## Handoff

Triggered by the marker (default `[HUMANO]`) in a reply, or by the `handoff`
timer. Steps run in this order so that a retry repeats at most the note:

1. Add `handoff.label`, keeping existing labels (Chatwoot replaces the list on POST).
2. Assign `handoff.team_id`.
3. Set the status to `open`. From then on, incoming messages are ignored.
4. Post `handoff.note` as a private note.
