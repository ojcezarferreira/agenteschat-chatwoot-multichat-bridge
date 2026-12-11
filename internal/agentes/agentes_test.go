package agentes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Vector from the Standard Webhooks reference implementation (libraries/rust/src/lib.rs, test_sign).
const (
	vecSecret  = "whsec_C2FVsBQIhrscChlQIMV+b5sSYspob7oD"
	vecID      = "msg_27UH4WbU6Z5A5EzD8u03UvzRbpk"
	vecTS      = "1649367553"
	vecBody    = `{"email":"test@example.com","username":"test_user"}`
	vecSig     = "v1,tZ1I4/hDygAJgO5TYxiSd6Sd0kDW6hPenDe+bTa3Kkw="
	vecBadSig  = "v1,R3PTzyfHASBKHH98a7yexTwaJ4yNIcGhFQc1yuN+BPU="
	vecUnixSec = 1649367553
)

func headers(id, ts, sig string) http.Header {
	h := http.Header{}
	h.Set("webhook-id", id)
	h.Set("webhook-timestamp", ts)
	h.Set("webhook-signature", sig)
	return h
}

func TestVerifyReferenceVector(t *testing.T) {
	now := time.Unix(vecUnixSec+60, 0)
	if err := Verify(vecSecret, headers(vecID, vecTS, vecSig), []byte(vecBody), now); err != nil {
		t.Fatalf("reference vector rejected: %v", err)
	}
	if err := Verify(vecSecret, headers(vecID, vecTS, "v2,abc "+vecBadSig+" "+vecSig), []byte(vecBody), now); err != nil {
		t.Fatalf("one valid signature among many must pass: %v", err)
	}
	if got := Sign(vecSecret, vecID, vecTS, []byte(vecBody)); got != vecSig {
		t.Fatalf("Sign = %q, want %q", got, vecSig)
	}
}

func TestVerifyRejects(t *testing.T) {
	now := time.Unix(vecUnixSec, 0)
	cases := map[string]struct {
		secret string
		h      http.Header
		body   string
		now    time.Time
	}{
		"bad signature":   {vecSecret, headers(vecID, vecTS, vecBadSig), vecBody, now},
		"tampered body":   {vecSecret, headers(vecID, vecTS, vecSig), vecBody + " ", now},
		"missing headers": {vecSecret, http.Header{}, vecBody, now},
		"bad timestamp":   {vecSecret, headers(vecID, "soon", vecSig), vecBody, now},
		"too old":         {vecSecret, headers(vecID, vecTS, vecSig), vecBody, now.Add(6 * time.Minute)},
		"too new":         {vecSecret, headers(vecID, vecTS, vecSig), vecBody, now.Add(-6 * time.Minute)},
		"bad secret":      {"whsec_!!!", headers(vecID, vecTS, vecSig), vecBody, now},
	}
	for name, c := range cases {
		if err := Verify(c.secret, c.h, []byte(c.body), c.now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseWebhook(t *testing.T) {
	msg := `{"id":"m1","channel_id":"c1","thread_id":"t1","author":{"type":"agent","id":"a1","name":"Bot"},"text":"hi","in_reply_to":null,"created_at":"x"}`
	for _, body := range []string{
		msg,
		`{"type":"message.created","data":` + msg + `}`,
		`{"message":` + msg + `}`,
		`{"data":{"message":` + msg + `}}`,
	} {
		m, ok := ParseWebhook([]byte(body))
		if !ok || m.ID != "m1" || m.Author.Type != "agent" || m.Thread() != "t1" {
			t.Fatalf("%s: got %+v %v", body, m, ok)
		}
	}
	for _, body := range []string{`nope`, `{"data":{"x":1}}`, `{"id":"m1"}`, `[]`} {
		if _, ok := ParseWebhook([]byte(body)); ok {
			t.Fatalf("%s: parsed", body)
		}
	}
}

func TestThread(t *testing.T) {
	if (Message{ID: "root"}).Thread() != "root" {
		t.Fatal("root message is its own thread")
	}
}

func newServer(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer agi_x" {
			t.Errorf("missing token: %v", r.Header)
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, "agi_x", srv.Client())
}

func TestChannels(t *testing.T) {
	c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/channels" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Write([]byte(`{"channels":[{"id":"c1","name":"n","topic":"","can_post":true}]}`))
	})
	chs, err := c.Channels(context.Background())
	if err != nil || len(chs) != 1 || !chs[0].CanPost || chs[0].ID != "c1" {
		t.Fatalf("got %v %+v", err, chs)
	}
	fail := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	if _, err := fail.Channels(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

func TestPost(t *testing.T) {
	c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/messages" || req["channel_id"] != "c1" || req["idempotency_key"] != "cw:1:2" {
			t.Errorf("bad post %s %v", r.URL.Path, req)
		}
		if _, ok := req["thread_id"]; ok {
			t.Error("empty thread_id must be omitted")
		}
		w.WriteHeader(201)
		w.Write([]byte(`{"message":{"id":"m1","thread_id":null,"author":{"type":"app"}},"answering":[{"agentId":"a1"}],"duplicate":false}`))
	})
	res, err := c.Post(context.Background(), PostRequest{ChannelID: "c1", Text: "hi", IdempotencyKey: "cw:1:2"})
	if err != nil || res.Message.Thread() != "m1" || len(res.Answering) != 1 || res.Answering[0].AgentID != "a1" {
		t.Fatalf("got %v %+v", err, res)
	}
	fail := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) })
	if _, err := fail.Post(context.Background(), PostRequest{}); err == nil {
		t.Fatal("want error")
	}
}

func TestMessages(t *testing.T) {
	c := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("channel_id") != "c 1" || q.Get("limit") != "100" {
			t.Errorf("query %v", q)
		}
		if q.Get("after") == "" {
			w.Write([]byte(`{"messages":[{"id":"m9"}],"next_cursor":null}`))
			return
		}
		if q.Get("after") != "m1" {
			t.Errorf("after %q", q.Get("after"))
		}
		w.Write([]byte(`{"messages":[{"id":"m2"},{"id":"m3"}],"next_cursor":"m3"}`))
	})
	p, err := c.Messages(context.Background(), "c 1", "m1", 100)
	if err != nil || len(p.Messages) != 2 || p.NextCursor != "m3" {
		t.Fatalf("got %v %+v", err, p)
	}
	p, err = c.Messages(context.Background(), "c 1", "", 100)
	if err != nil || p.Messages[0].ID != "m9" || p.NextCursor != "" {
		t.Fatalf("latest: got %v %+v", err, p)
	}
	fail := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) })
	if _, err := fail.Messages(context.Background(), "c", "", 1); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("want 429, got %v", err)
	}
}
