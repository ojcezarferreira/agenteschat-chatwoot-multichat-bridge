package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/remote"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

// pageSize is the agentes.chat maximum for GET /api/v1/messages.
const pageSize = 100

// unmappedRetries retries a reply for an unknown thread (after 1 s, then 16 s), because the
// first message's mapping may still be saving when a fast reply arrives.
const unmappedRetries = 2

type timerJob struct {
	Kind  string `json:"kind"` // nudge or handoff
	Route string `json:"route"`
	Conv  int    `json:"conv"`
	Since int64  `json:"since"` // the wait it belongs to; 0 acts unconditionally
}

// accept keeps agent replies (only agent_id's, when set) and, with forward_people, team replies.
// App messages are the bridge's own posts echoed back.
func accept(r *config.Route, m agentes.Message) bool {
	if m.ChannelID != "" && m.ChannelID != r.Agentes.ChannelID {
		return false
	}
	switch m.Author.Type {
	case "agent":
		return r.Agentes.AgentID == "" || m.Author.ID == r.Agentes.AgentID
	case "person":
		return r.ForwardPeople
	}
	return false
}

// enqueueReply queues a reply once per message id, whether it came by webhook or by polling.
func (b *Bridge) enqueueReply(ctx context.Context, tx *sql.Tx, rt *route, m agentes.Message) error {
	if !accept(&rt.Route, m) {
		return nil
	}
	body, key := mustMarshal(m), "ag:"+m.ID
	if tx == nil {
		return rt.out.Publish(ctx, body, key, 0)
	}
	return rt.out.PublishTx(ctx, tx, body, key, 0)
}

// handleReply delivers one reply to Chatwoot. The send is the only call that
// is not idempotent, so the handoff that may follow runs as its own job.
func (b *Bridge) handleReply(ctx context.Context, rt *route, body []byte, attempt int) error {
	var m agentes.Message
	if err := json.Unmarshal(body, &m); err != nil {
		return store.Drop(err)
	}
	log := b.log.With("route_id", rt.ID, "message_id", m.ID, "thread_id", m.ThreadID)
	conv, ok, err := b.st.ByThread(ctx, rt.ID, m.Thread())
	if err == nil && !ok && m.InReplyTo != "" {
		conv, ok, err = b.st.ByThread(ctx, rt.ID, m.InReplyTo)
	}
	if err != nil {
		return err
	}
	if !ok && attempt <= unmappedRetries {
		return errors.New("no conversation for this thread yet")
	}
	if !ok {
		log.Warn("no conversation for this thread, skipping reply")
		return nil
	}
	log = log.With("cw_conversation_id", conv.ConvID)
	handoff := strings.Contains(m.Text, rt.Handoff.Marker)
	if text := strings.TrimSpace(strings.ReplaceAll(m.Text, rt.Handoff.Marker, "")); text != "" {
		if rt.IsWhatsApp(conv.InboxID) {
			text = whatsapp(text)
		}
		if err := rt.cw.SendMessage(ctx, conv.ConvID, text, false); err != nil {
			return classify(err)
		}
	}
	if err := rt.cw.Typing(ctx, conv.ConvID, false); err != nil {
		log.Debug("typing indicator failed", "err", err)
	}
	err = b.st.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.ClearAwaiting(ctx, tx, rt.ID, conv.ConvID); err != nil || !handoff {
			return err
		}
		return b.timers.PublishTx(ctx, tx, mustMarshal(timerJob{Kind: "handoff", Route: rt.ID, Conv: conv.ConvID}), "handoff:"+m.ID, 0)
	})
	if err != nil {
		return err
	}
	log.Info("reply delivered", "handoff", handoff)
	return nil
}

// scheduleTimers queues the nudge and the automatic handoff for a wait that starts at since.
func (b *Bridge) scheduleTimers(ctx context.Context, tx *sql.Tx, rt *route, conv int, since int64) error {
	for _, t := range []struct {
		kind  string
		after time.Duration
	}{{"nudge", rt.Timeouts.NudgeAfter.D}, {"handoff", rt.Timeouts.HandoffAfter.D}} {
		if t.after <= 0 || (t.kind == "nudge" && rt.Timeouts.NudgeText == "") {
			continue
		}
		job := mustMarshal(timerJob{Kind: t.kind, Route: rt.ID, Conv: conv, Since: since})
		if err := b.timers.PublishTx(ctx, tx, job, "", t.after); err != nil {
			return err
		}
	}
	return nil
}

// handleTimer acts only while the conversation still waits for the reply the timer was set for.
func (b *Bridge) handleTimer(ctx context.Context, body []byte) error {
	var j timerJob
	if err := json.Unmarshal(body, &j); err != nil {
		return store.Drop(err)
	}
	rt := b.routes[j.Route]
	if rt == nil {
		return nil
	}
	since, err := b.st.Waiting(ctx, rt.ID, j.Conv)
	if err != nil {
		return err
	}
	if j.Since != 0 && since != j.Since {
		return nil
	}
	log := b.log.With("route_id", rt.ID, "cw_conversation_id", j.Conv)
	switch j.Kind {
	case "nudge":
		log.Info("agent is slow, sending the waiting message")
		return classify(rt.cw.SendMessage(ctx, j.Conv, rt.Timeouts.NudgeText, false))
	case "handoff":
		if err := b.handoff(ctx, rt, j.Conv); err != nil {
			return err
		}
		log.Info("conversation handed to a human", "automatic", j.Since != 0)
		return b.st.Tx(ctx, func(tx *sql.Tx) error { return store.ClearAwaiting(ctx, tx, rt.ID, j.Conv) })
	}
	return store.Drop(errors.New("unknown timer kind " + j.Kind))
}

// handoff opens the conversation first, because that is what stops the bot. The label and
// team are extras: a 4xx (such as a bot token without that permission) is logged and skipped.
// The private note runs last, so a retry repeats at most the note.
func (b *Bridge) handoff(ctx context.Context, rt *route, conv int) error {
	if err := rt.cw.ToggleStatus(ctx, conv, "open"); err != nil {
		return classify(err)
	}
	optional := func(step string, err error) error {
		var se *remote.StatusError
		if errors.As(err, &se) && se.Code >= 400 && se.Code < 500 {
			b.log.Warn("handoff step skipped", "step", step, "route_id", rt.ID, "cw_conversation_id", conv, "err", err)
			return nil
		}
		return err
	}
	if rt.Handoff.Label != "" {
		if err := optional("label", rt.cw.AddLabel(ctx, conv, rt.Handoff.Label)); err != nil {
			return err
		}
	}
	if rt.Handoff.TeamID != 0 {
		if err := optional("team", rt.cw.AssignTeam(ctx, conv, rt.Handoff.TeamID)); err != nil {
			return err
		}
	}
	return classify(rt.cw.SendMessage(ctx, conv, rt.Handoff.Note, true))
}

var (
	boldRe = regexp.MustCompile(`\*\*(.+?)\*\*`)
	linkRe = regexp.MustCompile(`\[([^\]]+)\]\((\S+?)\)`)
)

// whatsapp adapts Markdown for WhatsApp: **bold** becomes *bold* and [text](url) becomes "text: url".
func whatsapp(s string) string {
	return linkRe.ReplaceAllString(boldRe.ReplaceAllString(s, "*$1*"), "$1: $2")
}

// poll reads replies after the stored cursor and queues them with the cursor in one transaction.
// The first poll of a route only records the latest message, so history is never replayed.
func (b *Bridge) poll(ctx context.Context, rt *route) error {
	after, started, err := b.st.Cursor(ctx, rt.ID)
	if err != nil {
		return err
	}
	if !started {
		page, err := rt.ag.Messages(ctx, rt.Agentes.ChannelID, "", 1)
		if err != nil {
			return err
		}
		latest := ""
		if n := len(page.Messages); n > 0 {
			latest = page.Messages[n-1].ID
		}
		return b.st.Tx(ctx, func(tx *sql.Tx) error { return store.SetCursor(ctx, tx, rt.ID, latest) })
	}
	for {
		page, err := rt.ag.Messages(ctx, rt.Agentes.ChannelID, after, pageSize)
		if err != nil || len(page.Messages) == 0 {
			return err
		}
		next := page.Messages[len(page.Messages)-1].ID
		err = b.st.Tx(ctx, func(tx *sql.Tx) error {
			for _, m := range page.Messages {
				if err := b.enqueueReply(ctx, tx, rt, m); err != nil {
					return err
				}
			}
			return store.SetCursor(ctx, tx, rt.ID, next)
		})
		if err != nil || len(page.Messages) < pageSize {
			return err
		}
		after = next
	}
}
