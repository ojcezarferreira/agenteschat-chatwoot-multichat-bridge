// Package config loads and validates the bridge configuration: a JSON file
// for routes plus environment variables for every secret.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Config struct {
	Listen       string              `json:"listen"`
	DB           string              `json:"db"`
	LogLevel     string              `json:"log_level"`
	PollInterval Duration            `json:"poll_interval"`
	Chatwoots    map[string]Chatwoot `json:"chatwoots"`
	Routes       []Route             `json:"routes"`
}

type Chatwoot struct {
	BaseURL string `json:"base_url"`
}

// Route links Chatwoot inboxes of one account to one agentes.chat channel.
type Route struct {
	ID               string   `json:"id"`
	Chatwoot         string   `json:"chatwoot"`
	AccountID        int      `json:"account_id"`
	InboxIDs         []int    `json:"inbox_ids"`
	WhatsAppInboxIDs []int    `json:"whatsapp_inbox_ids"`
	BotTokenEnv      string   `json:"bot_token_env"`
	PathSecretEnv    string   `json:"path_secret_env"`
	Agentes          Agentes  `json:"agentes"`
	ForwardPeople    bool     `json:"forward_people"`
	Handoff          Handoff  `json:"handoff"`
	Timeouts         Timeouts `json:"timeouts"`

	ChatwootURL string `json:"-"`
	BotToken    string `json:"-"`
	PathSecret  string `json:"-"`
}

type Agentes struct {
	BaseURL          string `json:"base_url"`
	TokenEnv         string `json:"token_env"`
	WebhookSecretEnv string `json:"webhook_secret_env"`
	ChannelID        string `json:"channel_id"`
	Mention          string `json:"mention"`
	AgentID          string `json:"agent_id"`

	Token         string `json:"-"`
	WebhookSecret string `json:"-"`
}

type Handoff struct {
	Marker string `json:"marker"`
	TeamID int    `json:"team_id"`
	Label  string `json:"label"`
	Note   string `json:"note"`
}

// Timeouts are disabled when zero.
type Timeouts struct {
	NudgeAfter   Duration `json:"nudge_after"`
	NudgeText    string   `json:"nudge_text"`
	HandoffAfter Duration `json:"handoff_after"`
}

// Duration reads a Go duration string such as "30s" or "3m".
type Duration struct{ D time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"30s\": %s", b)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("duration: %w", err)
	}
	d.D = v
	return nil
}

func (r *Route) HasInbox(id int) bool   { return slices.Contains(r.InboxIDs, id) }
func (r *Route) IsWhatsApp(id int) bool { return slices.Contains(r.WhatsAppInboxIDs, id) }

var routeID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Load reads the file at path and resolves secrets through getenv.
func Load(path string, getenv func(string) string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw, getenv)
}

// Parse reads a JSON configuration and resolves secrets through getenv.
func Parse(raw []byte, getenv func(string) string) (*Config, error) {
	cfg := &Config{Listen: ":8080", DB: "bridge.db", LogLevel: "info", PollInterval: Duration{30 * time.Second}}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.validate(getenv); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) validate(getenv func(string) string) error {
	if !slices.Contains([]string{"debug", "info", "warn", "error"}, c.LogLevel) {
		return fmt.Errorf("log_level %q: use debug, info, warn or error", c.LogLevel)
	}
	if c.PollInterval.D <= 0 {
		return errors.New("poll_interval must be positive")
	}
	if len(c.Routes) == 0 {
		return errors.New("no routes configured")
	}
	ids := map[string]bool{}
	inboxes := map[[2]int]string{}
	for i := range c.Routes {
		r := &c.Routes[i]
		if !routeID.MatchString(r.ID) {
			return fmt.Errorf("route %d: id %q must match %s", i, r.ID, routeID)
		}
		if ids[r.ID] {
			return fmt.Errorf("duplicate route id %q", r.ID)
		}
		ids[r.ID] = true
		if err := c.resolve(r, getenv); err != nil {
			return fmt.Errorf("route %s: %w", r.ID, err)
		}
		for _, in := range r.InboxIDs {
			key := [2]int{r.AccountID, in}
			if other, ok := inboxes[key]; ok {
				return fmt.Errorf("route %s: inbox %d already routed by %s", r.ID, in, other)
			}
			inboxes[key] = r.ID
		}
	}
	return nil
}

func (c *Config) resolve(r *Route, getenv func(string) string) error {
	cw, ok := c.Chatwoots[r.Chatwoot]
	if !ok {
		return fmt.Errorf("unknown chatwoot %q", r.Chatwoot)
	}
	if cw.BaseURL == "" {
		return fmt.Errorf("chatwoot %q has no base_url", r.Chatwoot)
	}
	r.ChatwootURL = strings.TrimRight(cw.BaseURL, "/")
	if r.AccountID <= 0 {
		return errors.New("account_id must be positive")
	}
	if len(r.InboxIDs) == 0 {
		return errors.New("inbox_ids is empty")
	}
	for _, in := range r.WhatsAppInboxIDs {
		if !r.HasInbox(in) {
			return fmt.Errorf("whatsapp_inbox_ids: %d is not in inbox_ids", in)
		}
	}
	if r.Agentes.BaseURL == "" {
		return errors.New("agentes.base_url is required")
	}
	r.Agentes.BaseURL = strings.TrimRight(r.Agentes.BaseURL, "/")
	if r.Agentes.ChannelID == "" {
		return errors.New("agentes.channel_id is required")
	}
	if r.Timeouts.NudgeAfter.D < 0 || r.Timeouts.HandoffAfter.D < 0 {
		return errors.New("timeouts cannot be negative")
	}
	if r.Handoff.Marker == "" {
		r.Handoff.Marker = "[HUMANO]"
	}
	if r.Handoff.Note == "" {
		r.Handoff.Note = "Bot handed the conversation to a human."
	}
	for _, s := range []struct {
		env string
		dst *string
	}{
		{r.BotTokenEnv, &r.BotToken},
		{r.PathSecretEnv, &r.PathSecret},
		{r.Agentes.TokenEnv, &r.Agentes.Token},
		{r.Agentes.WebhookSecretEnv, &r.Agentes.WebhookSecret},
	} {
		if *s.dst = getenv(s.env); s.env == "" || *s.dst == "" {
			return fmt.Errorf("secret %q is empty or unset (set it in BRIDGE_SECRETS or the environment)", s.env)
		}
	}
	return nil
}
