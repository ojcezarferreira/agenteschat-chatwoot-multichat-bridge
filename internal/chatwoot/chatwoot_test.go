package chatwoot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type call struct{ method, path, body string }

func fake(t *testing.T, labels string, status int) (*Client, *[]call) {
	t.Helper()
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api_access_token") != "tok" {
			t.Errorf("missing token")
		}
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Method, r.URL.Path, string(b)})
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		if r.Method == http.MethodGet {
			w.Write([]byte(labels))
			return
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, 5, "tok", srv.Client()), &calls
}

const conv = "/api/v1/accounts/5/conversations/9"

func TestCalls(t *testing.T) {
	c, calls := fake(t, `{"payload":["vip"]}`, 0)
	ctx := context.Background()
	steps := []func() error{
		func() error { return c.SendMessage(ctx, 9, "hi", false) },
		func() error { return c.SendMessage(ctx, 9, "note", true) },
		func() error { return c.ToggleStatus(ctx, 9, "open") },
		func() error { return c.Typing(ctx, 9, true) },
		func() error { return c.Typing(ctx, 9, false) },
		func() error { return c.AssignTeam(ctx, 9, 4) },
		func() error { return c.AddLabel(ctx, 9, "human") },
		func() error { return c.AddLabel(ctx, 9, "vip") },
	}
	for _, s := range steps {
		if err := s(); err != nil {
			t.Fatal(err)
		}
	}
	want := []call{
		{"POST", conv + "/messages", `{"content":"hi","message_type":"outgoing","private":false}`},
		{"POST", conv + "/messages", `{"content":"note","message_type":"outgoing","private":true}`},
		{"POST", conv + "/toggle_status", `{"status":"open"}`},
		{"POST", conv + "/toggle_typing_status", `{"typing_status":"on"}`},
		{"POST", conv + "/toggle_typing_status", `{"typing_status":"off"}`},
		{"POST", conv + "/assignments", `{"team_id":4}`},
		{"GET", conv + "/labels", ``},
		{"POST", conv + "/labels", `{"labels":["vip","human"]}`},
		{"GET", conv + "/labels", ``},
	}
	if len(*calls) != len(want) {
		t.Fatalf("calls: %+v", *calls)
	}
	for i, w := range want {
		if (*calls)[i] != w {
			t.Errorf("call %d: got %+v want %+v", i, (*calls)[i], w)
		}
	}
}

func TestAddLabelErrors(t *testing.T) {
	c, _ := fake(t, "", 500)
	if err := c.AddLabel(context.Background(), 9, "x"); err == nil {
		t.Fatal("want error")
	}
}

func TestEventDecode(t *testing.T) {
	raw := `{"event":"message_created","id":123,"message_type":"incoming","private":false,"content":"oi",
	"attachments":[{"data_url":"https://f/1.png","file_type":"image"}],"account":{"id":1},"inbox":{"id":3},
	"conversation":{"id":456,"status":"pending","channel":"Channel::Whatsapp"},"sender":{"name":"Ana"}}`
	var e Event
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		t.Fatal(err)
	}
	if e.ID != 123 || e.Account.ID != 1 || e.Inbox.ID != 3 || e.Conversation.ID != 456 || e.Conversation.Status != "pending" ||
		e.Sender.Name != "Ana" || e.Attachments[0].FileType != "image" || e.MessageType != "incoming" {
		t.Fatalf("decoded %+v", e)
	}
}
