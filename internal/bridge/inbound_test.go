package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/chatwoot"
)

func TestChatwootWebhookRejects(t *testing.T) {
	e := setup(t)
	ignored := func(mod func(m map[string]any)) string {
		var m map[string]any
		json.Unmarshal([]byte(cwEvent(1, 10, 3, "hi")), &m)
		mod(m)
		return string(mustJSON(m))
	}
	cases := []struct {
		name, route, secret, body string
		want                      int
	}{
		{"unknown route", "nope", "ps-r1", cwEvent(1, 10, 3, "hi"), 404},
		{"wrong secret", "r1", "ps-r2", cwEvent(1, 10, 3, "hi"), 404},
		{"bad json", "r1", "ps-r1", "{", 400},
		{"other event", "r1", "ps-r1", ignored(func(m map[string]any) { m["event"] = "message_updated" }), 200},
		{"outgoing", "r1", "ps-r1", ignored(func(m map[string]any) { m["message_type"] = "outgoing" }), 200},
		{"private", "r1", "ps-r1", ignored(func(m map[string]any) { m["private"] = true }), 200},
		{"human owns it", "r1", "ps-r1", ignored(func(m map[string]any) { m["conversation"] = map[string]any{"id": 10, "status": "open"} }), 200},
		{"other account", "r1", "ps-r1", ignored(func(m map[string]any) { m["account"] = map[string]int{"id": 2} }), 404},
		{"other inbox", "r1", "ps-r1", cwEvent(1, 10, 4, "hi"), 404},
		{"empty", "r1", "ps-r1", cwEvent(1, 10, 3, "  "), 200},
	}
	for _, c := range cases {
		if got := e.postChatwoot(c.route, c.secret, c.body); got != c.want {
			t.Errorf("%s: status %d want %d", c.name, got, c.want)
		}
	}
	if strings.Count(e.logs.String(), "ignored chatwoot event") != 4 {
		t.Errorf("ignored events not logged with a reason:\n%s", e.logs.String())
	}
	e.start()
	e.postChatwoot("r1", "ps-r1", cwEvent(99, 11, 3, "probe"))
	waitFor(t, "probe", func() bool { return len(e.ag.find("POST", "/api/v1/messages")) == 1 })
	if !strings.Contains(e.ag.find("POST", "/api/v1/messages")[0].Body, "probe") {
		t.Fatal("a rejected or ignored event reached agentes.chat")
	}
}

func TestChatwootWebhookStoreDown(t *testing.T) {
	e := setup(t)
	e.st.Close()
	if got := e.postChatwoot("r1", "ps-r1", cwEvent(1, 10, 3, "hi")); got != http.StatusInternalServerError {
		t.Fatalf("status %d", got)
	}
}

func TestInboundText(t *testing.T) {
	ev := chatwoot.Event{Content: " hi ", Attachments: []chatwoot.Attachment{{DataURL: "https://f/1.png", FileType: "image"}}}
	if got := inboundText("@bot", ev); got != "@bot hi\n[anexo image] https://f/1.png" {
		t.Fatalf("got %q", got)
	}
	if got := inboundText("", chatwoot.Event{Attachments: ev.Attachments}); got != "[anexo image] https://f/1.png" {
		t.Fatalf("attachment only: %q", got)
	}
	if got := inboundText("@bot", chatwoot.Event{}); got != "" {
		t.Fatalf("empty: %q", got)
	}
	long := inboundText("", chatwoot.Event{Content: strings.Repeat("😀", 5000)})
	if utf16Len(long) != 8000 {
		t.Fatalf("cut to %d UTF-16 units", utf16Len(long))
	}
	if cut("abc", 80) != "abc" || cut("abcdef", 3) != "abc" {
		t.Fatal("cut")
	}
}

func TestInboundFlow(t *testing.T) {
	e := setup(t)
	e.start()
	if got := e.postChatwoot("r1", "ps-r1", cwEvent(100, 10, 3, "oi")); got != 200 {
		t.Fatalf("status %d", got)
	}
	waitFor(t, "first post", func() bool { return len(e.ag.find("POST", "/api/v1/messages")) == 1 })
	var first agentes.PostRequest
	json.Unmarshal([]byte(e.ag.find("POST", "/api/v1/messages")[0].Body), &first)
	want := agentes.PostRequest{ChannelID: "ch-r1", Text: "@bot oi", Sender: "Ana", IdempotencyKey: "cw:1:100"}
	if first != want {
		t.Fatalf("first post %+v", first)
	}
	waitFor(t, "mapping", func() bool {
		c, ok, _ := e.st.Conversation(context.Background(), "r1", 10)
		return ok && c.ThreadID == "m1"
	})
	waitFor(t, "typing on", func() bool {
		return len(e.cw.find("POST", "/api/v1/accounts/1/conversations/10/toggle_typing_status")) == 1
	})

	e.postChatwoot("r1", "ps-r1", cwEvent(101, 10, 3, "tudo bem?"))
	waitFor(t, "second post", func() bool { return len(e.ag.find("POST", "/api/v1/messages")) == 2 })
	var second agentes.PostRequest
	json.Unmarshal([]byte(e.ag.find("POST", "/api/v1/messages")[1].Body), &second)
	if second.ThreadID != "m1" || second.IdempotencyKey != "cw:1:101" {
		t.Fatalf("second post %+v", second)
	}
	if since, _ := e.st.Waiting(context.Background(), "r1", 10); since == 0 {
		t.Fatal("conversation is not awaiting a reply")
	}
}

func TestHandleInboundErrors(t *testing.T) {
	ctx := context.Background()
	job := string(mustJSON(inboundJob{Conv: 10, Inbox: 3, MsgID: 1, Text: "hi", Sender: "Ana"}))
	e := setup(t)
	rt := e.b.routes["r1"]
	if err := e.b.handleInbound(ctx, rt, []byte("{")); err == nil {
		t.Error("bad job accepted")
	}
	for _, code := range []int{429, 400, 503} {
		e.ag.failAll(code)
		if err := e.b.handleInbound(ctx, rt, []byte(job)); err == nil {
			t.Errorf("status %d: no error", code)
		}
	}
	e.ag.setFail(nil)
	e.cw.failAll(500) // typing indicator is best effort
	if err := e.b.handleInbound(ctx, rt, []byte(job)); err != nil {
		t.Fatalf("typing failure must not fail the message: %v", err)
	}
	if !strings.Contains(e.logs.String(), "typing") {
		t.Error("typing failure not logged")
	}

	e2 := setup(t)
	e2.ag.reply = func(w http.ResponseWriter, r *http.Request, body string) {
		w.WriteHeader(201)
		w.Write([]byte(`{"message":{"id":"m1","author":{"type":"app"}},"answering":[],"duplicate":true}`))
	}
	e2.st.DB.Exec(`CREATE TRIGGER no_save BEFORE INSERT ON conversations BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	if err := e2.b.handleInbound(ctx, e2.b.routes["r1"], []byte(job)); err == nil {
		t.Error("store failure not reported")
	}
	if !strings.Contains(e2.logs.String(), "no agent answered") {
		t.Error("empty answering not logged")
	}

	e3 := setup(t)
	e3.st.DB.Exec(`CREATE TRIGGER no_wait BEFORE INSERT ON waits BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	if err := e3.b.handleInbound(ctx, e3.b.routes["r1"], []byte(job)); err == nil {
		t.Error("awaiting failure not reported")
	}
}

func TestInboundLookupError(t *testing.T) {
	e := setup(t)
	e.st.DB.Exec(`DROP TABLE conversations`)
	err := e.b.handleInbound(context.Background(), e.b.routes["r1"], mustJSON(inboundJob{Conv: 1, Text: "x"}))
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
