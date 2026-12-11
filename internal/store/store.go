// Package store owns the SQLite file: conversation mappings, poll cursors and
// the durable queues. It is the only package that imports github.com/liustack/sqlite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/liustack/sqlite"
	"github.com/liustack/sqlite/queue"
)

const schema = `
CREATE TABLE IF NOT EXISTS conversations (
	route_id           TEXT    NOT NULL,
	cw_conversation_id INTEGER NOT NULL,
	cw_inbox_id        INTEGER NOT NULL,
	thread_id          TEXT    NOT NULL,
	awaiting_since     INTEGER NOT NULL DEFAULT 0,
	created_at         INTEGER NOT NULL DEFAULT (unixepoch()),
	PRIMARY KEY (route_id, cw_conversation_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS conversations_thread ON conversations (route_id, thread_id);
CREATE TABLE IF NOT EXISTS cursors (
	route_id TEXT PRIMARY KEY,
	after_id TEXT NOT NULL
);`

// MaxAttempts bounds retries: queue waits n^4 seconds after take n, so 8 takes span about 80 minutes.
const MaxAttempts = 8

type Store struct{ DB *sql.DB }

// Conversation maps a Chatwoot conversation to an agentes.chat thread.
// AwaitingSince is the unix milliseconds of the first unanswered customer message, or 0.
type Conversation struct {
	RouteID       string
	ConvID        int
	InboxID       int
	ThreadID      string
	AwaitingSince int64
}

func Open(path string) (*Store, error) {
	db, err := sqlite.Open(path)
	if err != nil {
		return nil, err
	}
	// The driver opens lazily per connection; the schema statement is the first real use.
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{DB: db}, nil
}

func (s *Store) Close() error                   { return s.DB.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.DB.PingContext(ctx) }

const convCols = `SELECT route_id, cw_conversation_id, cw_inbox_id, thread_id, awaiting_since FROM conversations `

func (s *Store) Conversation(ctx context.Context, route string, conv int) (Conversation, bool, error) {
	return s.one(ctx, convCols+`WHERE route_id = ? AND cw_conversation_id = ?`, route, conv)
}

func (s *Store) ByThread(ctx context.Context, route, thread string) (Conversation, bool, error) {
	return s.one(ctx, convCols+`WHERE route_id = ? AND thread_id = ?`, route, thread)
}

func (s *Store) one(ctx context.Context, q string, args ...any) (Conversation, bool, error) {
	var c Conversation
	err := s.DB.QueryRowContext(ctx, q, args...).Scan(&c.RouteID, &c.ConvID, &c.InboxID, &c.ThreadID, &c.AwaitingSince)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

// SaveConversation keeps an existing mapping, so a retried first message never rebinds a conversation.
func (s *Store) SaveConversation(ctx context.Context, c Conversation) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO conversations (route_id, cw_conversation_id, cw_inbox_id, thread_id) VALUES (?, ?, ?, ?)`,
		c.RouteID, c.ConvID, c.InboxID, c.ThreadID)
	return err
}

// Tx runs fn in a write transaction and commits when fn returns nil.
func (s *Store) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// StartAwaiting marks the conversation as waiting since since, unless it already waits. It reports whether it started.
func StartAwaiting(ctx context.Context, tx *sql.Tx, route string, conv int, since int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE conversations SET awaiting_since = ? WHERE route_id = ? AND cw_conversation_id = ? AND awaiting_since = 0`, since, route, conv)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func ClearAwaiting(ctx context.Context, tx *sql.Tx, route string, conv int) error {
	_, err := tx.ExecContext(ctx, `UPDATE conversations SET awaiting_since = 0 WHERE route_id = ? AND cw_conversation_id = ?`, route, conv)
	return err
}

// Cursor returns the last agentes.chat message id the poller read, and whether polling started for the route.
func (s *Store) Cursor(ctx context.Context, route string) (string, bool, error) {
	var after string
	err := s.DB.QueryRowContext(ctx, `SELECT after_id FROM cursors WHERE route_id = ?`, route).Scan(&after)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return after, err == nil, err
}

func SetCursor(ctx context.Context, tx *sql.Tx, route, after string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO cursors (route_id, after_id) VALUES (?, ?) ON CONFLICT (route_id) DO UPDATE SET after_id = excluded.after_id`, route, after)
	return err
}

// Queue is a durable at-least-once queue in the database file.
type Queue struct{ q *queue.Queue }

func (s *Store) Queue(ctx context.Context, name string) (*Queue, error) {
	q, err := queue.New(ctx, s.DB, name)
	if err != nil {
		return nil, err
	}
	return &Queue{q}, nil
}

func publishOpts(dedup string, delay time.Duration) []queue.PublishOption {
	var opts []queue.PublishOption
	if dedup != "" {
		opts = append(opts, queue.Dedup(dedup))
	}
	if delay > 0 {
		opts = append(opts, queue.Delay(delay))
	}
	return opts
}

// Publish enqueues body. A non-empty dedup key enqueues once per key for at least 24 hours.
func (q *Queue) Publish(ctx context.Context, body []byte, dedup string, delay time.Duration) error {
	return q.q.Publish(ctx, body, publishOpts(dedup, delay)...)
}

func (q *Queue) PublishTx(ctx context.Context, tx *sql.Tx, body []byte, dedup string, delay time.Duration) error {
	return q.q.PublishTx(ctx, tx, body, publishOpts(dedup, delay)...)
}

// Consume runs h until ctx ends. A handler error retries later; see Retry and Drop.
func (q *Queue) Consume(ctx context.Context, workers int, h func(context.Context, []byte) error, onErr func(error)) error {
	opts := []queue.ConsumeOption{queue.Workers(workers), queue.MaxAttempts(MaxAttempts)}
	if onErr != nil {
		opts = append(opts, queue.OnError(onErr))
	}
	return q.q.Consume(ctx, func(ctx context.Context, m *queue.Message) error { return h(ctx, m.Body) }, opts...)
}

// Retry asks the queue to run the message again after d without counting a failure.
func Retry(d time.Duration) error { return queue.RetryIn(d) }

// Drop ends a message that can never succeed.
func Drop(err error) error { return queue.NoRetry(err) }
