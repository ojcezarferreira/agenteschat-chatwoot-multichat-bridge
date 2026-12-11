package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/chatwoot"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

// maxText is the agentes.chat text limit (IntegrationPost.text maxLength).
const maxText = 8000

type inboundJob struct {
	Conv   int    `json:"conv"`
	Inbox  int    `json:"inbox"`
	MsgID  int64  `json:"msg_id"`
	Text   string `json:"text"`
	Sender string `json:"sender"`
}

// inboundText is the mention, the content, and one line per attachment, cut to maxText.
func inboundText(mention string, ev chatwoot.Event) string {
	var lines []string
	if c := strings.TrimSpace(ev.Content); c != "" {
		lines = append(lines, c)
	}
	for _, a := range ev.Attachments {
		lines = append(lines, fmt.Sprintf("[anexo %s] %s", a.FileType, a.DataURL))
	}
	if len(lines) == 0 {
		return ""
	}
	text := strings.Join(lines, "\n")
	if mention != "" {
		text = mention + " " + text
	}
	return cut(text, maxText)
}

// cut keeps at most n UTF-16 code units, the unit JSON Schema maxLength counts in JavaScript servers.
func cut(s string, n int) string {
	units := 0
	for i, r := range s {
		if units += utf16.RuneLen(r); units > n {
			return s[:i]
		}
	}
	return s
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// handleInbound posts one customer message to agentes.chat, opening the thread on the first one.
// The wait and its timers start before the post, so a message that never reaches the agent
// still ends in a handoff. Retries are safe: the idempotency key makes agentes.chat return
// the message it posted before.
func (b *Bridge) handleInbound(ctx context.Context, rt *route, body []byte) error {
	var j inboundJob
	if err := json.Unmarshal(body, &j); err != nil {
		return store.Drop(err)
	}
	log := b.log.With("route_id", rt.ID, "cw_conversation_id", j.Conv, "cw_message_id", j.MsgID)
	since := b.now().UnixMilli()
	err := b.st.Tx(ctx, func(tx *sql.Tx) error {
		started, err := store.StartAwaiting(ctx, tx, rt.ID, j.Conv, since)
		if err != nil || !started {
			return err
		}
		return b.scheduleTimers(ctx, tx, rt, j.Conv, since)
	})
	if err != nil {
		return err
	}
	conv, found, err := b.st.Conversation(ctx, rt.ID, j.Conv)
	if err != nil {
		return err
	}
	res, err := rt.ag.Post(ctx, agentes.PostRequest{
		ChannelID: rt.Agentes.ChannelID, Text: j.Text, ThreadID: conv.ThreadID,
		Sender: j.Sender, IdempotencyKey: idempotencyKey(rt, j.MsgID),
	})
	if err != nil {
		return classify(err)
	}
	thread := res.Message.Thread()
	log = log.With("thread_id", thread, "message_id", res.Message.ID)
	if len(res.Answering) == 0 {
		log.Warn("no agent answered: check the route mention and that the agent is in the channel")
	}
	if !found {
		if err := b.st.SaveConversation(ctx, store.Conversation{RouteID: rt.ID, ConvID: j.Conv, InboxID: j.Inbox, ThreadID: thread}); err != nil {
			return err
		}
	}
	if err := rt.cw.Typing(ctx, j.Conv, true); err != nil {
		log.Debug("typing indicator failed", "err", err)
	}
	log.Info("customer message sent to agent")
	return nil
}
