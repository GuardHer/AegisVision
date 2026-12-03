package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	agentv1 "aegisvision/backend/gen/go/agent/v1"
)

func TestExecuteCommandUpgradeNode(t *testing.T) {
	bundleContent := []byte("fake-agent-tar-gz-payload")
	sum := sha256.Sum256(bundleContent)
	sumHex := hex.EncodeToString(sum[:])

	downloadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bundleContent)
	}))
	defer downloadSrv.Close()

	var gotToken, gotBundleFile, gotTargetVer string
	updaterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Updater-Token")
		var body struct {
			BundleFile    string `json:"bundle_file"`
			TargetVersion string `json:"target_version"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotBundleFile = body.BundleFile
		gotTargetVer = body.TargetVersion
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"running"}`))
	}))
	defer updaterSrv.Close()

	upgradeDir := t.TempDir()
	ag := NewNodeAgent(NodeAgentDeps{
		NodeID:           "node-1",
		NodeUpdaterURL:   updaterSrv.URL,
		NodeUpdaterToken: "node-secret",
		NodeUpgradeDir:   upgradeDir,
	})

	// 1. Wrong SHA256 must fail
	ackBad := ag.ExecuteCommand(context.Background(), &agentv1.PlatformDownstream{
		Payload: &agentv1.PlatformDownstream_UpgradeNode{
			UpgradeNode: &agentv1.UpgradeNodeCommand{
				CommandId:     "cmd-bad",
				JobId:         "job-1",
				TargetVersion: "0.1.3",
				DownloadUrl:   downloadSrv.URL + "/bundle.tar.gz",
				Sha256:        "0000000000000000000000000000000000000000000000000000000000000000",
			},
		},
	})
	if ackBad.GetAccepted() {
		t.Fatal("expected bad sha256 to be rejected")
	}

	// 2. Valid SHA256 downloads, verifies, and calls host updater
	ackOK := ag.ExecuteCommand(context.Background(), &agentv1.PlatformDownstream{
		Payload: &agentv1.PlatformDownstream_UpgradeNode{
			UpgradeNode: &agentv1.UpgradeNodeCommand{
				CommandId:     "cmd-ok",
				JobId:         "job-2",
				TargetVersion: "0.1.3",
				DownloadUrl:   downloadSrv.URL + "/bundle.tar.gz",
				Sha256:        sumHex,
			},
		},
	})
	if !ackOK.GetAccepted() {
		t.Fatalf("expected accepted ack, got err=%q", ackOK.GetErrorMessage())
	}
	if gotToken != "node-secret" || gotTargetVer != "0.1.3" || gotBundleFile == "" {
		t.Fatalf("unexpected apply-node call: token=%q ver=%q file=%q", gotToken, gotTargetVer, gotBundleFile)
	}
	if _, err := os.Stat(filepath.Join(upgradeDir, gotBundleFile)); err != nil {
		t.Fatalf("staged bundle missing on disk: %v", err)
	}
}
