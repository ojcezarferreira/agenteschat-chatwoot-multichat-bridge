package bridge

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

func awaiting(t *testing.T, e *env, conv int, since int64) {
	t.Helper()
	err := e.st.Tx(context.Background(), func(tx *sql.Tx) error {
		_, err := store.StartAwaiting(context.Background(), tx, "r1", conv, since)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func timer(kind string, conv int, since int64) []byte {
	return mustJSON(timerJob{Kind: kind, Route: "r1", Conv: conv, Since: since})
}

func TestTimers(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	awaiting(t, e, 10, 42)

	for _, skip := range [][]byte{timer("nudge", 10, 41), timer("nudge", 99, 42), mustJSON(timerJob{Kind: "nudge", Route: "gone"})} {
		if err := e.b.handleTimer(ctx, skip); err != nil || len(e.cw.Calls()) != 0 {
			t.Fatalf("stale timer acted: %v", err)
		}
	}
	if err := e.b.handleTimer(ctx, timer("nudge", 10, 42)); err != nil {
		t.Fatal(err)
	}
	if got := e.cw.find("POST", convPath+"messages"); len(got) != 1 || !strings.Contains(got[0].Body, "one moment") {
		t.Fatalf("nudge: %+v", got)
	}
	e.cw.reset()
	if err := e.b.handleTimer(ctx, timer("handoff", 10, 42)); err != nil {
		t.Fatal(err)
	}
	if len(e.cw.find("POST", convPath+"toggle_status")) != 1 {
		t.Fatal("automatic handoff did not open the conversation")
	}
	if since, _ := e.st.Waiting(ctx, "r1", 10); since != 0 {
		t.Fatal("handoff must stop the wait")
	}
	if err := e.b.handleTimer(ctx, []byte("{")); err == nil {
		t.Error("bad timer accepted")
	}
	if err := e.b.handleTimer(ctx, timer("explode", 10, 0)); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestTimerErrors(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	steps := []string{"toggle_status", "labels", "assignments", "messages"}
	for _, step := range steps {
		e.cw.setFail(func(r *http.Request) int {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, step) {
				return 502
			}
			return 0
		})
		if err := e.b.handleTimer(ctx, timer("handoff", 10, 0)); err == nil {
			t.Errorf("handoff step %s failure not reported", step)
		}
	}
	e.cw.setFail(func(r *http.Request) int { return 502 })
	if err := e.b.handleTimer(ctx, timer("nudge", 10, 0)); err == nil {
		t.Error("nudge failure not reported")
	}
	e.cw.setFail(nil)
	awaiting(t, e, 10, 1)
	e.st.DB.Exec(`CREATE TRIGGER no_clear BEFORE DELETE ON waits BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	if err := e.b.handleTimer(ctx, timer("handoff", 10, 0)); err == nil {
		t.Error("clear failure not reported")
	}
	e.st.Close()
	if err := e.b.handleTimer(ctx, timer("nudge", 10, 0)); err == nil {
		t.Error("lookup failure not reported")
	}
}

func TestHandoffOptionalStepsRejected(t *testing.T) {
	e := setup(t)
	e.cw.setFail(func(r *http.Request) int {
		if strings.HasSuffix(r.URL.Path, "labels") || strings.HasSuffix(r.URL.Path, "assignments") {
			return 403
		}
		return 0
	})
	if err := e.b.handleTimer(context.Background(), timer("handoff", 10, 0)); err != nil {
		t.Fatalf("a rejected label or team must not block the handoff: %v", err)
	}
	if len(e.cw.find("POST", convPath+"toggle_status")) != 1 || len(e.cw.find("POST", convPath+"messages")) != 1 {
		t.Fatal("conversation not opened or note not posted")
	}
	if strings.Count(e.logs.String(), "handoff step skipped") != 2 {
		t.Fatal("skipped steps not logged")
	}
}

func TestTimersScheduledByInbound(t *testing.T) {
	e := setup(t, func(r *config.Route) {
		r.Timeouts.NudgeAfter.D = 10 * time.Millisecond
		r.Timeouts.HandoffAfter.D = 300 * time.Millisecond
	})
	e.start()
	e.postChatwoot("r1", "ps-r1", cwEvent(100, 10, 3, "oi"))
	waitFor(t, "nudge", func() bool {
		for _, c := range e.cw.find("POST", convPath+"messages") {
			if strings.Contains(c.Body, "one moment") {
				return true
			}
		}
		return false
	})
	waitFor(t, "auto handoff", func() bool { return len(e.cw.find("POST", convPath+"toggle_status")) == 1 })
}

func TestTimersDisabled(t *testing.T) {
	e := setup(t, func(r *config.Route) { r.Timeouts = config.Timeouts{} })
	if err := e.b.handleInbound(context.Background(), e.b.routes["r1"], mustJSON(inboundJob{Conv: 10, Inbox: 3, MsgID: 1, Text: "hi"})); err != nil {
		t.Fatal(err)
	}
	if since, _ := e.st.Waiting(context.Background(), "r1", 10); since == 0 {
		t.Fatal("wait is tracked even without timers")
	}
}

func TestPoll(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	rt := e.b.routes["r1"]
	mapConv(t, e, "r1", 10, 3, "t1")
	e.setFeed(agentMsg("old1", "t1", "old"), agentMsg("old2", "t1", "old"))
	if err := e.b.poll(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if c, ok, _ := e.st.Cursor(ctx, "r1"); !ok || c != "old2" {
		t.Fatalf("first poll must only mark the latest message, cursor %q", c)
	}
	e.setFeed()
	if err := e.b.poll(ctx, e.b.routes["r2"]); err != nil {
		t.Fatal(err)
	}
	if c, ok, _ := e.st.Cursor(ctx, "r2"); !ok || c != "" {
		t.Fatalf("empty channel cursor %q %v", c, ok)
	}

	echo := agentMsg("echo", "t1", "the bridge's own post")
	echo.Author.Type = "app"
	feed := []agentes.Message{agentMsg("old1", "t1", "old"), agentMsg("old2", "t1", "old"), echo}
	for i := range 150 {
		feed = append(feed, agentMsg(fmt.Sprintf("n%03d", i), "t1", fmt.Sprintf("reply %d", i)))
	}
	e.setFeed(feed...)
	if err := e.b.poll(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := e.st.Cursor(ctx, "r1"); c != "n149" { // 151 new messages: pages of 100 and 51
		t.Fatalf("cursor after two pages %q", c)
	}
	if got := len(e.ag.find("GET", "/api/v1/messages?after=")); got != 2 {
		t.Fatalf("pages read %d", got)
	}
	e.start()
	waitFor(t, "150 deliveries", func() bool { return len(e.cw.find("POST", convPath+"messages")) == 150 })
}

func TestPollErrors(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	rt := e.b.routes["r1"]
	e.ag.failAll(500)
	if err := e.b.poll(ctx, rt); err == nil {
		t.Error("first poll error not reported")
	}
	e.ag.setFail(nil)
	e.b.poll(ctx, rt)
	e.ag.failAll(500)
	if err := e.b.poll(ctx, rt); err == nil {
		t.Error("page error not reported")
	}
	e.ag.setFail(nil)
	e.setFeed(agentMsg("n1", "t1", "x"))
	e.st.DB.Exec(`DROP TABLE cursors`)
	if err := e.b.poll(ctx, rt); err == nil {
		t.Error("cursor read error not reported")
	}
	e.st.DB.Exec(`CREATE TABLE cursors (route_id TEXT PRIMARY KEY, after_id TEXT NOT NULL CHECK (after_id = ''))`)
	if err := e.b.poll(ctx, rt); err == nil {
		t.Error("first cursor write error not reported")
	}
	e.st.DB.Exec(`INSERT INTO cursors VALUES ('r1', '')`)
	if err := e.b.poll(ctx, rt); err == nil {
		t.Error("page cursor write error not reported")
	}
}

func TestValidate(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.ag.reply = func(w http.ResponseWriter, r *http.Request, body string) {
		w.Write([]byte(`{"channels":[{"id":"ch-r1","can_post":false}]}`))
	}
	e.b.Validate(ctx)
	if len(e.b.routes) != 0 {
		t.Fatalf("routes left %v", e.b.routes)
	}
	e = setup(t)
	e.ag.setFail(func(r *http.Request) int {
		if r.Header.Get("Authorization") == "Bearer bad" {
			return 401
		}
		return 503
	})
	e.b.routes["r1"].ag = agentes.New(e.ag.srv.URL, "bad", http.DefaultClient)
	e.b.Validate(ctx)
	if _, ok := e.b.routes["r1"]; ok {
		t.Error("rejected token kept the route")
	}
	if _, ok := e.b.routes["r2"]; !ok {
		t.Error("an unreachable API must keep the route")
	}
	e = setup(t)
	e.b.Validate(ctx)
	if len(e.b.routes) != 2 || len(e.b.Routes()) != 2 {
		t.Fatal("valid routes removed")
	}
}

func TestHealthz(t *testing.T) {
	e := setup(t)
	if got := e.do(httptest.NewRequest(http.MethodGet, "/healthz", nil)).Code; got != 200 {
		t.Fatalf("healthy: %d", got)
	}
	e.st.Close()
	if got := e.do(httptest.NewRequest(http.MethodGet, "/healthz", nil)).Code; got != 503 {
		t.Fatalf("db down: %d", got)
	}
}

func TestRunSurvivesClosedStore(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.b.Run(ctx, 5*time.Millisecond); close(done) }()
	time.Sleep(50 * time.Millisecond)
	e.st.Close()
	waitFor(t, "consumer stop log", func() bool { return strings.Contains(e.logs.String(), "consumer stopped") })
	waitFor(t, "poll error log", func() bool { return strings.Contains(e.logs.String(), "poll failed") })
	cancel()
	<-done
}

func TestNewErrors(t *testing.T) {
	e := setup(t)
	e.st.Close()
	if _, err := New(context.Background(), e.st, []config.Route{baseRoute("r1", 3)}, http.DefaultClient, e.b.log); err == nil {
		t.Fatal("route queue error not reported")
	}
	if _, err := New(context.Background(), e.st, nil, http.DefaultClient, e.b.log); err == nil {
		t.Fatal("timer queue error not reported")
	}
}

func TestRunReportsQueueErrors(t *testing.T) {
	e := setup(t)
	e.start()
	e.ag.failAll(400)
	e.postChatwoot("r1", "ps-r1", cwEvent(1, 10, 3, "hi"))
	waitFor(t, "queue error log", func() bool { return strings.Contains(e.logs.String(), "msg=queue") })
}

func TestPublishFailures(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	breakQueues(t, e)
	if err := e.b.handleInbound(ctx, e.b.routes["r1"], mustJSON(inboundJob{Conv: 10, Inbox: 3, MsgID: 1, Text: "hi"})); err == nil {
		t.Error("timer publish failure not reported")
	}
	e.st.DB.Exec(`INSERT INTO cursors VALUES ('r1', '')`)
	e.setFeed(agentMsg("n1", "t1", "x"))
	if err := e.b.poll(ctx, e.b.routes["r1"]); err == nil {
		t.Error("reply publish failure not reported")
	}
}

func TestClassify(t *testing.T) {
	if classify(nil) != nil {
		t.Fatal("nil")
	}
}
