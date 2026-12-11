// Package app wires the bridge: flags, configuration, logging, the HTTP
// server and graceful shutdown.
package app

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/bridge"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/config"
	"github.com/ojcezarferreira/agenteschat-chatwoot-multichat-bridge/internal/store"
)

// Run starts the bridge and blocks until ctx ends. It returns the process exit code.
func Run(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) int {
	fs := flag.NewFlagSet("bridge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", cmp.Or(getenv("BRIDGE_CONFIG"), "config.json"), "path to the JSON configuration (env BRIDGE_CONFIG); env BRIDGE_CONFIG_JSON holds it inline instead")
	health := fs.Bool("healthcheck", false, "probe /healthz of the bridge on this machine and exit 0 when healthy")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	getenv, err := withSecrets(getenv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var cfg *config.Config
	if inline := getenv("BRIDGE_CONFIG_JSON"); inline != "" {
		cfg, err = config.Parse([]byte(inline), getenv)
	} else {
		cfg, err = config.Load(*path, getenv)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *health {
		return healthcheck(ctx, cfg.Listen)
	}
	var level slog.Level
	level.UnmarshalText([]byte(cfg.LogLevel)) // config already validated the name
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))
	ln, err := net.Listen("tcp", cfg.Listen)
	if err == nil {
		defer ln.Close()
		err = serve(ctx, cfg, log, ln)
	}
	if err != nil {
		log.Error("bridge failed", "err", err)
		return 1
	}
	return 0
}

// withSecrets lets BRIDGE_SECRETS carry every route secret as NAME=value entries
// separated by spaces or newlines, so adding a route never needs a new deployment variable.
// Its entries win over variables of the same name.
func withSecrets(getenv func(string) string) (func(string) string, error) {
	secrets := map[string]string{}
	for i, entry := range strings.Fields(getenv("BRIDGE_SECRETS")) {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			// Never echo the entry: it may be a secret pasted without its name.
			return nil, fmt.Errorf("BRIDGE_SECRETS: entry %d is not NAME=value", i+1)
		}
		secrets[name] = value
	}
	return func(k string) string {
		if v, ok := secrets[k]; ok {
			return v
		}
		return getenv(k)
	}, nil
}

// healthcheck exists because the scratch image has no curl.
func healthcheck(ctx context.Context, listen string) int {
	port := listen[strings.LastIndex(listen, ":")+1:]
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// serve runs until ctx ends. Shutdown order: stop taking webhooks, then let queue
// workers finish (the queue gives handlers up to 9 s), then close the database.
func serve(ctx context.Context, cfg *config.Config, log *slog.Logger, ln net.Listener) error {
	st, err := store.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	b, err := bridge.New(ctx, st, cfg.Routes, &http.Client{Timeout: 20 * time.Second}, log)
	if err != nil {
		return err
	}
	b.Validate(ctx)
	if len(b.Routes()) == 0 {
		return errors.New("no active routes")
	}
	srv := &http.Server{
		Handler:           b.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	var wg sync.WaitGroup
	wg.Go(func() { b.Run(work, cfg.PollInterval.D) })
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("bridge started", "addr", ln.Addr().String(), "routes", b.Routes())

	select {
	case <-ctx.Done():
		err = nil
	case err = <-served:
	}
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	srv.Shutdown(shutdown)
	stopWork()
	wg.Wait()
	log.Info("bridge stopped")
	return err
}
