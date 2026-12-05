// Package telemetry builds the OpenTelemetry SDK from Options: resource, tracer and meter
// providers with OTLP and Prometheus exporters, runtime metrics and export counts. An option
// Kazari leaves unset is left to the SDK's OTEL_* variables.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/PeterBooker/kazari/internal/instrument"
)

const (
	ProtocolHTTP = "http/protobuf"
	ProtocolGRPC = "grpc"
)

type Options struct {
	ServiceName    string
	ServiceVersion string
	Environment    string
	HostName       string

	OTLP    OTLP
	Traces  Traces
	Metrics Metrics
	Logs    Logs

	Logger *slog.Logger     // nil means slog.Default()
	Now    func() time.Time // nil means time.Now

	// SpanExporter, MetricReader and LogExporter replace their OTLP exporter, for tests.
	SpanExporter sdktrace.SpanExporter
	MetricReader sdkmetric.Reader
	LogExporter  sdklog.Exporter
}

type OTLP struct {
	Endpoint    string
	Protocol    string
	Headers     map[string]string
	Compression string
	Timeout     time.Duration
	CAFile      string
	CertFile    string
	KeyFile     string
}

// With both ratios nil, OTEL_TRACES_SAMPLER decides when set.
type Traces struct {
	OTLP            bool
	SampleRatio     *float64
	SiteSampleRatio *float64
}

// A zero Interval leaves it to OTEL_METRIC_EXPORT_INTERVAL.
type Metrics struct {
	Prometheus bool
	OTLP       bool
	Interval   time.Duration
}

type Logs struct {
	OTLP  bool
	Level slog.Level
}

type Telemetry struct {
	providers instrument.Providers
	metrics   http.Handler
	logs      slog.Handler // nil without log export
	logLevel  slog.Level
	log       *limitedLog
	shutdown  []func(context.Context) error
	exports   []slog.Attr // a group per signal exported over OTLP
}

// A signal that goes nowhere has a nil provider: no endpoint means no tracing, Prometheus off without a push means no metrics.
func New(ctx context.Context, o Options) (*Telemetry, error) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	t := &Telemetry{log: newLimitedLog(o.Logger, o.Now)}
	installErrorHandler(t.log)
	for _, w := range Warnings(o) {
		o.Logger.Warn("telemetry: " + w)
	}

	// Metrics first: the span exporter counts into the meter provider, and
	// shutting down in reverse flushes spans before the metrics that count
	// their export.
	res := newResource(o)
	if err := t.buildMetrics(ctx, o, res); err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}
	if err := t.buildTraces(ctx, o, res); err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}
	if err := t.buildLogs(ctx, o, res); err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}
	if len(t.exports) > 0 {
		o.Logger.LogAttrs(ctx, slog.LevelInfo, "telemetry: exporting over OTLP", t.exports...)
	}
	return t, nil
}

func (t *Telemetry) Providers() instrument.Providers { return t.providers }

// MetricsHandler is nil with Prometheus off.
func (t *Telemetry) MetricsHandler() http.Handler { return t.metrics }

// Shutdown closes the OTLP connection too; recording afterwards is unsafe.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	var errs []error
	for _, v := range slices.Backward(t.shutdown) {
		if err := v(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	t.shutdown = nil
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("telemetry: shutdown: %w", err)
	}
	return nil
}

// endpoint is nil when the signal exports nothing over OTLP; otherwise it is closed at Shutdown.
func (t *Telemetry) endpoint(on bool, o Options, signal, path string) (*endpoint, error) {
	if !on {
		return nil, nil
	}
	e, err := newEndpoint(o.OTLP, signal, path, o.Logger)
	if e != nil {
		t.shutdown = append(t.shutdown, func(context.Context) error { return e.close() })
		t.exports = append(t.exports, slog.Group(strings.ToLower(signal),
			slog.String("endpoint", e.url.Redacted()), slog.String("protocol", e.protocol)))
	}
	return e, err
}
