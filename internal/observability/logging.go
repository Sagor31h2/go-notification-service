// Package observability provides logging, metrics, tracing and the ops HTTP server.
package observability

import (
	"log/slog"
	"os"
	"strings"

	"github.com/Sagor31h2/go-notification-service/internal/config"
)

const redacted = "[REDACTED]"

var sensitiveParts = []string{
	"token", "secret", "password", "passwd", "key", "dsn", "cookie",
	"authorization", "otp", "database_url", "device_token",
}

// NewLogger returns a JSON logger on stdout that redacts sensitive keys.
func NewLogger(cfg config.Common) *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level:       cfg.LogLevel,
		ReplaceAttr: Redact,
	}))
}

// Redact is a slog ReplaceAttr that masks the value of any key containing a sensitive word, case-insensitively.
func Redact(_ []string, a slog.Attr) slog.Attr {
	key := strings.ToLower(a.Key)
	for _, part := range sensitiveParts {
		if strings.Contains(key, part) {
			return slog.String(a.Key, redacted)
		}
	}
	return a
}
