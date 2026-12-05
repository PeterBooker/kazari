package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/semconv/v1.40.0/otelconv"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/instrument"
)

// identityKeys are dropped from exported records, which often go to a hosted vendor;
// stderr keeps them. Add a key here when a log call names a person or credential.
var identityKeys = []string{"ip", "email", "subject", "handle", "user", "actor", "family"}

// quotedText matches %q output, which errors use to name a person or credential.
var quotedText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

func (t *Telemetry) buildLogs(ctx context.Context, o Options, res *resource.Resource) error {
	exp := o.LogExporter
	if exp == nil {
		ep, err := t.endpoint(o.Logs.OTLP, o, signalLogs, "/v1/logs")
		if err != nil || ep == nil {
			return err
		}
		e, err := ep.logExporter(ctx)
		if err != nil {
			return err
		}
		count := instrument.Handle(otelconv.NewSDKExporterLogExported(t.providers.Meter(scope)))
		exp = &logExporter{Exporter: e, stats: newExportStats("logs", count.AddSet, ep,
			ep.componentType(semconv.OTelComponentTypeOtlpHTTPLogExporter, semconv.OTelComponentTypeOtlpGRPCLogExporter), t.log)}
	}
	opts := []sdklog.LoggerProviderOption{
		sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)),
	}
	if !envSet("OTEL_LOGRECORD_ATTRIBUTE_VALUE_LENGTH_LIMIT") {
		opts = append(opts, sdklog.WithAttributeValueLengthLimit(maxAttributeValueLength))
	}
	lp := sdklog.NewLoggerProvider(opts...)
	t.logs = otelslog.NewHandler(scope, otelslog.WithLoggerProvider(lp))
	t.logLevel = o.LogLevel
	t.shutdown = append(t.shutdown, lp.Shutdown)
	return nil
}

// Logger returns l with trace_id and span_id (W3C convention) on records written with a
// sampled span's context and, with log export on, a copy at Options.LogLevel or above for the
// collector. With neither, it is l itself.
func (t *Telemetry) Logger(l *slog.Logger) *slog.Logger {
	h := l.Handler()
	if t.providers.Tracing() {
		h = correlate{h}
	}
	if t.logs != nil {
		h = slog.NewMultiHandler(h, instrument.MinLevel(withoutIdentity{t.logs}, t.logLevel))
	}
	if h == l.Handler() {
		return l
	}
	return slog.New(h)
}

// correlate leaves trace_flags out: on a sampled span it is always 01.
type correlate struct{ slog.Handler }

func (h correlate) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsSampled() {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

func (h correlate) WithAttrs(attrs []slog.Attr) slog.Handler {
	return correlate{h.Handler.WithAttrs(attrs)}
}

func (h correlate) WithGroup(name string) slog.Handler { return correlate{h.Handler.WithGroup(name)} }

type withoutIdentity struct{ slog.Handler }

// exported returns a as it may leave the host, or false to drop it. A path or error text
// can hold what identityKeys drops, so values are scrubbed too. An error stays an error:
// the bridge exports it as exception.message under any key.
func exported(a slog.Attr) (slog.Attr, bool) {
	if slices.Contains(identityKeys, a.Key) {
		return a, false
	}
	v := a.Value.Resolve()
	if err, ok := v.Any().(error); ok {
		a.Value = slog.AnyValue(errors.New(quotedText.ReplaceAllLiteralString(err.Error(), `"`+instrument.Redacted+`"`)))
	} else if a.Key == "path" && v.Kind() == slog.KindString {
		a.Value = slog.StringValue(instrument.RedactAdminPath(v.String()))
	}
	return a, true
}

func (h withoutIdentity) Handle(ctx context.Context, r slog.Record) error {
	kept := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if a, ok := exported(a); ok {
			kept.AddAttrs(a)
		}
		return true
	})
	return h.Handler.Handle(ctx, kept)
}

func (h withoutIdentity) WithAttrs(attrs []slog.Attr) slog.Handler {
	kept := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		if a, ok := exported(a); ok {
			kept = append(kept, a)
		}
	}
	return withoutIdentity{h.Handler.WithAttrs(kept)}
}

func (h withoutIdentity) WithGroup(name string) slog.Handler {
	return withoutIdentity{h.Handler.WithGroup(name)}
}

type logExporter struct {
	sdklog.Exporter
	stats *exportStats
}

func (e *logExporter) Export(ctx context.Context, records []sdklog.Record) error {
	ctx, o := withOutcome(ctx)
	return e.stats.record(ctx, int64(len(records)), e.Exporter.Export(ctx, records), o)
}

func (e *endpoint) logExporter(ctx context.Context) (sdklog.Exporter, error) {
	var (
		exp sdklog.Exporter
		err error
	)
	if e.grpc() {
		opts := []otlploggrpc.Option{
			otlploggrpc.WithGRPCConn(e.conn),
			otlploggrpc.WithTimeout(e.timeout),
			otlploggrpc.WithRetry(otlploggrpc.RetryConfig{
				Enabled: !e.noRetry, InitialInterval: retryInitial, MaxInterval: retryMax, MaxElapsedTime: retryElapsed,
			}),
		}
		if e.headers != nil {
			opts = append(opts, otlploggrpc.WithHeaders(e.headers))
		}
		exp, err = otlploggrpc.New(ctx, opts...)
	} else {
		compression := otlploghttp.NoCompression
		if e.gzip {
			compression = otlploghttp.GzipCompression
		}
		opts := []otlploghttp.Option{
			otlploghttp.WithEndpointURL(e.url.String()),
			otlploghttp.WithHTTPClient(e.http),
			otlploghttp.WithTLSClientConfig(e.tls),
			otlploghttp.WithCompression(compression),
			otlploghttp.WithTimeout(e.timeout),
			otlploghttp.WithRetry(otlploghttp.RetryConfig{
				Enabled: !e.noRetry, InitialInterval: retryInitial, MaxInterval: retryMax, MaxElapsedTime: retryElapsed,
			}),
		}
		if e.headers != nil {
			opts = append(opts, otlploghttp.WithHeaders(e.headers))
		}
		exp, err = otlploghttp.New(ctx, opts...)
	}
	if err != nil {
		return nil, fmt.Errorf("telemetry: log exporter: %w", err)
	}
	return exp, nil
}
