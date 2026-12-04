package installer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recordedCmd struct {
	Name string
	Args []string
	Env  []string
}

type fakeRunner struct {
	cmds    []recordedCmd
	outputs map[string]string
	errs    map[string]error
}

func (f *fakeRunner) Run(_ context.Context, env []string, name string, args ...string) (string, error) {
	f.cmds = append(f.cmds, recordedCmd{Name: name, Args: append([]string(nil), args...), Env: env})
	key := name + " " + strings.Join(args, " ")
	for prefix, err := range f.errs {
		if strings.HasPrefix(key, prefix) {
			return "", err
		}
	}
	for prefix, out := range f.outputs {
		if strings.HasPrefix(key, prefix) {
			return out, nil
		}
	}
	return "", nil
}

func (f *fakeRunner) hasCmdPrefix(prefix string) bool {
	for _, c := range f.cmds {
		full := c.Name + " " + strings.Join(c.Args, " ")
		if strings.HasPrefix(full, prefix) {
			return true
		}
	}
	return false
}

func TestPreflight_DetectsMissingDocker(t *testing.T) {
	fr := &fakeRunner{
		errs: map[string]error{
			"docker info": errors.New("docker not installed"),
		},
	}
	e := NewEngine(fr, &bytes.Buffer{})
	if err := e.Preflight(context.Background()); err == nil {
		t.Fatalf("expected preflight error when docker info fails")
	}
}

func TestInitHAPrimaryDeferStacks_BootstrapsRegistryAndPushesInfraImages(t *testing.T) {
	bundleDir := t.TempDir()
	installDir := t.TempDir()
	daemonPath := filepath.Join(t.TempDir(), "daemon.json")
	unitPath := filepath.Join(t.TempDir(), "aegis-updater.service")

	// Stage minimal bundle files
	for _, rel := range []string{
		"deploy/swarm/stack.infra.yml",
		"deploy/swarm/stack.app.yml",
		"deploy/swarm/stack.ha.yml",
		"deploy/scripts/upgrade.sh",
		"bundles/infra-images.tar.gz",
		"bundles/aegisvision-0.1.5-upgrade.tar.gz",
		"bin/aegis-updater",
	} {
		p := filepath.Join(bundleDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	fr := &fakeRunner{
		outputs: map[string]string{
			"docker info --format": "inactive",
			"docker swarm join-token -q worker": "SWMTKN-TEST-WORKER",
		},
	}
	var out bytes.Buffer
	e := NewEngine(fr, &out)
	e.DaemonJSONPath = daemonPath
	e.UpdaterUnitPath = unitPath
	e.UpdaterBinDst = filepath.Join(t.TempDir(), "aegis-updater")
	e.SkipSystemd = true

	cfg := ClusterConfig{
		Mode:         ModeHAPrimary,
		AdvertiseIP:  "192.168.0.114",
		HTTPPort:     8088,
		RegistryPort: 5000,
		InstallDir:   installDir,
		Version:      "0.1.5",
	}

	err := e.Init(context.Background(), InitOptions{
		Config:      cfg,
		BundleDir:   bundleDir,
		DeferStacks: true,
	})
	if err != nil {
		t.Fatalf("Init ha-primary --defer-stacks failed: %v", err)
	}

	if !fr.hasCmdPrefix("docker swarm init --advertise-addr 192.168.0.114") {
		t.Fatalf("expected docker swarm init, got cmds: %+v", fr.cmds)
	}
	if !fr.hasCmdPrefix("docker load -i") {
		t.Fatalf("expected docker load for infra-images.tar.gz")
	}
	if !fr.hasCmdPrefix("docker push 192.168.0.114:5000/postgres:16-alpine") {
		t.Fatalf("expected infra images pushed to internal registry:3, got cmds: %+v", fr.cmds)
	}
	if fr.hasCmdPrefix("docker stack deploy") {
		t.Fatalf("did not expect docker stack deploy when DeferStacks=true")
	}
	if !strings.Contains(out.String(), "aegisctl join") || !strings.Contains(out.String(), "SWMTKN-TEST-WORKER") {
		t.Fatalf("expected join instructions printed, got:\n%s", out.String())
	}
}

func TestJoinWorker_MergesDaemonJSONAndJoinsSwarm(t *testing.T) {
	bundleDir := t.TempDir()
	daemonPath := filepath.Join(t.TempDir(), "daemon.json")
	unitPath := filepath.Join(t.TempDir(), "aegis-updater.service")
	if err := os.WriteFile(daemonPath, []byte(`{"registry-mirrors":["https://docker.1ms.run"]}`), 0o644); err != nil {
		t.Fatalf("write daemon.json: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(bundleDir, "bin"), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "bin/aegis-updater"), []byte("bin"), 0o755); err != nil {
		t.Fatalf("write updater: %v", err)
	}

	fr := &fakeRunner{}
	var out bytes.Buffer
	e := NewEngine(fr, &out)
	e.DaemonJSONPath = daemonPath
	e.UpdaterUnitPath = unitPath
	e.UpdaterBinDst = filepath.Join(t.TempDir(), "aegis-updater")
	e.SkipSystemd = true

	err := e.Join(context.Background(), JoinOptions{
		ManagerIP:    "192.168.0.114",
		JoinToken:    "SWMTKN-1-ABC",
		UpdaterToken: "secret-token-1234",
		RegistryPort: 5000,
		BundleDir:    bundleDir,
	})
	if err != nil {
		t.Fatalf("Join failed: %v", err)
	}

	raw, err := os.ReadFile(daemonPath)
	if err != nil {
		t.Fatalf("read merged daemon.json: %v", err)
	}
	if !strings.Contains(string(raw), "192.168.0.114:5000") || !strings.Contains(string(raw), "docker.1ms.run") {
		t.Fatalf("expected merged daemon.json to contain both registry and mirror:\n%s", string(raw))
	}
	if !fr.hasCmdPrefix("docker swarm join --token SWMTKN-1-ABC 192.168.0.114:2377") {
		t.Fatalf("expected docker swarm join command, got: %+v", fr.cmds)
	}
}
