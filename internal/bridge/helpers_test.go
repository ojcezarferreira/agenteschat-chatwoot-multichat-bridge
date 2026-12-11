package bridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

var webhookSecret = "whsec_" + base64.StdEncoding.EncodeToString([]byte("test-secret"))

type rec struct{ Method, Path, Body string }

// fake is an HTTP server that records calls. fail returns a status to force for a request, or 0.
type fake struct {
	mu    sync.Mutex
	calls []rec
	fail  func(r *http.Request) int
	reply func(w http.ResponseWriter, r *http.Request, body string)
	srv   *httptest.Server
}

func newFake(t *testing.T, reply func(w http.ResponseWriter, r *http.Request, body string)) *fake {
	f := &fake{reply: reply}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, rec{r.Method, r.URL.RequestURI(), string(b)})
		fail := f.fail
		f.mu.Unlock()
		if fail != nil {
			if code := fail(r); code != 0 {
				w.WriteHeader(code)
				return
			}
		}
		f.reply(w, r, string(b))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) setFail(fn func(r *http.Request) int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = fn
}

func (f *fake) failAll(code int) { f.setFail(func(*http.Request) int { return code }) }

func (f *fake) Calls() []rec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]rec(nil), f.calls...)
}

func (f *fake) find(method, pathPrefix string) []rec {
	var out []rec
	for _, c := range f.Calls() {
		if c.Method == method && strings.HasPrefix(c.Path, pathPrefix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

type env struct {
	t      *testing.T
	b      *Bridge
	st     *store.Store
	cw, ag *fake
	logs   *syncBuf
	mu     sync.Mutex
	feed   []agentes.Message // what GET /api/v1/messages serves
	posted int
}

type syncBuf struct {
	mu sync.Mutex
	sb strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sb.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sb.String()
}

func baseRoute(id string, inbox int) config.Route {
	return config.Route{
		ID: id, AccountID: 1, InboxIDs: []int{inbox, inbox + 4}, WhatsAppInboxIDs: []int{inbox + 4},
		BotToken: "bot", PathSecret: "ps-" + id,
		Agentes: config.Agentes{Token: "agi", WebhookSecret: webhookSecret, ChannelID: "ch-" + id, Mention: "@bot"},
		Handoff: config.Handoff{Marker: "[HUMANO]", Note: "handed off", Label: "human", TeamID: 2},
		Timeouts: config.Timeouts{
			NudgeAfter: config.Duration{D: time.Hour}, NudgeText: "one moment",
			HandoffAfter: config.Duration{D: 2 * time.Hour},
		},
	}
}

// setup builds a bridge over two fakes. Routes default to r1 (inboxes 3, 7) and r2 (inboxes 4, 8).
func setup(t *testing.T, mods ...func(*config.Route)) *env {
	t.Helper()
	e := &env{t: t, logs: &syncBuf{}}
	e.cw = newFake(t, func(w http.ResponseWriter, r *http.Request, body string) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"payload":["vip"]}`))
			return
		}
		w.Write([]byte(`{}`))
	})
	e.ag = newFake(t, e.agentesReply)
	routes := []config.Route{baseRoute("r1", 3), baseRoute("r2", 4)}
	for i := range routes {
		routes[i].ChatwootURL = e.cw.srv.URL
		routes[i].Agentes.BaseURL = e.ag.srv.URL
		for _, m := range mods {
			m(&routes[i])
		}
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e.st = st
	log := slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	b, err := New(context.Background(), st, routes, http.DefaultClient, log)
	if err != nil {
		t.Fatal(err)
	}
	e.b = b
	return e
}

func (e *env) agentesReply(w http.ResponseWriter, r *http.Request, body string) {
	switch {
	case r.URL.Path == "/api/v1/channels":
		w.Write([]byte(`{"channels":[{"id":"ch-r1","can_post":true},{"id":"ch-r2","can_post":true}]}`))
	case r.Method == http.MethodPost:
		var req agentes.PostRequest
		json.Unmarshal([]byte(body), &req)
		e.mu.Lock()
		e.posted++
		id := fmt.Sprintf("m%d", e.posted)
		e.mu.Unlock()
		thread := "null"
		if req.ThreadID != "" {
			thread = strconv.Quote(req.ThreadID)
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"message":{"id":%q,"thread_id":%s,"author":{"type":"app"}},"answering":[{"agentId":"a1"}],"duplicate":false}`, id, thread)
	default:
		after := r.URL.Query().Get("after")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		var feed []agentes.Message
		e.mu.Lock()
		for _, m := range e.feed {
			if m.ChannelID == "" || m.ChannelID == r.URL.Query().Get("channel_id") {
				feed = append(feed, m)
			}
		}
		e.mu.Unlock()
		var page []agentes.Message
		if after == "" {
			page = feed[max(0, len(feed)-limit):]
		} else {
			for i, m := range feed {
				if m.ID == after {
					page = feed[i+1 : min(len(feed), i+1+limit)]
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"messages": page, "next_cursor": nil})
	}
}

func (e *env) setFeed(ms ...agentes.Message) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.feed = ms
}

// start runs the consumers and pollers until the test ends, polling every 20 ms.
func (e *env) start() { e.startEvery(20 * time.Millisecond) }

// startEvery runs the bridge and waits until every route's first poll set its cursor,
// so messages added to the feed afterwards count as new.
func (e *env) startEvery(poll time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.b.Run(ctx, poll)
		close(done)
	}()
	e.t.Cleanup(func() {
		cancel()
		<-done
	})
	for _, id := range e.b.Routes() {
		waitFor(e.t, "first poll of "+id, func() bool { _, ok, _ := e.st.Cursor(context.Background(), id); return ok })
	}
}

// reply publishes agent messages in the route's channel and fires the route's webhook.
func (e *env) reply(route string, ms ...agentes.Message) int {
	e.mu.Lock()
	for _, m := range ms {
		m.ChannelID = "ch-" + route
		e.feed = append(e.feed, m)
	}
	e.mu.Unlock()
	return e.postAgentes(route, `{"type":"message.created"}`)
}

func (e *env) do(req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.b.Handler().ServeHTTP(w, req)
	return w
}

func (e *env) postChatwoot(route, secret, body string) int {
	return e.do(httptest.NewRequest(http.MethodPost, "/chatwoot/"+route+"/"+secret, strings.NewReader(body))).Code
}

func (e *env) postAgentes(route string, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/agentes/"+route, strings.NewReader(body))
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("webhook-id", "wh-1")
	req.Header.Set("webhook-timestamp", ts)
	req.Header.Set("webhook-signature", agentes.Sign(webhookSecret, "wh-1", ts, []byte(body)))
	return e.do(req).Code
}

func cwEvent(msgID, conv, inbox int, content string) string {
	b, _ := json.Marshal(map[string]any{
		"event": "message_created", "id": msgID, "message_type": "incoming", "private": false, "content": content,
		"account": map[string]int{"id": 1}, "inbox": map[string]int{"id": inbox},
		"conversation": map[string]any{"id": conv, "status": "pending"}, "sender": map[string]string{"name": "Ana"},
	})
	return string(b)
}

func agentMsg(id, thread, text string) agentes.Message {
	return agentes.Message{ID: id, ThreadID: thread, Text: text, Author: agentes.Author{Type: "agent", ID: "a1"}}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// breakQueues makes every publish fail. It names the driver's queue table, so a driver upgrade may need it updated.
func breakQueues(t *testing.T, e *env) {
	t.Helper()
	if _, err := e.st.DB.Exec(`CREATE TRIGGER no_publish BEFORE INSERT ON _liustack_queue BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
}
