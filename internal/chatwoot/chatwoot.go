// Package chatwoot decodes Agent Bot webhooks and calls the Chatwoot
// application API with the bot's access token.
package chatwoot

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/remote"
)

// Event is the part of an Agent Bot webhook the bridge reads.
type Event struct {
	Event       string       `json:"event"`
	ID          int64        `json:"id"`
	MessageType string       `json:"message_type"`
	Private     bool         `json:"private"`
	Content     string       `json:"content"`
	Attachments []Attachment `json:"attachments"`
	Account     struct {
		ID int `json:"id"`
	} `json:"account"`
	Inbox struct {
		ID int `json:"id"`
	} `json:"inbox"`
	Conversation struct {
		ID     int    `json:"id"`
		Status string `json:"status"`
	} `json:"conversation"`
	Sender struct {
		Name string `json:"name"`
	} `json:"sender"`
}

type Attachment struct {
	DataURL  string `json:"data_url"`
	FileType string `json:"file_type"`
}

type Client struct {
	base   string
	header http.Header
	http   *http.Client
}

func New(baseURL string, accountID int, token string, hc *http.Client) *Client {
	return &Client{
		base:   fmt.Sprintf("%s/api/v1/accounts/%d/conversations/", baseURL, accountID),
		header: http.Header{"Api_access_token": {token}},
		http:   hc,
	}
}

func (c *Client) post(ctx context.Context, conv int, path string, in any) error {
	return remote.DoJSON(ctx, c.http, http.MethodPost, fmt.Sprintf("%s%d/%s", c.base, conv, path), c.header, in, nil)
}

// SendMessage posts an outgoing message, or a private note when private is true.
func (c *Client) SendMessage(ctx context.Context, conv int, content string, private bool) error {
	return c.post(ctx, conv, "messages", map[string]any{"content": content, "message_type": "outgoing", "private": private})
}

func (c *Client) ToggleStatus(ctx context.Context, conv int, status string) error {
	return c.post(ctx, conv, "toggle_status", map[string]string{"status": status})
}

func (c *Client) Typing(ctx context.Context, conv int, on bool) error {
	status := "off"
	if on {
		status = "on"
	}
	return c.post(ctx, conv, "toggle_typing_status", map[string]string{"typing_status": status})
}

func (c *Client) AssignTeam(ctx context.Context, conv, teamID int) error {
	return c.post(ctx, conv, "assignments", map[string]int{"team_id": teamID})
}

// AddLabel keeps the existing labels, because Chatwoot's POST replaces the whole list.
func (c *Client) AddLabel(ctx context.Context, conv int, label string) error {
	var cur struct {
		Payload []string `json:"payload"`
	}
	if err := remote.DoJSON(ctx, c.http, http.MethodGet, fmt.Sprintf("%s%d/labels", c.base, conv), c.header, nil, &cur); err != nil {
		return err
	}
	if slices.Contains(cur.Payload, label) {
		return nil
	}
	return c.post(ctx, conv, "labels", map[string][]string{"labels": append(cur.Payload, label)})
}
