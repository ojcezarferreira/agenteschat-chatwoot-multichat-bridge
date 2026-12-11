package bridge

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/chatwoot"
)

const maxBody = 1 << 20

func (b *Bridge) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chatwoot/{route}/{secret}", b.chatwootWebhook)
	mux.HandleFunc("POST /agentes/{route}", b.agentesWebhook)
	mux.HandleFunc("GET /healthz", b.healthz)
	return mux
}

func (b *Bridge) healthz(w http.ResponseWriter, r *http.Request) {
	if err := b.st.Ping(r.Context()); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok"))
}

// chatwootWebhook queues an incoming customer message. Chatwoot does not sign
// Agent Bot calls, so the secret path segment authenticates them.
func (b *Bridge) chatwootWebhook(w http.ResponseWriter, r *http.Request) {
	rt := b.routes[r.PathValue("route")]
	if rt == nil || subtle.ConstantTimeCompare([]byte(r.PathValue("secret")), []byte(rt.PathSecret)) != 1 {
		http.NotFound(w, r)
		return
	}
	var ev chatwoot.Event
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&ev); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	// Only customer messages while the bot owns the conversation (pending); open means a human took over.
	if ev.Event != "message_created" || ev.MessageType != "incoming" || ev.Private || ev.Conversation.Status != "pending" {
		b.log.Debug("ignored chatwoot event", "route_id", rt.ID, "event", ev.Event, "message_type", ev.MessageType,
			"private", ev.Private, "status", ev.Conversation.Status, "cw_conversation_id", ev.Conversation.ID)
		return
	}
	if ev.Account.ID != rt.AccountID || !rt.HasInbox(ev.Inbox.ID) {
		http.NotFound(w, r)
		return
	}
	text := inboundText(rt.Agentes.Mention, ev)
	if text == "" {
		return
	}
	job := mustMarshal(inboundJob{Conv: ev.Conversation.ID, Inbox: ev.Inbox.ID, MsgID: ev.ID, Text: text, Sender: cut(ev.Sender.Name, 80)})
	if err := rt.in.Publish(r.Context(), job, idempotencyKey(rt, ev.ID), 0); err != nil {
		b.log.Error("queue inbound message", "route_id", rt.ID, "cw_conversation_id", ev.Conversation.ID, "err", err)
		http.Error(w, "queue unavailable", http.StatusInternalServerError)
	}
}

// agentesWebhook verifies a Standard Webhooks delivery and queues the reply it carries.
func (b *Bridge) agentesWebhook(w http.ResponseWriter, r *http.Request) {
	rt := b.routes[r.PathValue("route")]
	if rt == nil {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		http.Error(w, "body too large", http.StatusBadRequest)
		return
	}
	if err := agentes.Verify(rt.Agentes.WebhookSecret, r.Header, body, b.now()); err != nil {
		b.log.Warn("rejected agentes webhook", "route_id", rt.ID, "err", err)
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	b.log.Debug("agentes webhook", "route_id", rt.ID, "webhook_id", r.Header.Get("webhook-id"), "body", string(body))
	msg, ok := agentes.ParseWebhook(body)
	if !ok {
		b.log.Info("agentes webhook without a message", "route_id", rt.ID, "webhook_id", r.Header.Get("webhook-id"))
		return
	}
	if err := b.enqueueReply(r.Context(), nil, rt, msg); err != nil {
		b.log.Error("queue reply", "route_id", rt.ID, "message_id", msg.ID, "err", err)
		http.Error(w, "queue unavailable", http.StatusInternalServerError)
	}
}

func idempotencyKey(rt *route, msgID int64) string {
	return fmt.Sprintf("cw:%d:%d", rt.AccountID, msgID)
}

// mustMarshal encodes the bridge's own job structs: plain strings and ints, which cannot fail.
func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
