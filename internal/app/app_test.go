package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

var secrets = map[string]string{"CW_BOT": "b", "CW_PATH": "p", "AG_TOKEN": "t", "AG_SECRET": "whsec_c2VjcmV0"}

func getenv(extra map[string]string) func(string) string {
	return func(k string) string {
		if v, ok := extra[k]; ok {
			return v
		}
		return secrets[k]
	}
}

// fakeAgentes answers the boot validation; canPost controls whether the route survives it.
func fakeAgentes(t *testing.T, canPost bool) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/channels" {
			fmt.Fprintf(w, `{"channels":[{"id":"c1","can_post":%v}]}`, canPost)
			return
		}
		w.Write([]byte(`{"messages":[],"next_cursor":null}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func writeConfig(t *testing.T, listen, db, agentesURL string) string {
	t.Helper()
	body := fmt.Sprintf(`{"listen":%q,"db":%q,"poll_interval":"50ms","chatwoots":{"c":{"base_url":"http://127.0.0.1:1"}},
	"routes":[{"id":"r1","chatwoot":"c","account_id":1,"inbox_ids":[1],"bot_token_env":"CW_BOT","path_secret_env":"CW_PATH",
	"agentes":{"base_url":%q,"token_env":"AG_TOKEN","webhook_secret_env":"AG_SECRET","channel_id":"c1"}}]}`, listen, db, agentesURL)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestRunLifecycle(t *testing.T) {
	addr := freePort(t)
	cfg := writeConfig(t, addr, filepath.Join(t.TempDir(), "b.db"), fakeAgentes(t, true))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"-config", cfg}, getenv(nil), io.Discard) }()

	probe := func() int {
		return Run(context.Background(), []string{"-healthcheck"}, getenv(map[string]string{"BRIDGE_CONFIG": cfg}), io.Discard)
	}
	deadline := time.Now().Add(5 * time.Second)
	for probe() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("bridge never became healthy")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("shutdown hung")
	}
	if probe() != 1 {
		t.Fatal("healthcheck passed with the bridge stopped")
	}
}

func TestRunFailures(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ok := fakeAgentes(t, true)
	if code := Run(ctx, []string{"-nope"}, getenv(nil), io.Discard); code != 2 {
		t.Errorf("bad flag: %d", code)
	}
	if code := Run(ctx, []string{"-config", filepath.Join(dir, "none.json")}, getenv(nil), io.Discard); code != 1 {
		t.Errorf("missing config: %d", code)
	}
	if code := Run(ctx, []string{"-config", writeConfig(t, freePort(t), filepath.Join(dir, "x", "y", "b.db"), ok)}, getenv(nil), io.Discard); code != 1 {
		t.Errorf("bad db path: %d", code)
	}
	if code := Run(ctx, []string{"-config", writeConfig(t, freePort(t), filepath.Join(dir, "d.db"), fakeAgentes(t, false))}, getenv(nil), io.Discard); code != 1 {
		t.Errorf("no active routes: %d", code)
	}
	busy, _ := net.Listen("tcp", "127.0.0.1:0")
	defer busy.Close()
	if code := Run(ctx, []string{"-config", writeConfig(t, busy.Addr().String(), filepath.Join(dir, "e.db"), ok)}, getenv(nil), io.Discard); code != 1 {
		t.Errorf("port in use: %d", code)
	}
	ro := filepath.Join(dir, "ro.db")
	s, err := store.Open(ro)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if code := Run(ctx, []string{"-config", writeConfig(t, freePort(t), "file:"+ro+"?mode=ro", ok)}, getenv(nil), io.Discard); code != 1 {
		t.Errorf("read-only db: %d", code)
	}
}

func TestHealthcheckInlineConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	raw, _ := os.ReadFile(writeConfig(t, srv.Listener.Addr().String(), "unused.db", "http://unused"))
	if code := Run(context.Background(), []string{"-healthcheck"}, getenv(map[string]string{"BRIDGE_CONFIG_JSON": string(raw)}), io.Discard); code != 0 {
		t.Fatalf("inline config healthcheck: %d", code)
	}
}

func TestServeListenerFailure(t *testing.T) {
	cfg, err := config.Load(writeConfig(t, "unused", filepath.Join(t.TempDir(), "b.db"), fakeAgentes(t, true)), getenv(nil))
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	ln.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := serve(context.Background(), cfg, log, ln); err == nil {
		t.Fatal("closed listener not reported")
	}
}

func TestHealthcheckUnhealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	if code := healthcheck(context.Background(), srv.Listener.Addr().String()); code != 1 {
		t.Fatalf("503 reported healthy: %d", code)
	}
}

func TestBridgeSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	raw, _ := os.ReadFile(writeConfig(t, srv.Listener.Addr().String(), "unused.db", "http://unused"))
	only := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	// Every route secret in one variable, mixing spaces and newlines; nothing else in the environment.
	env := only(map[string]string{"BRIDGE_CONFIG_JSON": string(raw), "BRIDGE_SECRETS": "CW_BOT=b CW_PATH=p\nAG_TOKEN=t\n\n AG_SECRET=whsec_c2VjcmV0=="})
	if code := Run(context.Background(), []string{"-healthcheck"}, env, io.Discard); code != 0 {
		t.Fatalf("secrets from BRIDGE_SECRETS: %d", code)
	}

	var stderr strings.Builder
	env = only(map[string]string{"BRIDGE_CONFIG_JSON": string(raw), "BRIDGE_SECRETS": "CW_BOT=b super-secret-token"})
	if code := Run(context.Background(), []string{"-healthcheck"}, env, &stderr); code != 1 {
		t.Fatalf("malformed BRIDGE_SECRETS accepted: %d", code)
	}
	if strings.Contains(stderr.String(), "super-secret-token") || !strings.Contains(stderr.String(), "entry 2") {
		t.Fatalf("error must name the entry without echoing it: %q", stderr.String())
	}
}
