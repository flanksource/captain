package cli

import (
	"context"
	stdlog "log"
	"os"
	"sync"
	"time"

	"github.com/flanksource/commons-db/otel"
	"github.com/spf13/pflag"
	api "go.opentelemetry.io/otel"
)

const otelCollectorFlag = "otel-collector"

var (
	otelCollector     string
	telemetryShutdown func(context.Context) error
	telemetryLogOnce  sync.Once
)

// BindTelemetryFlags binds --otel-collector, which overrides the standard
// OTEL_EXPORTER_OTLP_ENDPOINT.
func BindTelemetryFlags(flags *pflag.FlagSet) {
	flags.StringVar(&otelCollector, otelCollectorFlag, "",
		"OpenTelemetry collector to export run traces to: http(s)://host:4318 for OTLP/HTTP or host:4317 for OTLP/gRPC (default: $OTEL_EXPORTER_OTLP_ENDPOINT; tracing is off when neither is set)")
}

// InitTelemetry installs the global OpenTelemetry tracer provider when a
// collector is configured, so run, model-call, tool and database spans are
// exported. cmd/captain wires it from PersistentPreRun.
func InitTelemetry(ctx context.Context) error {
	tracer, ok, err := otel.TracerFromEnv("captain", otelCollector, os.Getenv)
	if err != nil || !ok {
		return err
	}
	telemetryShutdown, err = tracer.Start(ctx)
	if err != nil {
		return err
	}
	telemetryLogOnce.Do(func() {
		api.SetErrorHandler(otel.NewTraceExportErrorHandler(func(err error) { stdlog.Print(err) }))
	})
	return nil
}

// FlushTelemetry exports buffered spans and closes the exporter. cmd/captain
// calls it after Execute returns, including on the error path.
func FlushTelemetry() {
	if telemetryShutdown == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := telemetryShutdown(ctx); err != nil {
		log.Errorf("opentelemetry: %v", err)
	}
}
