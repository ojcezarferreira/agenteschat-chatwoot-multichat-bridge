package remote

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDoJSONRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.Header.Get("X-Key") != "k" || r.Header.Get("Content-Type") != "application/json" || string(body) != `{"a":1}` {
			t.Errorf("bad request %s %v %s", r.Method, r.Header, body)
		}
		w.Write([]byte(`{"b":"two"}`))
	}))
	defer srv.Close()
	var out struct{ B string }
	err := DoJSON(context.Background(), srv.Client(), http.MethodPost, srv.URL, http.Header{"X-Key": {"k"}}, map[string]int{"a": 1}, &out)
	if err != nil || out.B != "two" {
		t.Fatalf("got %v %+v", err, out)
	}
}

func TestDoJSONNoBodies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "" {
			t.Error("content type without body")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := DoJSON(context.Background(), srv.Client(), http.MethodGet, srv.URL, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestDoJSONStatusErrors(t *testing.T) {
	cases := []struct {
		status     int
		retryAfter string
		wantRetry  time.Duration
	}{
		{http.StatusTooManyRequests, "7", 7 * time.Second},
		{http.StatusTooManyRequests, time.Now().Add(time.Hour).UTC().Format(http.TimeFormat), time.Hour},
		{http.StatusTooManyRequests, "garbage", 0},
		{http.StatusNotFound, "", 0},
		{http.StatusBadGateway, "", 0},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.retryAfter != "" {
				w.Header().Set("Retry-After", c.retryAfter)
			}
			w.WriteHeader(c.status)
			w.Write([]byte(strings.Repeat("x", 600)))
		}))
		err := DoJSON(context.Background(), srv.Client(), http.MethodGet, srv.URL, nil, nil, nil)
		srv.Close()
		var se *StatusError
		if !errors.As(err, &se) || se.Code != c.status {
			t.Fatalf("status %d: got %v", c.status, err)
		}
		if d := se.RetryAfter - c.wantRetry; d > 2*time.Second || d < -2*time.Second {
			t.Fatalf("retry after %q: got %v", c.retryAfter, se.RetryAfter)
		}
		if len(se.Body) != 512 || !strings.Contains(se.Error(), "status") {
			t.Fatalf("body not capped or message wrong: %d %q", len(se.Body), se.Error())
		}
	}
}

func TestDoJSONTransportErrors(t *testing.T) {
	ctx := context.Background()
	if err := DoJSON(ctx, http.DefaultClient, http.MethodGet, "http://127.0.0.1:1", nil, nil, nil); err == nil {
		t.Fatal("want connection error")
	}
	if err := DoJSON(ctx, http.DefaultClient, "BAD METHOD", "http://x", nil, nil, nil); err == nil {
		t.Fatal("want request error")
	}
	if err := DoJSON(ctx, http.DefaultClient, http.MethodPost, "http://x", nil, func() {}, nil); err == nil {
		t.Fatal("want encode error")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("not json")) }))
	defer srv.Close()
	var out struct{}
	if err := DoJSON(ctx, srv.Client(), http.MethodGet, srv.URL, nil, nil, &out); err == nil {
		t.Fatal("want decode error")
	}
}
