package version

import (
	"strings"
	"testing"
)

func TestCurrentReturnsMetadata(t *testing.T) {
	info := Current("aegis-api")
	if info.Service != "aegis-api" {
		t.Fatalf("expected service aegis-api, got %q", info.Service)
	}
	if info.Version == "" {
		t.Fatal("expected non-empty version")
	}
	if info.GitCommit == "" {
		t.Fatal("expected non-empty git commit")
	}
	if !strings.HasPrefix(info.GoVersion, "go") {
		t.Fatalf("expected go version prefix, got %q", info.GoVersion)
	}
	if !strings.Contains(info.String(), "aegis-api") || !strings.Contains(info.String(), info.Version) {
		t.Fatalf("unexpected String() output: %q", info.String())
	}
}
