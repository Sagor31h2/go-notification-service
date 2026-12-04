package observability

import (
	"context"
	"fmt"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/Sagor31h2/go-notification-service/internal/config"
)

// InitTracing installs a global tracer provider that exports over OTLP/gRPC.
// It does nothing unless OTEL_EXPORTER_OTLP_ENDPOINT is set. The exporter and
// the service name (OTEL_SERVICE_NAME) are configured by the standard OTEL_* variables.
func InitTracing(ctx context.Context, cfg config.Common) (shutdown func(context.Context) error, err error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracegrpc.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("tracing: create exporter: %w", err)
	}
	res, err := resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithAttributes(attribute.String("deployment.environment.name", cfg.Env)),
	)
	if err != nil {
		return nil, fmt.Errorf("tracing: create resource: %w", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}
