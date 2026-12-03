package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func buildTestBundleTarGz(t *testing.T, manifestContent string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	if manifestContent != "" {
		hdr := &tar.Header{
			Name: "aegisvision-0.1.1-upgrade/manifest.json",
			Mode: 0o644,
			Size: int64(len(manifestContent)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write([]byte(manifestContent)); err != nil {
			t.Fatalf("write tar body: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gz: %v", err)
	}
	return buf.Bytes()
}

func newTestServer(t *testing.T, runner CommandRunner) (*Service, http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	bundlesDir := filepath.Join(root, "bundles")
	stateDir := filepath.Join(root, "state")
	webRoot := filepath.Join(root, "web")
	if err := os.MkdirAll(filepath.Join(webRoot, "releases", "0.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(webRoot, "releases", "0.1.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateContent := "CURRENT_VERSION=0.1.0\nPREVIOUS_VERSION=0.0.9\n"
	if err := os.WriteFile(filepath.Join(stateDir, "version.state"), []byte(stateContent), 0o644); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(Config{
		Token:              "test-secret-token",
		BundlesDir:         bundlesDir,
		StateDir:           stateDir,
		WebRoot:            webRoot,
		UpgradeScript:      "/opt/aegis/repo/deploy/scripts/upgrade.sh",
		AgentUpgradesDir:   filepath.Join(root, "agent-upgrades"),
		AgentUpgradeScript: "/opt/aegis/repo/deploy/scripts/upgrade-agent.sh",
		Runner:             runner,
	})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	return svc, svc.Handler(), root
}

func TestUpdaterAuthMiddleware(t *testing.T) {
	_, handler, _ := newTestServer(t, nil)

	// /healthz should bypass auth
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected /healthz 200, got %d", rec.Code)
	}

	// Missing token -> 401
	req = httptest.NewRequest(http.MethodGet, "/internal/updater/status", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Valid token -> 200
	req = httptest.NewRequest(http.MethodGet, "/internal/updater/status", nil)
	req.Header.Set("X-Updater-Token", "test-secret-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d: %s", rec.Code, rec.Body.String())
	}

	var status StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.CurrentVersion != "0.1.0" || status.PreviousVersion != "0.0.9" {
		t.Fatalf("unexpected versions: %+v", status)
	}
	if len(status.AvailableReleases) != 2 {
		t.Fatalf("expected 2 releases, got %v", status.AvailableReleases)
	}
}

func TestUploadValidateAndDeleteBundle(t *testing.T) {
	_, handler, _ := newTestServer(t, nil)

	// 1. Upload invalid archive (missing manifest.json)
	badData := buildTestBundleTarGz(t, "")
	rec := uploadFileRequest(t, handler, "aegisvision-0.1.1-upgrade.tar.gz", badData)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing manifest, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Upload valid upgrade bundle
	manifest := `{"version":"0.1.1","git_commit":"abc1234","built_at":"2026-12-03T00:00:00Z"}`
	goodData := buildTestBundleTarGz(t, manifest)
	rec = uploadFileRequest(t, handler, "aegisvision-0.1.1-upgrade.tar.gz", goodData)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid bundle, got %d: %s", rec.Code, rec.Body.String())
	}
	var bundle BundleInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &bundle); err != nil {
		t.Fatalf("decode bundle info: %v", err)
	}
	if bundle.Version != "0.1.1" || bundle.Filename != "aegisvision-0.1.1-upgrade.tar.gz" || len(bundle.SHA256) != 64 {
		t.Fatalf("unexpected bundle info: %+v", bundle)
	}

	// 3. Status should list uploaded bundle
	req := httptest.NewRequest(http.MethodGet, "/internal/updater/status", nil)
	req.Header.Set("X-Updater-Token", "test-secret-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var status StatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &status)
	if len(status.UploadedBundles) != 1 || status.UploadedBundles[0].Version != "0.1.1" {
		t.Fatalf("expected 1 uploaded bundle in status, got %+v", status.UploadedBundles)
	}

	// 4. Delete uploaded bundle
	req = httptest.NewRequest(http.MethodDelete, "/internal/updater/bundles/aegisvision-0.1.1-upgrade.tar.gz", nil)
	req.Header.Set("X-Updater-Token", "test-secret-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on delete, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestApplyAndConcurrentLock(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var gotArgs []string
	var mu sync.Mutex

	runner := func(ctx context.Context, script string, args []string, logWriter io.Writer) error {
		mu.Lock()
		gotArgs = append([]string{script}, args...)
		mu.Unlock()
		_, _ = io.WriteString(logWriter, "[step] loading docker images...\n")
		close(started)
		<-release
		_, _ = io.WriteString(logWriter, "[step] upgrade completed!\n")
		return nil
	}

	_, handler, _ := newTestServer(t, runner)

	manifest := `{"version":"0.1.1","git_commit":"abc1234","built_at":"2026-12-03T00:00:00Z"}`
	goodData := buildTestBundleTarGz(t, manifest)
	rec := uploadFileRequest(t, handler, "aegisvision-0.1.1-upgrade.tar.gz", goodData)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload failed: %d", rec.Code)
	}

	// Trigger apply
	req := httptest.NewRequest(http.MethodPost, "/internal/updater/apply", strings.NewReader(`{"bundle_file":"aegisvision-0.1.1-upgrade.tar.gz"}`))
	req.Header.Set("X-Updater-Token", "test-secret-token")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on apply, got %d: %s", rec.Code, rec.Body.String())
	}

	<-started

	// Second concurrent apply must return 409 Conflict
	req2 := httptest.NewRequest(http.MethodPost, "/internal/updater/apply", strings.NewReader(`{"bundle_file":"aegisvision-0.1.1-upgrade.tar.gz"}`))
	req2.Header.Set("X-Updater-Token", "test-secret-token")
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 while job running, got %d: %s", rec2.Code, rec2.Body.String())
	}

	close(release)

	// Poll until job finishes
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		reqS := httptest.NewRequest(http.MethodGet, "/internal/updater/status", nil)
		reqS.Header.Set("X-Updater-Token", "test-secret-token")
		recS := httptest.NewRecorder()
		handler.ServeHTTP(recS, reqS)
		var st StatusResponse
		_ = json.Unmarshal(recS.Body.Bytes(), &st)
		if st.Job != nil && st.Job.Status == JobStatusSucceeded {
			if len(st.Job.Logs) < 2 {
				t.Fatalf("expected logs captured, got %v", st.Job.Logs)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(gotArgs) != 2 || !strings.HasSuffix(gotArgs[1], "aegisvision-0.1.1-upgrade.tar.gz") {
				t.Fatalf("unexpected runner args: %v", gotArgs)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for job to succeed")
}

func TestRollbackArgs(t *testing.T) {
	done := make(chan []string, 1)
	runner := func(ctx context.Context, script string, args []string, logWriter io.Writer) error {
		_, _ = io.WriteString(logWriter, "rolling back...\n")
		done <- args
		return nil
	}
	_, handler, _ := newTestServer(t, runner)

	req := httptest.NewRequest(http.MethodPost, "/internal/updater/rollback", strings.NewReader(`{"target_version":"0.1.0"}`))
	req.Header.Set("X-Updater-Token", "test-secret-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on rollback, got %d: %s", rec.Code, rec.Body.String())
	}

	select {
	case args := <-done:
		if len(args) != 2 || args[0] != "--rollback" || args[1] != "0.1.0" {
			t.Fatalf("unexpected rollback args: %v", args)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rollback runner not invoked")
	}
}

func uploadFileRequest(t *testing.T, handler http.Handler, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/internal/updater/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Updater-Token", "test-secret-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}
