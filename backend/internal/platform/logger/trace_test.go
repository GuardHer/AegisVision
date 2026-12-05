package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTraceIDContextAndSanitize(t *testing.T) {
	if got := TraceIDFromContext(context.Background()); got != "" {
		t.Fatalf("expected empty trace_id on bare context, got %q", got)
	}

	ctx, tid := EnsureTraceID(context.Background())
	if tid == "" || len(tid) < 16 {
		t.Fatalf("expected generated UUIDv7 trace_id, got %q", tid)
	}
	if got := TraceIDFromContext(ctx); got != tid {
		t.Fatalf("TraceIDFromContext mismatch: got %q want %q", got, tid)
	}

	// EnsureTraceID preserves an existing trace_id
	ctx2, tid2 := EnsureTraceID(ctx)
	if tid2 != tid || TraceIDFromContext(ctx2) != tid {
		t.Fatalf("expected EnsureTraceID to preserve existing trace_id %q, got %q", tid, tid2)
	}

	// SanitizeTraceID rejects control chars, spaces, too short, and accepts valid IDs
	bad := []string{"", "short", "has space 12345", "bad\ninject1234", "bad\r\nheader", strings.Repeat("a", 65)}
	for _, b := range bad {
		if got := SanitizeTraceID(b); got != "" {
			t.Fatalf("expected SanitizeTraceID(%q) == \"\", got %q", b, got)
		}
	}
	if got := SanitizeTraceID("01939b00-1234-7abc-8def-0123456789ab"); got != "01939b00-1234-7abc-8def-0123456789ab" {
		t.Fatalf("expected valid UUIDv7 accepted, got %q", got)
	}
}

func TestLoggerAutoInjectsTraceIDFromContext(t *testing.T) {
	var buf bytes.Buffer
	log := New(Options{
		Service: "aegis-api",
		Format:  "json",
		Writer:  &buf,
	})

	ctx := WithTraceID(context.Background(), "trace-abc-12345678")
	log.InfoContext(ctx, "hello trace", "camera_id", "cam-1")

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("unmarshal json log: %v (raw=%s)", err, buf.String())
	}
	if entry["service"] != "aegis-api" {
		t.Fatalf("expected service=aegis-api, got %v", entry["service"])
	}
	if entry["trace_id"] != "trace-abc-12345678" {
		t.Fatalf("expected trace_id=trace-abc-12345678, got %v", entry["trace_id"])
	}
	if entry["camera_id"] != "cam-1" {
		t.Fatalf("expected camera_id=cam-1, got %v", entry["camera_id"])
	}

	// Explicit trace_id attr should not duplicate the key
	buf.Reset()
	log.InfoContext(ctx, "explicit trace", "trace_id", "trace-abc-12345678")
	if count := strings.Count(buf.String(), `"trace_id"`); count != 1 {
		t.Fatalf("expected exactly 1 trace_id key, got %d in %s", count, buf.String())
	}
}
