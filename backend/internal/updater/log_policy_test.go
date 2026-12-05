package updater

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogPolicyValidationAndPersistence(t *testing.T) {
	tmp := t.TempDir()
	envPath := filepath.Join(tmp, ".env")
	if err := os.WriteFile(envPath, []byte("POSTGRES_USER=aegis\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	var capturedArgs []string
	svc, err := NewService(Config{
		Token:      "tok",
		BundlesDir: filepath.Join(tmp, "bundles"),
		StateDir:   filepath.Join(tmp, "state"),
		WebRoot:    filepath.Join(tmp, "web"),
		EnvFile:    envPath,
		DockerArgsApplier: func(_ context.Context, serviceName string, args []string) error {
			if serviceName != "aegis-infra_victorialogs" {
				t.Fatalf("unexpected serviceName: %s", serviceName)
			}
			capturedArgs = append([]string(nil), args...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// 1. Defaults when .env has no VICTORIALOGS_* keys
	def := svc.GetLogPolicy()
	if def.RetentionPeriodDays != 30 || def.MaxDiskGB != 10 || def.FutureRetentionDays != 2 ||
		def.MemoryAllowedPercent != 30 || def.MaxQueryDurationSec != 30 ||
		def.MaxConcurrentQueries != 4 || def.LoggerLevel != "INFO" {
		t.Fatalf("unexpected default LogPolicy: %+v", def)
	}

	// 2. Reject invalid values
	invalids := []LogPolicy{
		{RetentionPeriodDays: 0, MaxDiskGB: 10, FutureRetentionDays: 2, MemoryAllowedPercent: 30, MaxQueryDurationSec: 30, MaxConcurrentQueries: 4, LoggerLevel: "INFO"},
		{RetentionPeriodDays: 366, MaxDiskGB: 10, FutureRetentionDays: 2, MemoryAllowedPercent: 30, MaxQueryDurationSec: 30, MaxConcurrentQueries: 4, LoggerLevel: "INFO"},
		{RetentionPeriodDays: 30, MaxDiskGB: 501, FutureRetentionDays: 2, MemoryAllowedPercent: 30, MaxQueryDurationSec: 30, MaxConcurrentQueries: 4, LoggerLevel: "INFO"},
		{RetentionPeriodDays: 30, MaxDiskGB: 10, FutureRetentionDays: 31, MemoryAllowedPercent: 30, MaxQueryDurationSec: 30, MaxConcurrentQueries: 4, LoggerLevel: "INFO"},
		{RetentionPeriodDays: 30, MaxDiskGB: 10, FutureRetentionDays: 2, MemoryAllowedPercent: 9, MaxQueryDurationSec: 30, MaxConcurrentQueries: 4, LoggerLevel: "INFO"},
		{RetentionPeriodDays: 30, MaxDiskGB: 10, FutureRetentionDays: 2, MemoryAllowedPercent: 30, MaxQueryDurationSec: 4, MaxConcurrentQueries: 4, LoggerLevel: "INFO"},
		{RetentionPeriodDays: 30, MaxDiskGB: 10, FutureRetentionDays: 2, MemoryAllowedPercent: 30, MaxQueryDurationSec: 30, MaxConcurrentQueries: 17, LoggerLevel: "INFO"},
		{RetentionPeriodDays: 30, MaxDiskGB: 10, FutureRetentionDays: 2, MemoryAllowedPercent: 30, MaxQueryDurationSec: 30, MaxConcurrentQueries: 4, LoggerLevel: "DEBUG;rm -rf"},
	}
	for i, bad := range invalids {
		if err := ValidateLogPolicy(bad); err == nil {
			t.Fatalf("case %d: expected validation error for %+v", i, bad)
		}
	}

	// 3. Valid update persists to .env and passes exact flags to docker service update
	next := LogPolicy{
		RetentionPeriodDays:  90,
		MaxDiskGB:            50,
		FutureRetentionDays:  7,
		MemoryAllowedPercent: 40,
		MaxQueryDurationSec:  60,
		MaxConcurrentQueries: 8,
		LoggerLevel:          "WARN",
	}
	if err := svc.UpdateLogPolicy(context.Background(), next); err != nil {
		t.Fatalf("UpdateLogPolicy: %v", err)
	}

	rawEnv, _ := os.ReadFile(envPath)
	envText := string(rawEnv)
	for _, want := range []string{
		"POSTGRES_USER=aegis",
		"VICTORIALOGS_RETENTION_PERIOD=90d",
		"VICTORIALOGS_MAX_DISK=50GiB",
		"VICTORIALOGS_FUTURE_RETENTION=7d",
		"VICTORIALOGS_MEMORY_PERCENT=40",
		"VICTORIALOGS_MAX_QUERY_DURATION=60s",
		"VICTORIALOGS_MAX_CONCURRENT_QUERIES=8",
		"VICTORIALOGS_LOG_LEVEL=WARN",
	} {
		if !strings.Contains(envText, want) {
			t.Fatalf("expected %q in persisted .env:\n%s", want, envText)
		}
	}

	joined := strings.Join(capturedArgs, " ")
	for _, flag := range []string{
		"-retentionPeriod=90d",
		"-retention.maxDiskSpaceUsageBytes=50GiB",
		"-futureRetention=7d",
		"-memory.allowedPercent=40",
		"-search.maxQueryDuration=60s",
		"-search.maxConcurrentRequests=8",
		"-loggerLevel=WARN",
		"-http.pathPrefix=/ops-logs",
		"-storageDataPath=/victoria-logs-data",
	} {
		if !strings.Contains(joined, flag) {
			t.Fatalf("expected flag %q in docker args: %s", flag, joined)
		}
	}

	// Re-read returns updated values
	got := svc.GetLogPolicy()
	if got != next {
		t.Fatalf("expected re-read policy %+v, got %+v", next, got)
	}
}
