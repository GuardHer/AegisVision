package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	agentv1 "aegisvision/backend/gen/go/agent/v1"
)

var safeTokenRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (a *NodeAgent) handleUpgradeNode(ctx context.Context, cmd *agentv1.UpgradeNodeCommand) error {
	updaterURL := strings.TrimRight(strings.TrimSpace(a.nodeUpdaterURL), "/")
	if updaterURL == "" {
		return fmt.Errorf("node updater is not configured on this compute node (set AEGIS_NODE_UPDATER_URL)")
	}
	if strings.TrimSpace(cmd.GetDownloadUrl()) == "" {
		return fmt.Errorf("missing download_url in upgrade_node command")
	}

	upgradeDir := strings.TrimSpace(a.nodeUpgradeDir)
	if upgradeDir == "" {
		upgradeDir = "/var/lib/aegis/upgrades"
	}
	if err := os.MkdirAll(upgradeDir, 0o755); err != nil {
		return fmt.Errorf("create node upgrade dir: %w", err)
	}

	dlCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, cmd.GetDownloadUrl(), nil)
	if err != nil {
		return fmt.Errorf("build download request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download compute-node bundle: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download compute-node bundle returned HTTP %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp(upgradeDir, ".node-upgrade-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp bundle file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, hasher), resp.Body); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("save compute-node bundle: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close compute-node bundle: %w", err)
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if expected := strings.ToLower(strings.TrimSpace(cmd.GetSha256())); expected != "" && actualSHA != expected {
		return fmt.Errorf("bundle sha256 mismatch: expected %s got %s", expected, actualSHA)
	}

	safeVer := safeTokenRe.ReplaceAllString(strings.TrimSpace(cmd.GetTargetVersion()), "_")
	if safeVer == "" {
		safeVer = "latest"
	}
	safeJob := safeTokenRe.ReplaceAllString(strings.TrimSpace(cmd.GetJobId()), "_")
	if safeJob == "" {
		safeJob = fmt.Sprintf("%d", time.Now().Unix())
	}
	finalName := fmt.Sprintf("agent-%s-%s.tar.gz", safeVer, safeJob)
	finalPath := filepath.Join(upgradeDir, finalName)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return fmt.Errorf("finalize compute-node bundle: %w", err)
	}
	cleanup = false

	payload, _ := json.Marshal(map[string]string{
		"bundle_file":    finalName,
		"target_version": cmd.GetTargetVersion(),
	})

	applyCtx, applyCancel := context.WithTimeout(ctx, 20*time.Second)
	defer applyCancel()
	applyReq, err := http.NewRequestWithContext(applyCtx, http.MethodPost, updaterURL+"/internal/updater/apply-node", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build apply-node request: %w", err)
	}
	applyReq.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(a.nodeUpdaterToken); tok != "" {
		applyReq.Header.Set("X-Updater-Token", tok)
	}

	applyResp, err := http.DefaultClient.Do(applyReq)
	if err != nil {
		return fmt.Errorf("invoke host aegis-updater apply-node: %w", err)
	}
	defer func() { _ = applyResp.Body.Close() }()
	if applyResp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(applyResp.Body, 4096))
		return fmt.Errorf("host aegis-updater rejected apply-node (%d): %s", applyResp.StatusCode, strings.TrimSpace(string(raw)))
	}

	a.log.Info("compute-node upgrade handed off to host aegis-updater",
		"job_id", cmd.GetJobId(),
		"target_version", cmd.GetTargetVersion(),
		"bundle_file", finalName,
	)
	return nil
}
