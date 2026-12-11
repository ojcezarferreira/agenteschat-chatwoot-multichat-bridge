package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

const convPath = "/api/v1/accounts/1/conversations/10/"

func mapConv(t *testing.T, e *env, route string, conv, inbox int, thread string) {
	t.Helper()
	if err := e.st.SaveConversation(context.Background(), store.Conversation{RouteID: route, ConvID: conv, InboxID: inbox, ThreadID: thread}); err != nil {
		t.Fatal(err)
	}
}

func TestAgentesWebhook(t *testing.T) {
	e := setup(t)
	if got := e.postAgentes("nope", `{}`); got != 404 {
		t.Errorf("unknown route: %d", got)
	}
	req := httptest.NewRequest(http.MethodPost, "/agentes/r1", strings.NewReader(`{}`))
	if got := e.do(req).Code; got != 401 {
		t.Errorf("unsigned: %d", got)
	}
	big := httptest.NewRequest(http.MethodPost, "/agentes/r1", strings.NewReader(strings.Repeat("x", maxBody+1)))
	if got := e.do(big).Code; got != 400 {
		t.Errorf("oversized body: %d", got)
	}
	if len(e.b.routes["r1"].wake) != 0 {
		t.Fatal("a rejected webhook woke the poller")
	}
	for range 3 {
		if got := e.postAgentes("r1", `{"event":"ping"}`); got != 200 {
			t.Fatalf("valid webhook: %d", got)
		}
	}
	if len(e.b.routes["r1"].wake) != 1 {
		t.Fatal("valid webhooks must leave exactly one pending wake-up")
	}
	if !strings.Contains(e.logs.String(), `{\"event\":\"ping\"}`) {
		t.Error("raw body not logged at debug")
	}
}

// The webhook alone delivers a reply: with an hour between polls, only the wake-up can read it.
func TestWebhookTriggersPoll(t *testing.T) {
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	e.startEvery(time.Hour)
	e.reply("r1", agentMsg("m5", "t1", "hi"))
	waitFor(t, "delivery", func() bool { return len(e.cw.find("POST", convPath+"messages")) == 1 })
}

func TestAccept(t *testing.T) {
	r := baseRoute("r1", 3)
	r.Agentes.AgentID = "a1"
	other := agentMsg("x", "t", "hi")
	other.Author.ID = "a2"
	person := agentMsg("x", "t", "hi")
	person.Author.Type = "person"
	app := agentMsg("x", "t", "hi")
	app.Author.Type = "app"
	wrongChannel := agentMsg("x", "t", "hi")
	wrongChannel.ChannelID = "ch-r2"
	rightChannel := agentMsg("x", "t", "hi")
	rightChannel.ChannelID = "ch-r1"
	cases := []struct {
		name string
		m    agentes.Message
		fwd  bool
		want bool
	}{
		{"agent", agentMsg("x", "t", "hi"), false, true},
		{"own channel", rightChannel, false, true},
		{"other agent", other, false, false},
		{"app echo", app, true, false},
		{"other channel", wrongChannel, false, false},
		{"person off", person, false, false},
		{"person on", person, true, true},
	}
	for _, c := range cases {
		r.ForwardPeople = c.fwd
		if got := accept(&r, c.m); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	r.Agentes.AgentID = ""
	if !accept(&r, other) {
		t.Error("any agent passes without agent_id")
	}
}

func TestReplyDelivered(t *testing.T) {
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	e.start()
	if got := e.reply("r1", agentMsg("m5", "t1", "**Olá** veja [o site](https://x.y)")); got != 200 {
		t.Fatalf("status %d", got)
	}
	waitFor(t, "delivery", func() bool { return len(e.cw.find("POST", convPath+"messages")) == 1 })
	if got := e.cw.find("POST", convPath+"messages")[0].Body; got != `{"content":"**Olá** veja [o site](https://x.y)","message_type":"outgoing","private":false}` {
		t.Fatalf("web inbox must keep markdown: %s", got)
	}
	waitFor(t, "typing off", func() bool { return len(e.cw.find("POST", convPath+"toggle_typing_status")) == 1 })
}

func TestReplyWhatsAppAndInReplyTo(t *testing.T) {
	e := setup(t)
	mapConv(t, e, "r1", 10, 7, "t1")
	m := agentMsg("m5", "", "**Olá** veja [o site](https://x.y)")
	m.InReplyTo = "t1"
	if err := e.b.handleReply(context.Background(), e.b.routes["r1"], mustJSON(m), 1); err != nil {
		t.Fatal(err)
	}
	if got := e.cw.find("POST", convPath+"messages")[0].Body; !strings.Contains(got, `*Olá* veja o site: https://x.y`) {
		t.Fatalf("whatsapp formatting: %s", got)
	}
}

func TestReplyUnknownThread(t *testing.T) {
	e := setup(t)
	if err := e.b.handleReply(context.Background(), e.b.routes["r1"], mustJSON(agentMsg("m5", "t404", "hi")), 1); err == nil {
		t.Fatal("an early attempt must retry: the mapping may still be saving")
	}
	if err := e.b.handleReply(context.Background(), e.b.routes["r1"], mustJSON(agentMsg("m5", "t404", "hi")), unmappedRetries+1); err != nil {
		t.Fatal(err)
	}
	if len(e.cw.Calls()) != 0 || !strings.Contains(e.logs.String(), "no conversation") {
		t.Fatal("unknown thread must be logged and skipped")
	}
}

func TestReplyHandoff(t *testing.T) {
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	e.start()
	e.reply("r1", agentMsg("m5", "t1", "Vou chamar alguém [HUMANO]"))
	waitFor(t, "handoff note", func() bool {
		for _, c := range e.cw.find("POST", convPath+"messages") {
			if strings.Contains(c.Body, `"private":true`) {
				return true
			}
		}
		return false
	})
	var got []string
	for _, c := range e.cw.Calls() {
		if c.Path != convPath+"toggle_typing_status" {
			got = append(got, c.Method+" "+strings.TrimPrefix(c.Path, convPath)+" "+c.Body)
		}
	}
	want := []string{
		`POST messages {"content":"Vou chamar alguém","message_type":"outgoing","private":false}`,
		`POST toggle_status {"status":"open"}`,
		`GET labels `,
		`POST labels {"labels":["vip","human"]}`,
		`POST assignments {"team_id":2}`,
		`POST messages {"content":"handed off","message_type":"outgoing","private":true}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("handoff calls:\n%s", strings.Join(got, "\n"))
	}
}

func TestReplyMarkerOnly(t *testing.T) {
	e := setup(t, func(r *config.Route) { r.Handoff.Label, r.Handoff.TeamID = "", 0 })
	mapConv(t, e, "r1", 10, 3, "t1")
	if err := e.b.handleReply(context.Background(), e.b.routes["r1"], mustJSON(agentMsg("m5", "t1", " [HUMANO] ")), 1); err != nil {
		t.Fatal(err)
	}
	if len(e.cw.find("POST", convPath+"messages")) != 0 {
		t.Fatal("marker-only reply must not post an empty message")
	}
}

func TestReplyErrors(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	rt := e.b.routes["r1"]
	if err := e.b.handleReply(ctx, rt, []byte("{"), 1); err == nil {
		t.Error("bad body accepted")
	}
	mapConv(t, e, "r1", 10, 3, "t1")
	e.cw.failAll(500)
	if err := e.b.handleReply(ctx, rt, mustJSON(agentMsg("m5", "t1", "hi")), 1); err == nil {
		t.Error("chatwoot failure not reported")
	}
	e.cw.setFail(func(r *http.Request) int {
		if strings.HasSuffix(r.URL.Path, "toggle_typing_status") {
			return 500
		}
		return 0
	})
	e.st.DB.Exec(`INSERT INTO waits VALUES ('r1', 10, 1)`)
	e.st.DB.Exec(`CREATE TRIGGER no_clear BEFORE DELETE ON waits BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	if err := e.b.handleReply(ctx, rt, mustJSON(agentMsg("m6", "t1", "hi")), 1); err == nil {
		t.Error("store failure after delivery not reported")
	}
	e.st.Close()
	if err := e.b.handleReply(ctx, rt, mustJSON(agentMsg("m7", "t1", "hi")), 1); err == nil {
		t.Error("lookup failure not reported")
	}
}

func TestWhatsApp(t *testing.T) {
	cases := map[string]string{
		"**a** and **b c**":       "*a* and *b c*",
		"[docs](https://d.io/x)":  "docs: https://d.io/x",
		"plain *italic* `code`":   "plain *italic* `code`",
		"[broken](no url here) x": "[broken](no url here) x",
	}
	for in, want := range cases {
		if got := whatsapp(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
