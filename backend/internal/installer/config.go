package installer

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	ModeSingle    = "single"
	ModeHAPrimary = "ha-primary"
	ModeHAWorker  = "ha-worker"
)

// InfraConfig defines optional base-service placement overrides.
type InfraConfig struct {
	Placement map[string]string `yaml:"placement"`
}

// ClusterConfig is the declarative deployment config for aegisctl init / deploy.
type ClusterConfig struct {
	Mode           string      `yaml:"mode"`
	AdvertiseIP    string      `yaml:"advertise_ip"`
	HTTPPort       int         `yaml:"http_port"`
	RegistryPort   int         `yaml:"registry_port"`
	UpdaterPort    int         `yaml:"updater_port"`
	InstallDir     string      `yaml:"install_dir"`
	Version        string      `yaml:"version"`
	Timezone       string      `yaml:"timezone"`
	InitAdminPass  string      `yaml:"init_admin_password"`
	PeerUpdaters   []string    `yaml:"peer_updaters"`
	WebSyncHosts   []string    `yaml:"web_sync_hosts"`
	Infra          InfraConfig `yaml:"infra"`
}

// ApplyDefaults fills sensible defaults for unset ClusterConfig fields.
func (c *ClusterConfig) ApplyDefaults() {
	if strings.TrimSpace(c.Mode) == "" {
		c.Mode = ModeSingle
	}
	if c.HTTPPort <= 0 {
		c.HTTPPort = 8088
	}
	if c.RegistryPort <= 0 {
		c.RegistryPort = 5000
	}
	if c.UpdaterPort <= 0 {
		c.UpdaterPort = 18090
	}
	if strings.TrimSpace(c.InstallDir) == "" {
		c.InstallDir = "/opt/aegis"
	}
	if strings.TrimSpace(c.Version) == "" {
		c.Version = "0.1.0"
	}
	if strings.TrimSpace(c.Timezone) == "" {
		c.Timezone = "Asia/Shanghai"
	}
	if strings.TrimSpace(c.InitAdminPass) == "" {
		c.InitAdminPass = "Admin@123456"
	}
}

// Validate checks ClusterConfig fields.
func (c ClusterConfig) Validate() error {
	switch c.Mode {
	case ModeSingle, ModeHAPrimary, ModeHAWorker:
	default:
		return fmt.Errorf("invalid cluster mode %q (must be one of: single, ha-primary, ha-worker)", c.Mode)
	}
	if c.HTTPPort < 1 || c.HTTPPort > 65535 {
		return fmt.Errorf("invalid http_port %d", c.HTTPPort)
	}
	if c.RegistryPort < 1 || c.RegistryPort > 65535 {
		return fmt.Errorf("invalid registry_port %d", c.RegistryPort)
	}
	return nil
}

// LoadClusterConfig reads and validates a cluster.yaml file.
func LoadClusterConfig(path string) (ClusterConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ClusterConfig{}, fmt.Errorf("read cluster config %s: %w", path, err)
	}
	var cfg ClusterConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return ClusterConfig{}, fmt.Errorf("parse cluster config %s: %w", path, err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return ClusterConfig{}, err
	}
	return cfg, nil
}

// ParseEnvFile parses simple KEY=VALUE lines from an existing .env file.
func ParseEnvFile(content string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if k != "" {
			out[k] = v
		}
	}
	return out
}

func randomHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// GenerateEnv merges ClusterConfig with existing .env entries, preserving existing secrets.
func GenerateEnv(cfg ClusterConfig, existing map[string]string) (map[string]string, error) {
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	env := make(map[string]string, len(existing)+32)
	for k, v := range existing {
		env[k] = v
	}

	setDefault := func(k, v string) {
		if strings.TrimSpace(env[k]) == "" {
			env[k] = v
		}
	}
	setSecret := func(k string, numBytes int) error {
		if strings.TrimSpace(env[k]) != "" {
			return nil
		}
		sec, err := randomHex(numBytes)
		if err != nil {
			return fmt.Errorf("generate secret %s: %w", k, err)
		}
		env[k] = sec
		return nil
	}

	ip := strings.TrimSpace(cfg.AdvertiseIP)
	if ip == "" {
		ip = "127.0.0.1"
	}

	env["AEGIS_VERSION"] = cfg.Version
	env["AEGIS_WEB_ROOT"] = cfg.InstallDir + "/web"
	env["AEGIS_STATE_DIR"] = cfg.InstallDir + "/state"
	env["AEGIS_BACKUP_DIR"] = cfg.InstallDir + "/backups"
	env["TZ"] = cfg.Timezone
	env["NGINX_HTTP_PORT"] = strconv.Itoa(cfg.HTTPPort)
	setDefault("INGEST_GRPC_PORT", "9090")
	setDefault("MEDIAMTX_RTSP_PORT", "8554")
	setDefault("MEDIAMTX_WEBRTC_MUX_PORT", "8189")
	setDefault("VICTORIALOGS_RETENTION_PERIOD", "30d")
	setDefault("VICTORIALOGS_MAX_DISK", "10GiB")
	setDefault("VICTORIALOGS_FUTURE_RETENTION", "2d")
	setDefault("VICTORIALOGS_MEMORY_PERCENT", "30")
	setDefault("VICTORIALOGS_MAX_QUERY_DURATION", "30s")
	setDefault("VICTORIALOGS_MAX_CONCURRENT_QUERIES", "4")
	setDefault("VICTORIALOGS_LOG_LEVEL", "INFO")
	env["AEGIS_PUBLIC_BASE_URL"] = fmt.Sprintf("http://%s:%d", ip, cfg.HTTPPort)
	env["MEDIAMTX_WEBRTC_ADDITIONAL_HOST"] = ip
	env["AEGIS_UPDATER_URL"] = fmt.Sprintf("http://%s:%d", ip, cfg.UpdaterPort)

	if cfg.Mode == ModeHAPrimary {
		reg := fmt.Sprintf("%s:%d", ip, cfg.RegistryPort)
		env["AEGIS_HA_ENABLED"] = "true"
		env["AEGIS_REGISTRY"] = reg
		env["AEGIS_INFRA_REGISTRY"] = reg + "/"
		env["AEGIS_REGISTRY_PORT"] = strconv.Itoa(cfg.RegistryPort)
	} else {
		env["AEGIS_HA_ENABLED"] = "false"
		if _, ok := existing["AEGIS_REGISTRY"]; !ok {
			env["AEGIS_REGISTRY"] = ""
		}
		if _, ok := existing["AEGIS_INFRA_REGISTRY"]; !ok {
			env["AEGIS_INFRA_REGISTRY"] = ""
		}
	}

	if len(cfg.PeerUpdaters) > 0 {
		env["AEGIS_PEER_UPDATER_URLS"] = strings.Join(cfg.PeerUpdaters, ",")
	}
	if len(cfg.WebSyncHosts) > 0 {
		env["AEGIS_WEB_SYNC_HOSTS"] = strings.Join(cfg.WebSyncHosts, ",")
	}

	setDefault("POSTGRES_DB", "aegisvision")
	setDefault("POSTGRES_USER", "aegis")
	setDefault("RABBITMQ_USER", "aegis")
	setDefault("MINIO_ROOT_USER", "aegis")
	setDefault("S3_BUCKET", "aegis-evidence")
	setDefault("AEGIS_INIT_ADMIN_PASSWORD", cfg.InitAdminPass)

	secretSpecs := []struct {
		key   string
		bytes int
	}{
		{"POSTGRES_PASSWORD", 16},
		{"REDIS_PASSWORD", 16},
		{"RABBITMQ_PASSWORD", 16},
		{"MINIO_ROOT_PASSWORD", 16},
		{"AEGIS_JWT_SECRET", 24},
		{"AEGIS_EVIDENCE_SIGN_SECRET", 24},
		{"AEGIS_AGENT_TOKEN", 24},
		{"AEGIS_UPDATER_TOKEN", 24},
	}
	for _, s := range secretSpecs {
		if err := setSecret(s.key, s.bytes); err != nil {
			return nil, err
		}
	}

	return env, nil
}

// RenderEnvFile renders a deterministic LF-terminated .env file.
func RenderEnvFile(kv map[string]string) string {
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString("# Generated by aegisctl — edit carefully and re-deploy via `aegisctl deploy`\n")
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(kv[k])
		b.WriteByte('\n')
	}
	return b.String()
}
