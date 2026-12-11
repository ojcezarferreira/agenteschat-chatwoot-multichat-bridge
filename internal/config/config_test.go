package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validJSON = `{
  "listen": ":9090",
  "db": "/data/bridge.db",
  "log_level": "debug",
  "poll_interval": "15s",
  "chatwoots": {"main": {"base_url": "https://chat.example.com/"}},
  "routes": [{
    "id": "erp-support",
    "chatwoot": "main",
    "account_id": 1,
    "inbox_ids": [3, 7],
    "whatsapp_inbox_ids": [7],
    "bot_token_env": "CW_BOT",
    "path_secret_env": "CW_PATH",
    "agentes": {
      "base_url": "https://agentes.example.com/",
      "token_env": "AG_TOKEN",
      "webhook_secret_env": "AG_SECRET",
      "channel_id": "chan-1",
      "mention": "@erp",
      "agent_id": "agent-1"
    },
    "forward_people": true,
    "handoff": {"marker": "[HUMAN]", "team_id": 4, "label": "needs-human", "note": "handed off"},
    "timeouts": {"nudge_after": "3m", "nudge_text": "One moment", "handoff_after": "10m"}
  }]
}`

var validEnv = map[string]string{
	"CW_BOT": "bot-token", "CW_PATH": "path-secret",
	"AG_TOKEN": "agi_token", "AG_SECRET": "whsec_secret",
}

func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadValid(t *testing.T) {
	cfg, err := Load(write(t, validJSON), env(validEnv))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":9090" || cfg.DB != "/data/bridge.db" || cfg.LogLevel != "debug" {
		t.Fatalf("top level: %+v", cfg)
	}
	if cfg.PollInterval.D != 15*time.Second {
		t.Fatalf("poll interval %v", cfg.PollInterval.D)
	}
	r := cfg.Routes[0]
	if r.ChatwootURL != "https://chat.example.com" || r.Agentes.BaseURL != "https://agentes.example.com" {
		t.Fatalf("urls not trimmed: %q %q", r.ChatwootURL, r.Agentes.BaseURL)
	}
	if r.BotToken != "bot-token" || r.PathSecret != "path-secret" || r.Agentes.Token != "agi_token" || r.Agentes.WebhookSecret != "whsec_secret" {
		t.Fatalf("secrets not resolved: %+v", r)
	}
	if !r.HasInbox(7) || r.HasInbox(9) || !r.IsWhatsApp(7) || r.IsWhatsApp(3) {
		t.Fatal("inbox helpers wrong")
	}
	if r.Timeouts.NudgeAfter.D != 3*time.Minute || r.Timeouts.HandoffAfter.D != 10*time.Minute {
		t.Fatalf("timeouts %+v", r.Timeouts)
	}
}

func TestLoadDefaults(t *testing.T) {
	body := `{"chatwoots":{"c":{"base_url":"http://cw"}},"routes":[{"id":"r1","chatwoot":"c","account_id":1,"inbox_ids":[1],
	"bot_token_env":"CW_BOT","path_secret_env":"CW_PATH",
	"agentes":{"base_url":"http://ag","token_env":"AG_TOKEN","webhook_secret_env":"AG_SECRET","channel_id":"c1"}}]}`
	cfg, err := Load(write(t, body), env(validEnv))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.DB != "bridge.db" || cfg.LogLevel != "info" || cfg.PollInterval.D != 30*time.Second {
		t.Fatalf("defaults: %+v", cfg)
	}
	h := cfg.Routes[0].Handoff
	if h.Marker != "[HUMANO]" || h.Note == "" {
		t.Fatalf("handoff defaults: %+v", h)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]struct {
		body string
		env  map[string]string
		want string
	}{
		"bad json":         {`{`, validEnv, "parse"},
		"unknown field":    {`{"nope":1}`, validEnv, "unknown field"},
		"bad duration":     {`{"poll_interval":"soon"}`, validEnv, "duration"},
		"duration number":  {`{"poll_interval":5}`, validEnv, "duration"},
		"no routes":        {`{"chatwoots":{}}`, validEnv, "no routes"},
		"bad id":           {replace(`"id": "erp-support"`, `"id": "Bad Id"`), validEnv, "id"},
		"duplicate id":     {dupRoute(validJSON), validEnv, "duplicate route"},
		"unknown chatwoot": {replace(`"chatwoot": "main"`, `"chatwoot": "x"`), validEnv, "unknown chatwoot"},
		"no account":       {replace(`"account_id": 1`, `"account_id": 0`), validEnv, "account_id"},
		"no inbox":         {replace(`"inbox_ids": [3, 7]`, `"inbox_ids": []`), validEnv, "inbox_ids"},
		"whatsapp outside": {replace(`"whatsapp_inbox_ids": [7]`, `"whatsapp_inbox_ids": [8]`), validEnv, "whatsapp_inbox_ids"},
		"no channel":       {replace(`"channel_id": "chan-1"`, `"channel_id": ""`), validEnv, "channel_id"},
		"no agentes url":   {replace(`"base_url": "https://agentes.example.com/"`, `"base_url": ""`), validEnv, "agentes.base_url"},
		"no chatwoot url":  {replace(`"base_url": "https://chat.example.com/"`, `"base_url": ""`), validEnv, "base_url"},
		"bad log level":    {replace(`"log_level": "debug"`, `"log_level": "loud"`), validEnv, "log_level"},
		"missing env":      {validJSON, map[string]string{"CW_BOT": "x"}, "CW_PATH"},
		"negative timeout": {replace(`"nudge_after": "3m"`, `"nudge_after": "-3m"`), validEnv, "negative"},
		"zero poll":        {replace(`"poll_interval": "15s"`, `"poll_interval": "0s"`), validEnv, "poll_interval"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(write(t, c.body), env(c.env))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestLoadSharedInbox(t *testing.T) {
	body := dupRoute(validJSON)
	body = strings.Replace(body, `"id": "erp-support"`, `"id": "other"`, 1)
	if _, err := Load(write(t, body), env(validEnv)); err == nil || !strings.Contains(err.Error(), "already routed") {
		t.Fatalf("got %v", err)
	}
}

func TestParseInline(t *testing.T) {
	cfg, err := Parse([]byte(validJSON), env(validEnv))
	if err != nil || cfg.Routes[0].ID != "erp-support" {
		t.Fatalf("got %v %+v", err, cfg)
	}
	if _, err := Parse([]byte("{"), env(validEnv)); err == nil || !strings.Contains(err.Error(), "parse config") {
		t.Fatalf("got %v", err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "none.json"), env(validEnv)); err == nil {
		t.Fatal("want error")
	}
}

func replace(old, new string) string {
	if !strings.Contains(validJSON, old) {
		panic("fixture does not contain " + old)
	}
	return strings.Replace(validJSON, old, new, 1)
}

// dupRoute repeats the only route, so the second copy collides with the first.
func dupRoute(body string) string {
	start := strings.Index(body, `"routes": [`) + len(`"routes": [`)
	route := body[start:strings.LastIndex(body, "]")]
	return body[:start] + route + "," + route + body[strings.LastIndex(body, "]"):]
}

// The documented examples must stay loadable.
func TestExampleConfigs(t *testing.T) {
	anySecret := func(string) string { return "x" }
	for file, routes := range map[string]int{"config.example.json": 1, "config.multi.example.json": 3} {
		cfg, err := Load("../../Deploy/"+file, anySecret)
		if err != nil || len(cfg.Routes) != routes {
			t.Fatalf("%s: %v", file, err)
		}
	}
}
