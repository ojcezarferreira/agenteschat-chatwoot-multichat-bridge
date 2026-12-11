// Package agentes talks to the agentes.chat integration API
// (https://agentes.chat/api/openapi.json) and verifies its Standard Webhooks.
package agentes

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/remote"
)

// Message is an IntegrationMessage.
type Message struct {
	ID        string `json:"id"`
	ChannelID string `json:"channel_id"`
	ThreadID  string `json:"thread_id"`
	Author    Author `json:"author"`
	Text      string `json:"text"`
	InReplyTo string `json:"in_reply_to"`
	CreatedAt string `json:"created_at"`
}

type Author struct {
	Type string `json:"type"` // person, agent or app
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Thread is the thread the message belongs to: a thread's id is its first message's id.
func (m Message) Thread() string {
	if m.ThreadID != "" {
		return m.ThreadID
	}
	return m.ID
}

type Channel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	CanPost bool   `json:"can_post"`
}

type PostRequest struct {
	ChannelID      string `json:"channel_id"`
	Text           string `json:"text"`
	ThreadID       string `json:"thread_id,omitempty"`
	Sender         string `json:"sender,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type PostResponse struct {
	Message   Message `json:"message"`
	Answering []struct {
		AgentID string `json:"agentId"`
	} `json:"answering"`
	Duplicate bool `json:"duplicate"`
}

type Page struct {
	Messages   []Message `json:"messages"`
	NextCursor string    `json:"next_cursor"`
}

type Client struct {
	base   string
	header http.Header
	http   *http.Client
}

func New(baseURL, token string, hc *http.Client) *Client {
	return &Client{base: baseURL, header: http.Header{"Authorization": {"Bearer " + token}}, http: hc}
}

func (c *Client) Channels(ctx context.Context) ([]Channel, error) {
	var out struct {
		Channels []Channel `json:"channels"`
	}
	err := remote.DoJSON(ctx, c.http, http.MethodGet, c.base+"/api/v1/channels", c.header, nil, &out)
	return out.Channels, err
}

func (c *Client) Post(ctx context.Context, req PostRequest) (PostResponse, error) {
	var out PostResponse
	err := remote.DoJSON(ctx, c.http, http.MethodPost, c.base+"/api/v1/messages", c.header, req, &out)
	return out, err
}

// Messages lists messages oldest first after the message id after; with no after, the latest limit.
func (c *Client) Messages(ctx context.Context, channelID, after string, limit int) (Page, error) {
	q := url.Values{"channel_id": {channelID}, "limit": {strconv.Itoa(limit)}}
	if after != "" {
		q.Set("after", after)
	}
	var out Page
	err := remote.DoJSON(ctx, c.http, http.MethodGet, c.base+"/api/v1/messages?"+q.Encode(), c.header, nil, &out)
	return out, err
}

// ParseWebhook finds the message in a webhook body: at the root, or under data, message or data.message.
// shortcut: the body format is undocumented; tighten this once a real delivery is captured.
func ParseWebhook(body []byte) (Message, bool) {
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil {
		return Message{}, false
	}
	var data map[string]json.RawMessage
	json.Unmarshal(root["data"], &data)
	for _, raw := range []json.RawMessage{body, root["data"], root["message"], data["message"]} {
		var m Message
		if json.Unmarshal(raw, &m) == nil && m.ID != "" && m.Author.Type != "" {
			return m, true
		}
	}
	return Message{}, false
}

const tolerance = 5 * time.Minute

// Verify checks a Standard Webhooks signature and its timestamp against now.
func Verify(secret string, h http.Header, body []byte, now time.Time) error {
	id, ts, sigs := h.Get("webhook-id"), h.Get("webhook-timestamp"), h.Get("webhook-signature")
	if id == "" || ts == "" || sigs == "" {
		return errors.New("missing webhook headers")
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("bad webhook-timestamp")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return errors.New("webhook timestamp outside tolerance")
	}
	want := Sign(secret, id, ts, body)
	if want == "" {
		return errors.New("webhook secret is not base64")
	}
	for _, s := range strings.Fields(sigs) {
		if hmac.Equal([]byte(s), []byte(want)) {
			return nil
		}
	}
	return errors.New("no matching webhook signature")
}

// Sign returns the "v1,<base64>" signature, or "" when the secret is not base64.
func Sign(secret, id, ts string, body []byte) string {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
