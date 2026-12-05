package installer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLoadClusterConfig_ValidatesModeAndDefaults(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "cluster.yaml")
	content := `mode: ha-primary
advertise_ip: 192.168.0.114
peer_updaters:
  - http://192.168.0.124:18090
infra:
  placement:
    postgres: node.role==manager
    minio: node.hostname==ubuntu-server
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := LoadClusterConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadClusterConfig unexpected error: %v", err)
	}
	if cfg.Mode != ModeHAPrimary {
		t.Fatalf("expected mode=%q, got %q", ModeHAPrimary, cfg.Mode)
	}
	if cfg.HTTPPort != 8088 {
		t.Fatalf("expected default http_port=8088, got %d", cfg.HTTPPort)
	}
	if cfg.RegistryPort != 5000 {
		t.Fatalf("expected default registry_port=5000, got %d", cfg.RegistryPort)
	}
	if cfg.InstallDir != "/opt/aegis" {
		t.Fatalf("expected default install_dir=/opt/aegis, got %q", cfg.InstallDir)
	}
	if len(cfg.PeerUpdaters) != 1 || cfg.PeerUpdaters[0] != "http://192.168.0.124:18090" {
		t.Fatalf("unexpected peer_updaters: %+v", cfg.PeerUpdaters)
	}

	badPath := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badPath, []byte("mode: invalid-mode\n"), 0o600); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	if _, err := LoadClusterConfig(badPath); err == nil {
		t.Fatalf("expected error for invalid mode, got nil")
	}
}

func TestGenerateEnv_PreservesExistingSecretsAndFillsMissing(t *testing.T) {
	cfg := ClusterConfig{
		Mode:         ModeHAPrimary,
		AdvertiseIP:  "192.168.0.114",
		HTTPPort:     8088,
		RegistryPort: 5000,
		InstallDir:   "/opt/aegis",
		Version:      "0.1.5",
		PeerUpdaters: []string{"http://192.168.0.124:18090"},
	}

	first, err := GenerateEnv(cfg, nil)
	if err != nil {
		t.Fatalf("GenerateEnv first run: %v", err)
	}
	requiredSecrets := []string{
		"POSTGRES_PASSWORD",
		"REDIS_PASSWORD",
		"RABBITMQ_PASSWORD",
		"MINIO_ROOT_PASSWORD",
		"AEGIS_JWT_SECRET",
		"AEGIS_EVIDENCE_SIGN_SECRET",
		"AEGIS_AGENT_TOKEN",
		"AEGIS_UPDATER_TOKEN",
	}
	for _, k := range requiredSecrets {
		if len(first[k]) < 16 {
			t.Fatalf("expected generated secret %s length >= 16, got %q", k, first[k])
		}
	}
	if first["AEGIS_HA_ENABLED"] != "true" {
		t.Fatalf("expected AEGIS_HA_ENABLED=true, got %q", first["AEGIS_HA_ENABLED"])
	}
	if first["AEGIS_REGISTRY"] != "192.168.0.114:5000" {
		t.Fatalf("expected AEGIS_REGISTRY=192.168.0.114:5000, got %q", first["AEGIS_REGISTRY"])
	}
	if first["AEGIS_INFRA_REGISTRY"] != "192.168.0.114:5000/" {
		t.Fatalf("expected AEGIS_INFRA_REGISTRY=192.168.0.114:5000/, got %q", first["AEGIS_INFRA_REGISTRY"])
	}
	if first["AEGIS_PEER_UPDATER_URLS"] != "http://192.168.0.124:18090" {
		t.Fatalf("expected AEGIS_PEER_UPDATER_URLS set, got %q", first["AEGIS_PEER_UPDATER_URLS"])
	}

	second, err := GenerateEnv(cfg, first)
	if err != nil {
		t.Fatalf("GenerateEnv second run: %v", err)
	}
	for _, k := range requiredSecrets {
		if second[k] != first[k] {
			t.Fatalf("expected existing secret %s to be preserved (%q != %q)", k, second[k], first[k])
		}
	}

	rendered := RenderEnvFile(second)
	parsed := ParseEnvFile(rendered)
	if parsed["POSTGRES_PASSWORD"] != first["POSTGRES_PASSWORD"] {
		t.Fatalf("round-trip ParseEnvFile failed for POSTGRES_PASSWORD")
	}
}

func TestRenderInfraOverrideYAML_SplitPlacement(t *testing.T) {
	placement := map[string]string{
		"postgres": "node.role==manager",
		"redis":    "node.role==manager",
		"rabbitmq": "node.role==manager",
		"minio":        "node.hostname==ubuntu-server",
		"mediamtx":     "node.hostname==ubuntu-server",
		"victorialogs": "node.role==manager",
	}
	out, err := RenderInfraOverrideYAML(placement)
	if err != nil {
		t.Fatalf("RenderInfraOverrideYAML error: %v", err)
	}
	if !strings.Contains(out, "node.hostname==ubuntu-server") {
		t.Fatalf("expected ubuntu-server constraint in YAML:\n%s", out)
	}

	var doc struct {
		Services map[string]struct {
			Deploy struct {
				Placement struct {
					Constraints []string `yaml:"constraints"`
				} `yaml:"placement"`
			} `yaml:"deploy"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal generated YAML: %v", err)
	}
	if got := doc.Services["minio"].Deploy.Placement.Constraints; len(got) != 1 || got[0] != "node.hostname==ubuntu-server" {
		t.Fatalf("unexpected minio constraints: %+v", got)
	}
	if got := doc.Services["postgres"].Deploy.Placement.Constraints; len(got) != 1 || got[0] != "node.role==manager" {
		t.Fatalf("unexpected postgres constraints: %+v", got)
	}

	// Reject unknown service name
	if _, err := RenderInfraOverrideYAML(map[string]string{"unknown_svc": "node.role==manager"}); err == nil {
		t.Fatalf("expected error for unknown infra service")
	}
}

func TestMergeInsecureRegistry_PreservesExistingKeysAndDeduplicates(t *testing.T) {
	// 1. Empty input
	out1, err := MergeInsecureRegistry(nil, "192.168.0.114:5000")
	if err != nil {
		t.Fatalf("empty input merge: %v", err)
	}
	var m1 map[string]any
	if err := json.Unmarshal(out1, &m1); err != nil {
		t.Fatalf("unmarshal out1: %v", err)
	}
	regs1, _ := m1["insecure-registries"].([]any)
	if len(regs1) != 1 || regs1[0] != "192.168.0.114:5000" {
		t.Fatalf("unexpected regs1: %+v", regs1)
	}

	// 2. Preserve existing registry-mirrors & deduplicate
	existing := []byte(`{"registry-mirrors":["https://docker.1ms.run"],"insecure-registries":["192.168.0.114:5000"]}`)
	out2, err := MergeInsecureRegistry(existing, "192.168.0.114:5000")
	if err != nil {
		t.Fatalf("existing merge: %v", err)
	}
	var m2 map[string]any
	if err := json.Unmarshal(out2, &m2); err != nil {
		t.Fatalf("unmarshal out2: %v", err)
	}
	mirrors, _ := m2["registry-mirrors"].([]any)
	if len(mirrors) != 1 || mirrors[0] != "https://docker.1ms.run" {
		t.Fatalf("registry-mirrors was not preserved: %+v", m2)
	}
	regs2, _ := m2["insecure-registries"].([]any)
	if len(regs2) != 1 {
		t.Fatalf("expected deduplicated insecure-registries len=1, got %+v", regs2)
	}
}
