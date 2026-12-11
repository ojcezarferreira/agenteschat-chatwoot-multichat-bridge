package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenErrors(t *testing.T) {
	if _, err := Open(filepath.Join(t.TempDir(), "missing", "dir", "t.db")); err == nil {
		t.Fatal("want open error")
	}
	path := filepath.Join(t.TempDir(), "ro.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.DB.Exec(`DROP TABLE cursors`)
	s.Close()
	if _, err := Open("file:" + path + "?mode=ro"); err == nil {
		t.Fatal("want schema error on a read-only file")
	}
}

func TestConversations(t *testing.T) {
	s, ctx := open(t), context.Background()
	if err := s.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Conversation(ctx, "r", 1); ok || err != nil {
		t.Fatalf("empty store: %v %v", ok, err)
	}
	c := Conversation{RouteID: "r", ConvID: 1, InboxID: 3, ThreadID: "t1"}
	if err := s.SaveConversation(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveConversation(ctx, Conversation{RouteID: "r", ConvID: 1, InboxID: 3, ThreadID: "t2"}); err != nil {
		t.Fatal("a second save must keep the first mapping without error")
	}
	got, ok, err := s.Conversation(ctx, "r", 1)
	if err != nil || !ok || got != c {
		t.Fatalf("got %+v %v %v", got, ok, err)
	}
	got, ok, err = s.ByThread(ctx, "r", "t1")
	if err != nil || !ok || got != c {
		t.Fatalf("by thread: %+v %v %v", got, ok, err)
	}
	if _, ok, _ := s.ByThread(ctx, "other", "t1"); ok {
		t.Fatal("threads are scoped by route")
	}
}

func TestAwaiting(t *testing.T) {
	s, ctx := open(t), context.Background()
	if since, err := s.Waiting(ctx, "r", 1); since != 0 || err != nil {
		t.Fatalf("no wait yet: %d %v", since, err)
	}
	started := func(since int64) bool {
		var ok bool
		if err := s.Tx(ctx, func(tx *sql.Tx) (err error) { ok, err = StartAwaiting(ctx, tx, "r", 1, since); return err }); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !started(100) || started(200) {
		t.Fatal("only the first unanswered message starts the wait, even before a thread exists")
	}
	if since, _ := s.Waiting(ctx, "r", 1); since != 100 {
		t.Fatalf("awaiting %d", since)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return ClearAwaiting(ctx, tx, "r", 1) }); err != nil {
		t.Fatal(err)
	}
	if !started(300) {
		t.Fatal("a cleared wait starts again")
	}
}

func TestCursor(t *testing.T) {
	s, ctx := open(t), context.Background()
	if _, ok, err := s.Cursor(ctx, "r"); ok || err != nil {
		t.Fatalf("no cursor yet: %v %v", ok, err)
	}
	for _, v := range []string{"", "m2"} {
		if err := s.Tx(ctx, func(tx *sql.Tx) error { return SetCursor(ctx, tx, "r", v) }); err != nil {
			t.Fatal(err)
		}
		if got, ok, err := s.Cursor(ctx, "r"); got != v || !ok || err != nil {
			t.Fatalf("cursor %q %v %v", got, ok, err)
		}
	}
}

func TestTxRollback(t *testing.T) {
	s, ctx := open(t), context.Background()
	boom := errors.New("boom")
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		SetCursor(ctx, tx, "r", "x")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if _, ok, _ := s.Cursor(ctx, "r"); ok {
		t.Fatal("rolled back write is visible")
	}
}

func TestClosedErrors(t *testing.T) {
	s, ctx := open(t), context.Background()
	q, err := s.Queue(ctx, "q")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := s.Ping(ctx); err == nil {
		t.Error("ping")
	}
	if _, _, err := s.Conversation(ctx, "r", 1); err == nil {
		t.Error("conversation")
	}
	if _, _, err := s.Cursor(ctx, "r"); err == nil {
		t.Error("cursor")
	}
	if _, err := s.Waiting(ctx, "r", 1); err == nil {
		t.Error("waiting")
	}
	if err := s.Tx(ctx, func(*sql.Tx) error { return nil }); err == nil {
		t.Error("tx")
	}
	if _, err := s.Queue(ctx, "q2"); err == nil {
		t.Error("queue")
	}
	if err := q.Publish(ctx, []byte("x"), "", 0); err == nil {
		t.Error("publish")
	}
	if err := q.Consume(ctx, 1, func(context.Context, []byte, int) error { return nil }, nil); err == nil {
		t.Error("consume")
	}
}

func TestTxStatementErrors(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.DB.Exec(`DROP TABLE conversations; DROP TABLE cursors; DROP TABLE waits`)
	s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := StartAwaiting(ctx, tx, "r", 1, 1); err == nil {
			t.Error("start awaiting")
		}
		return nil
	})
	s.Tx(ctx, func(tx *sql.Tx) error {
		if err := ClearAwaiting(ctx, tx, "r", 1); err == nil {
			t.Error("clear awaiting")
		}
		return nil
	})
	s.Tx(ctx, func(tx *sql.Tx) error {
		if err := SetCursor(ctx, tx, "r", "x"); err == nil {
			t.Error("set cursor")
		}
		return nil
	})
	if err := s.SaveConversation(ctx, Conversation{}); err == nil {
		t.Error("save")
	}
}

func TestQueue(t *testing.T) {
	s := open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q, err := s.Queue(ctx, "in:r1")
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Publish(ctx, []byte("a"), "k", 0); err != nil {
		t.Fatal(err)
	}
	if err := q.Publish(ctx, []byte("dup"), "k", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return q.PublishTx(ctx, tx, []byte("b"), "", time.Millisecond) }); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 4)
	errs := make(chan error, 4)
	done := make(chan error, 1)
	go func() {
		done <- q.Consume(ctx, 1, func(_ context.Context, b []byte, attempt int) error {
			if attempt != 1 {
				t.Errorf("attempt %d", attempt)
			}
			got <- string(b)
			if string(b) == "b" {
				return Drop(errors.New("dropped"))
			}
			return nil
		}, func(err error) { errs <- err })
	}()
	for _, want := range []string{"a", "b"} {
		select {
		case g := <-got:
			if g != want {
				t.Fatalf("got %q want %q", g, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout waiting for %q", want)
		}
	}
	select {
	case err := <-errs:
		if err == nil {
			t.Fatal("nil error reported")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dropped message not reported")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("consume returned %v", err)
	}
	if Retry(time.Second) == nil {
		t.Fatal("retry error")
	}
}
