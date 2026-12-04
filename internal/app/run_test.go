package app

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/Sagor31h2/go-notification-service/internal/config"
)

func TestRunFailsWhenSetupReturnsEarly(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	cfg := config.Common{OpsAddr: "127.0.0.1:0", DatabaseURL: dsn}
	err := run(t.Context(), slog.Default(), cfg, func(context.Context, Deps) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "setup") {
		t.Fatalf("want error naming setup, got %v", err)
	}
}
