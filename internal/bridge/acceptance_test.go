package bridge

// Acceptance scenarios from the spec, run against fake Chatwoot and agentes.chat servers.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
)

// 1 and 2: a message opens a thread, the reply reaches Chatwoot, the next message stays in the thread.
func TestAcceptanceConversation(t *testing.T) {
	e := setup(t)
	e.start()
	e.postChatwoot("r1", "ps-r1", cwEvent(1, 10, 3, "oi"))
	waitFor(t, "thread", func() bool { _, ok, _ := e.st.Conversation(context.Background(), "r1", 10); return ok })
	e.postAgentes("r1", string(mustJSON(agentMsg("a1", "m1", "Olá!"))))
	waitFor(t, "reply", func() bool { return len(e.cw.find("POST", convPath+"messages")) == 1 })
	e.postChatwoot("r1", "ps-r1", cwEvent(2, 10, 3, "e aí?"))
	waitFor(t, "second", func() bool { return len(e.ag.find("POST", "/api/v1/messages")) == 2 })
	if !strings.Contains(e.ag.find("POST", "/api/v1/messages")[1].Body, `"thread_id":"m1"`) {
		t.Fatal("second message left the thread")
	}
}

// 3: two messages in the same second open one thread, and a Chatwoot retry posts once.
func TestAcceptanceBurst(t *testing.T) {
	e := setup(t)
	e.postChatwoot("r1", "ps-r1", cwEvent(1, 10, 3, "um"))
	e.postChatwoot("r1", "ps-r1", cwEvent(2, 10, 3, "dois"))
	e.postChatwoot("r1", "ps-r1", cwEvent(2, 10, 3, "dois"))
	e.start()
	waitFor(t, "both posts", func() bool { return len(e.ag.find("POST", "/api/v1/messages")) == 2 })
	time.Sleep(100 * time.Millisecond)
	posts := e.ag.find("POST", "/api/v1/messages")
	if len(posts) != 2 || strings.Contains(posts[0].Body, "thread_id") || !strings.Contains(posts[1].Body, `"thread_id":"m1"`) {
		t.Fatalf("posts: %+v", posts)
	}
}

// 4: a [HUMANO] reply opens the conversation, and the bot ignores the customer afterwards.
func TestAcceptanceHandoff(t *testing.T) {
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	e.start()
	e.postAgentes("r1", string(mustJSON(agentMsg("a1", "t1", "[HUMANO]"))))
	waitFor(t, "open", func() bool { return len(e.cw.find("POST", convPath+"toggle_status")) == 1 })
	open := strings.Replace(cwEvent(3, 10, 3, "alô?"), `"pending"`, `"open"`, 1)
	if e.postChatwoot("r1", "ps-r1", open) != 200 {
		t.Fatal("open conversation event rejected")
	}
	time.Sleep(100 * time.Millisecond)
	if len(e.ag.find("POST", "/api/v1/messages")) != 0 {
		t.Fatal("bot answered after handoff")
	}
}

// 5: a reply sent while the bridge was down arrives once, even when the webhook also lands.
func TestAcceptanceCatchUp(t *testing.T) {
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	e.setFeed(agentMsg("seen", "t1", "old"))
	if err := e.b.poll(context.Background(), e.b.routes["r1"]); err != nil {
		t.Fatal(err)
	}
	reply := agentMsg("late", "t1", "resposta atrasada")
	e.setFeed(agentMsg("seen", "t1", "old"), reply)
	e.start()
	waitFor(t, "polled reply", func() bool { return len(e.cw.find("POST", convPath+"messages")) == 1 })
	e.postAgentes("r1", string(mustJSON(reply)))
	time.Sleep(100 * time.Millisecond)
	if n := len(e.cw.find("POST", convPath+"messages")); n != 1 {
		t.Fatalf("delivered %d times", n)
	}
}

// A customer message that can never reach the agent still ends with the team.
func TestAcceptanceAgentUnreachable(t *testing.T) {
	e := setup(t, func(r *config.Route) {
		r.Timeouts.NudgeAfter.D = 0
		r.Timeouts.HandoffAfter.D = 200 * time.Millisecond
	})
	e.ag.failAll(400)
	e.start()
	e.postChatwoot("r1", "ps-r1", cwEvent(1, 10, 3, "oi"))
	waitFor(t, "handoff", func() bool { return len(e.cw.find("POST", convPath+"toggle_status")) == 1 })
}

// 6: two routes never cross: a reply on one route's webhook cannot reach the other route's conversation.
func TestAcceptanceIsolation(t *testing.T) {
	e := setup(t)
	mapConv(t, e, "r1", 10, 3, "t1")
	e.start()
	e.postChatwoot("r2", "ps-r2", cwEvent(5, 20, 4, "olá r2"))
	waitFor(t, "r2 post", func() bool { return len(e.ag.find("POST", "/api/v1/messages")) == 1 })
	if !strings.Contains(e.ag.find("POST", "/api/v1/messages")[0].Body, `"channel_id":"ch-r2"`) {
		t.Fatal("r2 posted to the wrong channel")
	}
	e.postAgentes("r2", string(mustJSON(agentMsg("x1", "t1", "cross"))))
	time.Sleep(100 * time.Millisecond)
	if len(e.cw.find("POST", convPath+"messages")) != 0 {
		t.Fatal("r2 reply reached an r1 conversation")
	}
}
