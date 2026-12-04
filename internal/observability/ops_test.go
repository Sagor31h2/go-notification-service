package observability

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	body, _ := io.ReadAll(rec.Body)
	return rec.Code, string(body)
}

func TestOpsHandler(t *testing.T) {
	ok := func(context.Context) error { return nil }
	bad := func(context.Context) error { return errors.New("down") }

	tests := []struct {
		name     string
		checks   Checks
		path     string
		wantCode int
		contains []string
		excludes []string
	}{
		{"live ok", nil, "/v1/health/live", 200, nil, nil},
		{"live ignores failing checks", Checks{"postgres": bad}, "/v1/health/live", 200, nil, nil},
		{"ready all pass", Checks{"postgres": ok, "redis": ok}, "/v1/health/ready", 200, nil, nil},
		{"ready names only failing", Checks{"postgres": bad, "redis": ok}, "/v1/health/ready", 503, nil, []string{"postgres", "redis", "down"}},
		{"metrics", nil, "/metrics", 200, []string{"go_goroutines"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &OpsServer{Checks: tt.checks, Registry: NewRegistry()}
			code, body := get(t, s.Handler(), tt.path)
			if code != tt.wantCode {
				t.Fatalf("status = %d, want %d (body %q)", code, tt.wantCode, body)
			}
			for _, c := range tt.contains {
				if !strings.Contains(body, c) {
					t.Errorf("body %q missing %q", body, c)
				}
			}
			for _, c := range tt.excludes {
				if strings.Contains(body, c) {
					t.Errorf("body %q must not contain %q", body, c)
				}
			}
		})
	}
}

func fetchLive(ctx context.Context, addr string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/v1/health/live", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func TestReadyLogsFailingCheck(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	h := HealthHandlers(Checks{"postgres": func(context.Context) error { return errors.New("connection refused") }})
	if code, _ := get(t, h, "/v1/health/ready"); code != 503 {
		t.Fatalf("status = %d, want 503", code)
	}
	for _, want := range []string{"postgres", "connection refused"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log %q missing %q", buf.String(), want)
		}
	}
}

func TestOpsRunStopsOnCancel(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	s := &OpsServer{Addr: addr, Registry: NewRegistry()}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	for range 50 {
		if err = fetchLive(t.Context(), addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("server never became reachable: %v", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if err := fetchLive(t.Context(), addr); err == nil {
		t.Fatal("server still accepting connections after Run returned")
	}
}
