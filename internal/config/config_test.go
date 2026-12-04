package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadMissingDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DATABASE_URL_FILE", "")
	var cfg Common
	err := Load(&cfg)
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("want error naming DATABASE_URL, got %v", err)
	}
}

func TestLoadDatabaseURLFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database_url")
	if err := os.WriteFile(path, []byte("postgres://u:p@h/db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DATABASE_URL_FILE", path)
	var cfg Common
	if err := Load(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://u:p@h/db" {
		t.Fatalf("DatabaseURL = %q", cfg.DatabaseURL)
	}
}

func TestLoadUnreadableFileNamesVar(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DATABASE_URL_FILE", filepath.Join(t.TempDir(), "missing"))
	var cfg Common
	err := Load(&cfg)
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL_FILE") {
		t.Fatalf("want error naming DATABASE_URL_FILE, got %v", err)
	}
}

func TestLoadEnvWinsOverFile(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://direct")
	t.Setenv("DATABASE_URL_FILE", filepath.Join(t.TempDir(), "missing"))
	var cfg Common
	if err := Load(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://direct" {
		t.Fatalf("DatabaseURL = %q", cfg.DatabaseURL)
	}
}

func TestLoadDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	for _, k := range []string{"APP_ENV", "LOG_LEVEL", "OPS_ADDR", "HTTP_ADDR"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	var cfg API
	if err := Load(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Env != "dev" || cfg.LogLevel.Level() != slog.LevelInfo || cfg.OpsAddr != ":9090" || cfg.HTTPAddr != ":8080" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadBadLogLevelNamesVar(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("LOG_LEVEL", "loud")
	var cfg Common
	err := Load(&cfg)
	if err == nil || !strings.Contains(err.Error(), "LOG_LEVEL") {
		t.Fatalf("want error naming LOG_LEVEL, got %v", err)
	}
}

func TestLoadIgnoresUndeclaredFileVars(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("SSL_CERT_FILE", filepath.Join(t.TempDir(), "missing"))
	var cfg Common
	if err := Load(&cfg); err != nil {
		t.Fatalf("unrelated *_FILE var broke Load: %v", err)
	}
}
