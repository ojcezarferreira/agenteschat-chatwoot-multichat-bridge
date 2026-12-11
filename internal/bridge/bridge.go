// Package bridge moves messages between Chatwoot inboxes and agentes.chat
// channels. Every step runs from a durable queue, so a crash or restart
// resumes work instead of losing it. See docs/bridge.md for the contracts.
package bridge

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/agentes"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/chatwoot"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/remote"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

type route struct {
	config.Route
	cw *chatwoot.Client
	ag *agentes.Client
	// in and out each run with one worker, so a route keeps message order and a
	// failing remote only stalls its own route.
	in, out *store.Queue
	// wake holds at most one pending poll request from the webhook.
	wake chan struct{}
}

type Bridge struct {
	st     *store.Store
	routes map[string]*route
	timers *store.Queue
	log    *slog.Logger
	now    func() time.Time
}

func New(ctx context.Context, st *store.Store, routes []config.Route, hc *http.Client, log *slog.Logger) (*Bridge, error) {
	var qerr error
	queue := func(name string) *store.Queue {
		q, err := st.Queue(ctx, name)
		qerr = cmp.Or(qerr, err)
		return q
	}
	b := &Bridge{st: st, routes: map[string]*route{}, timers: queue("timers"), log: log, now: time.Now}
	for _, r := range routes {
		b.routes[r.ID] = &route{
			Route: r,
			cw:    chatwoot.New(r.ChatwootURL, r.AccountID, r.BotToken, hc),
			ag:    agentes.New(r.Agentes.BaseURL, r.Agentes.Token, hc),
			in:    queue("in:" + r.ID),
			out:   queue("out:" + r.ID),
			wake:  make(chan struct{}, 1),
		}
	}
	if qerr != nil {
		return nil, qerr
	}
	return b, nil
}

// Routes lists the active route ids.
func (b *Bridge) Routes() []string {
	ids := make([]string, 0, len(b.routes))
	for id := range b.routes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Validate drops routes whose channel the token cannot post to. An unreachable
// API keeps the route, so a network blip at boot does not disable it until restart.
func (b *Bridge) Validate(ctx context.Context) {
	for id, rt := range b.routes {
		log := b.log.With("route_id", id, "channel_id", rt.Agentes.ChannelID)
		chs, err := rt.ag.Channels(ctx)
		var se *remote.StatusError
		if err != nil && (!errors.As(err, &se) || se.Code >= 500) {
			log.Warn("cannot validate route now, keeping it", "err", err)
			continue
		}
		ok := err == nil && slices.ContainsFunc(chs, func(c agentes.Channel) bool { return c.ID == rt.Agentes.ChannelID && c.CanPost })
		if !ok {
			log.Error("route disabled: channel not found or not postable for this token", "err", err)
			delete(b.routes, id)
		}
	}
}

// Run consumes the queues and polls agentes.chat until ctx ends, then waits for every worker.
func (b *Bridge) Run(ctx context.Context, pollEvery time.Duration) {
	var wg sync.WaitGroup
	consume := func(name string, q *store.Queue, workers int, h func(context.Context, []byte, int) error) {
		wg.Go(func() {
			err := q.Consume(ctx, workers, h, func(err error) { b.log.Warn("queue", "queue", name, "err", err) })
			if ctx.Err() == nil {
				b.log.Error("consumer stopped", "queue", name, "err", err)
			}
		})
	}
	for id, rt := range b.routes {
		consume("in:"+id, rt.in, 1, func(ctx context.Context, body []byte, _ int) error { return b.handleInbound(ctx, rt, body) })
		consume("out:"+id, rt.out, 1, func(ctx context.Context, body []byte, attempt int) error {
			return b.handleReply(ctx, rt, body, attempt)
		})
		wg.Go(func() { b.pollLoop(ctx, rt, pollEvery) })
	}
	consume("timers", b.timers, 4, func(ctx context.Context, body []byte, _ int) error { return b.handleTimer(ctx, body) })
	wg.Wait()
}

func (b *Bridge) pollLoop(ctx context.Context, rt *route, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := b.poll(ctx, rt); err != nil && ctx.Err() == nil {
			b.log.Warn("poll failed", "route_id", rt.ID, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-rt.wake:
		}
	}
}

// classify turns a remote error into the queue's retry decision:
// 429 waits for Retry-After, other 4xx can never succeed, the rest retries with backoff.
func classify(err error) error {
	var se *remote.StatusError
	if !errors.As(err, &se) {
		return err
	}
	switch {
	case se.Code == http.StatusTooManyRequests:
		return store.Retry(max(se.RetryAfter, 5*time.Second))
	case se.Code >= 400 && se.Code < 500 && se.Code != http.StatusRequestTimeout:
		return store.Drop(err)
	}
	return err
}
