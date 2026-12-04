package observability

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: Redact}))
	log.Info("send", "token", "tok-123", "otp", "482913", "device_token", "dev-456", "Token", "tok-789",
		"access_token", "at-1", "api_key", "ak-2", "database_url", "postgres://u:pw3@h/d", "set-cookie", "ck-4", "user", "u-1")

	out := buf.String()
	for _, secret := range []string{"tok-123", "482913", "dev-456", "tok-789", "at-1", "ak-2", "pw3", "ck-4"} {
		if strings.Contains(out, secret) {
			t.Errorf("log line leaks %q: %s", secret, out)
		}
	}
	if !strings.Contains(out, `"user":"u-1"`) {
		t.Errorf("non-sensitive key was altered: %s", out)
	}
}
