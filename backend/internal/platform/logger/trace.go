package logger

import (
	"context"
	"log/slog"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

type traceIDContextKey struct{}

// HeaderTraceID is the canonical HTTP header for cross-service trace propagation.
const HeaderTraceID = "X-Trace-Id"

// MetadataTraceID is the canonical lowercase gRPC metadata / AMQP header key for trace propagation.
const MetadataTraceID = "x-trace-id"

var validTraceIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

// SanitizeTraceID validates an externally supplied trace identifier against header/log injection.
// Returns empty string if invalid.
func SanitizeTraceID(raw string) string {
	s := strings.TrimSpace(raw)
	if !validTraceIDRe.MatchString(s) {
		return ""
	}
	return s
}

// NewTraceID generates a new time-ordered UUIDv7 trace identifier.
func NewTraceID() string {
	return uuid.Must(uuid.NewV7()).String()
}

// WithTraceID returns a derived context carrying a sanitized trace_id.
// If traceID is invalid, the original ctx is returned unchanged.
func WithTraceID(ctx context.Context, traceID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	clean := SanitizeTraceID(traceID)
	if clean == "" {
		return ctx
	}
	return context.WithValue(ctx, traceIDContextKey{}, clean)
}

// TraceIDFromContext extracts the trace_id stored in ctx, or empty string if absent.
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(traceIDContextKey{}).(string); ok {
		return v
	}
	return ""
}

// EnsureTraceID returns the existing trace_id on ctx or generates and attaches a new UUIDv7.
func EnsureTraceID(ctx context.Context) (context.Context, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if existing := TraceIDFromContext(ctx); existing != "" {
		return ctx, existing
	}
	tid := NewTraceID()
	return context.WithValue(ctx, traceIDContextKey{}, tid), tid
}

// WithContext returns a child logger with trace_id bound when present on ctx.
func WithContext(ctx context.Context, base *slog.Logger) *slog.Logger {
	if base == nil {
		base = slog.Default()
	}
	if tid := TraceIDFromContext(ctx); tid != "" {
		return base.With(slog.String("trace_id", tid))
	}
	return base
}

// traceContextHandler wraps a slog.Handler and automatically attaches trace_id from ctx
// whenever InfoContext/WarnContext/ErrorContext/Log is called and trace_id is not already present.
type traceContextHandler struct {
	inner slog.Handler
}

func (h *traceContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *traceContextHandler) Handle(ctx context.Context, rec slog.Record) error {
	tid := TraceIDFromContext(ctx)
	if tid != "" {
		hasTrace := false
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "trace_id" {
				hasTrace = true
				return false
			}
			return true
		})
		if !hasTrace {
			rec = rec.Clone()
			rec.AddAttrs(slog.String("trace_id", tid))
		}
	}
	return h.inner.Handle(ctx, rec)
}

func (h *traceContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceContextHandler{inner: h.inner.WithAttrs(attrs)}
}

func (h *traceContextHandler) WithGroup(name string) slog.Handler {
	return &traceContextHandler{inner: h.inner.WithGroup(name)}
}
