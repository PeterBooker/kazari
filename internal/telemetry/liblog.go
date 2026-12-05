package telemetry

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"
	"strings"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc/grpclog"
)

// CaptureLibraryLogs routes the OpenTelemetry SDK, gRPC and standard log output to l;
// left alone they write plain text to stderr. The loggers are process-wide and gRPC's
// must be set before first use, so call it once, before New.
func CaptureLibraryLogs(l *slog.Logger) {
	otel.SetLogger(otelLogger(l))
	grpclog.SetLoggerV2(grpcLogger{l.With("logger", "grpc")})
	log.SetFlags(0)
	log.SetOutput(stdLogger{l.With("logger", "stdlib")})
}

type stdLogger struct{ log *slog.Logger }

func (s stdLogger) Write(p []byte) (int, error) {
	s.log.Warn(strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

func otelLogger(l *slog.Logger) logr.Logger {
	return logr.FromSlogHandler(sdkLevels{l.Handler()}).WithName("otel")
}

// sdkLevels maps the SDK's logr verbosity (negative slog levels): warnings (V 1) are
// debug; info (V 4) and debug (V 8) are dropped, as its default logger drops them.
type sdkLevels struct{ slog.Handler }

func sdkLevel(l slog.Level) (slog.Level, bool) {
	switch {
	case l >= slog.LevelError:
		return slog.LevelWarn, true
	case l > slog.LevelDebug:
		return slog.LevelDebug, true
	}
	return 0, false
}

func (h sdkLevels) Enabled(ctx context.Context, l slog.Level) bool {
	l, ok := sdkLevel(l)
	return ok && h.Handler.Enabled(ctx, l)
}

// Handle checks the level itself: logr writes errors without asking Enabled.
func (h sdkLevels) Handle(ctx context.Context, r slog.Record) error {
	l, ok := sdkLevel(r.Level)
	if !ok || !h.Handler.Enabled(ctx, l) {
		return nil
	}
	r.Level = l
	return h.Handler.Handle(ctx, r)
}

func (h sdkLevels) WithAttrs(attrs []slog.Attr) slog.Handler {
	return sdkLevels{h.Handler.WithAttrs(attrs)}
}

func (h sdkLevels) WithGroup(name string) slog.Handler { return sdkLevels{h.Handler.WithGroup(name)} }

// gRPC's warnings (a line per reconnection) log at debug, as the export wrappers already
// report an unreachable collector; its info is dropped.
type grpcLogger struct{ log *slog.Logger }

func (g grpcLogger) print(level slog.Level, format func(...any) string, args []any) {
	if g.log.Enabled(context.Background(), level) {
		g.log.Log(context.Background(), level, strings.TrimSuffix(format(args...), "\n"))
	}
}

func sprintf(format string) func(...any) string {
	return func(args ...any) string { return fmt.Sprintf(format, args...) }
}

func (grpcLogger) Info(...any)             {}
func (grpcLogger) Infoln(...any)           {}
func (grpcLogger) Infof(string, ...any)    {}
func (g grpcLogger) Warning(args ...any)   { g.print(slog.LevelDebug, fmt.Sprint, args) }
func (g grpcLogger) Warningln(args ...any) { g.print(slog.LevelDebug, fmt.Sprintln, args) }
func (g grpcLogger) Warningf(format string, args ...any) {
	g.print(slog.LevelDebug, sprintf(format), args)
}
func (g grpcLogger) Error(args ...any)   { g.print(slog.LevelWarn, fmt.Sprint, args) }
func (g grpcLogger) Errorln(args ...any) { g.print(slog.LevelWarn, fmt.Sprintln, args) }
func (g grpcLogger) Errorf(format string, args ...any) {
	g.print(slog.LevelWarn, sprintf(format), args)
}

// The Fatal methods exit, as grpclog requires of a logger.
func (g grpcLogger) Fatal(args ...any)                 { g.fatal(fmt.Sprint, args) }
func (g grpcLogger) Fatalln(args ...any)               { g.fatal(fmt.Sprintln, args) }
func (g grpcLogger) Fatalf(format string, args ...any) { g.fatal(sprintf(format), args) }

func (g grpcLogger) fatal(format func(...any) string, args []any) {
	g.print(slog.LevelError, format, args)
	os.Exit(1)
}

// V keeps gRPC's default verbosity, 0; GRPC_GO_LOG_VERBOSITY_LEVEL no longer applies.
func (g grpcLogger) V(l int) bool { return l <= 0 }
