package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const victoriaLogsServiceName = "aegis-infra_victorialogs"

// ErrInvalidLogPolicy is returned when a VictoriaLogs policy parameter falls outside safe bounds.
var ErrInvalidLogPolicy = errors.New("invalid log policy parameter")

// LogPolicy holds the 7 Web-configurable VictoriaLogs operational parameters.
type LogPolicy struct {
	RetentionPeriodDays  int    `json:"retention_period_days"`
	MaxDiskGB            int    `json:"max_disk_gb"`
	FutureRetentionDays  int    `json:"future_retention_days"`
	MemoryAllowedPercent int    `json:"memory_allowed_percent"`
	MaxQueryDurationSec  int    `json:"max_query_duration_sec"`
	MaxConcurrentQueries int    `json:"max_concurrent_queries"`
	LoggerLevel          string `json:"logger_level"`
}

// DefaultLogPolicy returns the safe production defaults matching stack.infra.yml.
func DefaultLogPolicy() LogPolicy {
	return LogPolicy{
		RetentionPeriodDays:  30,
		MaxDiskGB:            10,
		FutureRetentionDays:  2,
		MemoryAllowedPercent: 30,
		MaxQueryDurationSec:  30,
		MaxConcurrentQueries: 4,
		LoggerLevel:          "INFO",
	}
}

// ValidateLogPolicy enforces strict whitelist and numeric bounds on all 7 parameters.
func ValidateLogPolicy(p LogPolicy) error {
	if p.RetentionPeriodDays < 1 || p.RetentionPeriodDays > 365 {
		return fmt.Errorf("%w: retention_period_days must be between 1 and 365", ErrInvalidLogPolicy)
	}
	if p.MaxDiskGB < 1 || p.MaxDiskGB > 500 {
		return fmt.Errorf("%w: max_disk_gb must be between 1 and 500", ErrInvalidLogPolicy)
	}
	if p.FutureRetentionDays < 1 || p.FutureRetentionDays > 30 {
		return fmt.Errorf("%w: future_retention_days must be between 1 and 30", ErrInvalidLogPolicy)
	}
	if p.MemoryAllowedPercent < 10 || p.MemoryAllowedPercent > 60 {
		return fmt.Errorf("%w: memory_allowed_percent must be between 10 and 60", ErrInvalidLogPolicy)
	}
	if p.MaxQueryDurationSec < 5 || p.MaxQueryDurationSec > 300 {
		return fmt.Errorf("%w: max_query_duration_sec must be between 5 and 300", ErrInvalidLogPolicy)
	}
	if p.MaxConcurrentQueries < 1 || p.MaxConcurrentQueries > 16 {
		return fmt.Errorf("%w: max_concurrent_queries must be between 1 and 16", ErrInvalidLogPolicy)
	}
	switch strings.ToUpper(strings.TrimSpace(p.LoggerLevel)) {
	case "INFO", "WARN", "ERROR":
	default:
		return fmt.Errorf("%w: logger_level must be INFO, WARN, or ERROR", ErrInvalidLogPolicy)
	}
	return nil
}

func (s *Service) resolveEnvFile() string {
	if strings.TrimSpace(s.cfg.EnvFile) != "" {
		return strings.TrimSpace(s.cfg.EnvFile)
	}
	if p := strings.TrimSpace(os.Getenv("AEGIS_ENV_FILE")); p != "" {
		return p
	}
	if _, err := os.Stat("/opt/aegis/deploy/swarm/.env"); err == nil {
		return "/opt/aegis/deploy/swarm/.env"
	}
	return "/opt/aegis/repo/deploy/swarm/.env"
}

// GetLogPolicy reads the active VictoriaLogs policy from .env with safe defaults.
func (s *Service) GetLogPolicy() LogPolicy {
	p := DefaultLogPolicy()
	raw, err := os.ReadFile(s.resolveEnvFile())
	if err != nil {
		return p
	}
	kv := parseSimpleEnv(string(raw))
	if v := parseIntSuffix(kv["VICTORIALOGS_RETENTION_PERIOD"], "d"); v >= 1 && v <= 365 {
		p.RetentionPeriodDays = v
	}
	if v := parseIntSuffix(kv["VICTORIALOGS_MAX_DISK"], "GiB"); v >= 1 && v <= 500 {
		p.MaxDiskGB = v
	}
	if v := parseIntSuffix(kv["VICTORIALOGS_FUTURE_RETENTION"], "d"); v >= 1 && v <= 30 {
		p.FutureRetentionDays = v
	}
	if v := parseIntSuffix(kv["VICTORIALOGS_MEMORY_PERCENT"], ""); v >= 10 && v <= 60 {
		p.MemoryAllowedPercent = v
	}
	if v := parseIntSuffix(kv["VICTORIALOGS_MAX_QUERY_DURATION"], "s"); v >= 5 && v <= 300 {
		p.MaxQueryDurationSec = v
	}
	if v := parseIntSuffix(kv["VICTORIALOGS_MAX_CONCURRENT_QUERIES"], ""); v >= 1 && v <= 16 {
		p.MaxConcurrentQueries = v
	}
	if lvl := strings.ToUpper(strings.TrimSpace(kv["VICTORIALOGS_LOG_LEVEL"])); lvl == "INFO" || lvl == "WARN" || lvl == "ERROR" {
		p.LoggerLevel = lvl
	}
	return p
}

// UpdateLogPolicy validates, persists to .env, and applies the new flags to aegis-infra_victorialogs.
func (s *Service) UpdateLogPolicy(ctx context.Context, p LogPolicy) error {
	p.LoggerLevel = strings.ToUpper(strings.TrimSpace(p.LoggerLevel))
	if err := ValidateLogPolicy(p); err != nil {
		return err
	}

	envPath := s.resolveEnvFile()
	updates := map[string]string{
		"VICTORIALOGS_RETENTION_PERIOD":       fmt.Sprintf("%dd", p.RetentionPeriodDays),
		"VICTORIALOGS_MAX_DISK":               fmt.Sprintf("%dGiB", p.MaxDiskGB),
		"VICTORIALOGS_FUTURE_RETENTION":       fmt.Sprintf("%dd", p.FutureRetentionDays),
		"VICTORIALOGS_MEMORY_PERCENT":         strconv.Itoa(p.MemoryAllowedPercent),
		"VICTORIALOGS_MAX_QUERY_DURATION":     fmt.Sprintf("%ds", p.MaxQueryDurationSec),
		"VICTORIALOGS_MAX_CONCURRENT_QUERIES": strconv.Itoa(p.MaxConcurrentQueries),
		"VICTORIALOGS_LOG_LEVEL":              p.LoggerLevel,
	}
	if err := upsertEnvFile(envPath, updates); err != nil {
		return fmt.Errorf("persist log policy to %s: %w", envPath, err)
	}

	args := buildVictoriaLogsArgs(p)
	applier := s.cfg.DockerArgsApplier
	if applier == nil {
		applier = defaultDockerArgsApplier
	}
	if err := applier(ctx, victoriaLogsServiceName, args); err != nil {
		return fmt.Errorf("apply log policy to %s: %w", victoriaLogsServiceName, err)
	}
	return nil
}

func buildVictoriaLogsArgs(p LogPolicy) []string {
	return []string{
		"-storageDataPath=/victoria-logs-data",
		"-httpListenAddr=:9428",
		"-http.pathPrefix=/ops-logs",
		fmt.Sprintf("-retentionPeriod=%dd", p.RetentionPeriodDays),
		fmt.Sprintf("-retention.maxDiskSpaceUsageBytes=%dGiB", p.MaxDiskGB),
		fmt.Sprintf("-futureRetention=%dd", p.FutureRetentionDays),
		fmt.Sprintf("-memory.allowedPercent=%d", p.MemoryAllowedPercent),
		fmt.Sprintf("-search.maxQueryDuration=%ds", p.MaxQueryDurationSec),
		fmt.Sprintf("-search.maxConcurrentRequests=%d", p.MaxConcurrentQueries),
		fmt.Sprintf("-loggerLevel=%s", p.LoggerLevel),
	}
}

func defaultDockerArgsApplier(ctx context.Context, serviceName string, args []string) error {
	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	// docker service update --args "<arg1> <arg2> ..." <serviceName>
	// All args are strictly validated whitelisted flags with no whitespace or shell metacharacters.
	cmd := exec.CommandContext(runCtx, "docker", "service", "update", "--args", strings.Join(args, " "), serviceName)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func parseSimpleEnv(content string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.Trim(strings.TrimSpace(line[idx+1:]), `"'`)
		out[k] = v
	}
	return out
}

func parseIntSuffix(raw, suffix string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if suffix != "" {
		s = strings.TrimSuffix(s, suffix)
		s = strings.TrimSuffix(s, strings.ToLower(suffix))
	}
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return v
}

func upsertEnvFile(path string, updates map[string]string) error {
	var lines []string
	if raw, err := os.ReadFile(path); err == nil {
		lines = strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	}
	seen := map[string]bool{}
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		idx := strings.IndexByte(trimmed, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(trimmed[:idx])
		if newVal, ok := updates[k]; ok {
			lines[i] = k + "=" + newVal
			seen[k] = true
		}
	}
	// Append missing keys in deterministic order
	keys := []string{
		"VICTORIALOGS_RETENTION_PERIOD",
		"VICTORIALOGS_MAX_DISK",
		"VICTORIALOGS_FUTURE_RETENTION",
		"VICTORIALOGS_MEMORY_PERCENT",
		"VICTORIALOGS_MAX_QUERY_DURATION",
		"VICTORIALOGS_MAX_CONCURRENT_QUERIES",
		"VICTORIALOGS_LOG_LEVEL",
	}
	for _, k := range keys {
		if !seen[k] {
			lines = append(lines, k+"="+updates[k])
		}
	}
	content := strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
