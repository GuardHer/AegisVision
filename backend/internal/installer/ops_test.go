package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveServiceName(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		systemd bool
		wantErr bool
	}{
		{"api", "aegis-app_aegis-api", false, false},
		{"aegis-api", "aegis-app_aegis-api", false, false},
		{"aegis-app_aegis-api", "aegis-app_aegis-api", false, false},
		{"ingest", "aegis-app_aegis-ingest", false, false},
		{"scheduler", "aegis-app_aegis-scheduler", false, false},
		{"ws", "aegis-app_aegis-ws", false, false},
		{"dispatcher", "aegis-app_aegis-dispatcher", false, false},
		{"registry", "aegis-app_registry", false, false},
		{"postgres", "aegis-infra_postgres", false, false},
		{"pg", "aegis-infra_postgres", false, false},
		{"redis", "aegis-infra_redis", false, false},
		{"rabbitmq", "aegis-infra_rabbitmq", false, false},
		{"minio", "aegis-infra_minio", false, false},
		{"mediamtx", "aegis-infra_mediamtx", false, false},
		{"nginx", "aegis-infra_nginx", false, false},
		{"updater", "aegis-updater", true, false},
		{"aegis-updater", "aegis-updater", true, false},
		{"not-a-service", "", false, true},
	}
	for _, tc := range cases {
		got, isSys, err := ResolveServiceName(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ResolveServiceName(%q): expected error, got %q", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ResolveServiceName(%q): unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want || isSys != tc.systemd {
			t.Errorf("ResolveServiceName(%q) = (%q, %v), want (%q, %v)", tc.in, got, isSys, tc.want, tc.systemd)
		}
	}
}

func TestRedactEnv(t *testing.T) {
	in := map[string]string{
		"AEGIS_PUBLIC_BASE_URL": "http://192.168.0.114:8088",
		"POSTGRES_PASSWORD":     "super-secret-pw",
		"AEGIS_JWT_SECRET":      "jwt-secret-xyz",
		"AEGIS_AGENT_TOKEN":     "tok-123",
		"AEGIS_UPDATER_TOKEN":   "upd-456",
		"TZ":                    "Asia/Shanghai",
	}
	out := RedactEnv(in)
	if out["AEGIS_PUBLIC_BASE_URL"] != "http://192.168.0.114:8088" || out["TZ"] != "Asia/Shanghai" {
		t.Fatalf("non-secret values should remain intact: %+v", out)
	}
	for _, k := range []string{"POSTGRES_PASSWORD", "AEGIS_JWT_SECRET", "AEGIS_AGENT_TOKEN", "AEGIS_UPDATER_TOKEN"} {
		if out[k] != "***REDACTED***" {
			t.Fatalf("expected %s to be redacted, got %q", k, out[k])
		}
	}
}

func TestScaleServices_UpdatesSwarmAndEnv(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("AEGIS_API_REPLICAS=2\nPOSTGRES_DB=aegisvision\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	fr := &fakeRunner{}
	var out bytes.Buffer
	e := NewEngine(fr, &out)
	err := e.Scale(context.Background(), envPath, []string{"api=3", "ingest=4"})
	if err != nil {
		t.Fatalf("Scale failed: %v", err)
	}

	if !fr.hasCmdPrefix("docker service scale aegis-app_aegis-api=3") {
		t.Fatalf("expected docker service scale for api=3, got: %+v", fr.cmds)
	}
	if !fr.hasCmdPrefix("docker service scale aegis-app_aegis-ingest=4") {
		t.Fatalf("expected docker service scale for ingest=4, got: %+v", fr.cmds)
	}

	raw, _ := os.ReadFile(envPath)
	parsed := ParseEnvFile(string(raw))
	if parsed["AEGIS_API_REPLICAS"] != "3" || parsed["AEGIS_INGEST_REPLICAS"] != "4" {
		t.Fatalf("expected .env updated with new replica counts, got: %+v", parsed)
	}

	// Reject stateful infra scaling
	if err := e.Scale(context.Background(), envPath, []string{"postgres=2"}); err == nil {
		t.Fatalf("expected error when scaling stateful postgres")
	}
	// Reject zero replicas
	if err := e.Scale(context.Background(), envPath, []string{"api=0"}); err == nil {
		t.Fatalf("expected error when scaling api=0")
	}
}

func TestJoinToken_PrintsWorkerAndAgentCommands(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	envContent := `AEGIS_PUBLIC_BASE_URL=http://192.168.0.114:8088
AEGIS_UPDATER_TOKEN=upd-tok-999
AEGIS_AGENT_TOKEN=agt-tok-888
AEGIS_REGISTRY_PORT=5000
MEDIAMTX_WEBRTC_ADDITIONAL_HOST=192.168.0.114
`
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	fr := &fakeRunner{
		outputs: map[string]string{
			"docker swarm join-token -q worker": "SWMTKN-1-WORKER-XYZ",
		},
	}
	var out bytes.Buffer
	e := NewEngine(fr, &out)
	if err := e.PrintJoinTokens(context.Background(), envPath); err != nil {
		t.Fatalf("PrintJoinTokens failed: %v", err)
	}
	txt := out.String()
	for _, want := range []string{"SWMTKN-1-WORKER-XYZ", "upd-tok-999", "agt-tok-888", "192.168.0.114", "aegisctl join", "install-agent.sh"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, txt)
		}
	}
}

func TestDoctor_ReportsChecks(t *testing.T) {
	fr := &fakeRunner{
		outputs: map[string]string{
			"docker info --format": "active",
			"docker node ls":       "node1 Ready Active Leader",
			"docker service ls":    "aegis-app_aegis-api 2/2",
			"systemctl is-active":  "active",
		},
	}
	var out bytes.Buffer
	e := NewEngine(fr, &out)
	e.DaemonJSONPath = filepath.Join(t.TempDir(), "daemon.json")
	_ = os.WriteFile(e.DaemonJSONPath, []byte(`{"insecure-registries":["192.168.0.114:5000"]}`), 0o644)

	report := e.Doctor(context.Background(), "")
	if len(report.Checks) < 4 {
		t.Fatalf("expected at least 4 doctor checks, got %d", len(report.Checks))
	}
	if !strings.Contains(out.String(), "[OK]") {
		t.Fatalf("expected [OK] in doctor output:\n%s", out.String())
	}
}

func TestDiag_CreatesRedactedTarGzArchive(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	_ = os.WriteFile(envPath, []byte("POSTGRES_PASSWORD=topsecret\nTZ=Asia/Shanghai\n"), 0o600)
	outTar := filepath.Join(dir, "diag.tar.gz")

	fr := &fakeRunner{
		outputs: map[string]string{
			"docker node ls":    "node1 Ready",
			"docker service ls": "aegis-app_aegis-api 2/2",
		},
	}
	var out bytes.Buffer
	e := NewEngine(fr, &out)
	if err := e.CollectDiag(context.Background(), envPath, outTar, 50); err != nil {
		t.Fatalf("CollectDiag failed: %v", err)
	}

	f, err := os.Open(outTar)
	if err != nil {
		t.Fatalf("open diag archive: %v", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar read: %v", err)
		}
		b, _ := io.ReadAll(tr)
		files[hdr.Name] = string(b)
	}

	envRedacted, ok := files["env.redacted.txt"]
	if !ok {
		t.Fatalf("expected env.redacted.txt in diag tarball, got files: %v", files)
	}
	if strings.Contains(envRedacted, "topsecret") || !strings.Contains(envRedacted, "***REDACTED***") {
		t.Fatalf("expected POSTGRES_PASSWORD redacted in diag tarball:\n%s", envRedacted)
	}
	if _, ok := files["swarm-nodes.txt"]; !ok {
		t.Fatalf("expected swarm-nodes.txt in diag tarball")
	}
}
