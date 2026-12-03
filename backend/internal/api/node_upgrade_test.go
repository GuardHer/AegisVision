package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/storage"
)

func buildNodeBundleTarGz(t *testing.T, manifest string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if manifest != "" {
		if err := tw.WriteHeader(&tar.Header{
			Name: "manifest.json",
			Mode: 0o644,
			Size: int64(len(manifest)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(manifest)); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestNodeUpgradeBundleUploadAndSignedDownload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokens := auth.NewTokenManager("test-jwt-secret", 0)
	adminTok, _, _, _ := tokens.IssueAccessToken("u-admin", "admin", domain.RoleAdmin)
	signer := auth.NewEvidenceSigner("test-sign-secret")
	localStore, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	r := NewRouter(RouterDeps{
		Store:         &postgres.Store{},
		Tokens:        tokens,
		Storage:       localStore,
		Signer:        signer,
		PublicBaseURL: "http://127.0.0.1:8088",
	})

	// 1. Reject non-compute-node manifest
	badTar := buildNodeBundleTarGz(t, `{"bundle_type":"platform","version":"0.1.3"}`)
	rec := postMultipartBundle(t, r, adminTok, "aegisvision-agent-0.1.3-cpu.tar.gz", badTar)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-compute-node bundle, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Accept valid compute-node bundle
	goodTar := buildNodeBundleTarGz(t, `{"bundle_type":"compute-node","version":"0.1.3","variant":"cpu","git_commit":"abc1234"}`)
	rec = postMultipartBundle(t, r, adminTok, "aegisvision-agent-0.1.3-cpu.tar.gz", goodTar)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid compute-node bundle, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. List bundles returns uploaded bundle
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/system/node-upgrade/bundles", nil)
	reqList.Header.Set("Authorization", "Bearer "+adminTok)
	recList := httptest.NewRecorder()
	r.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 on list, got %d", recList.Code)
	}
	var env struct {
		Data []NodeBundleInfo `json:"data"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Data) != 1 || env.Data[0].Version != "0.1.3" || env.Data[0].Variant != "cpu" {
		t.Fatalf("unexpected bundle list: %+v", env.Data)
	}

	// 4. Signed download succeeds; tampered signature returns 401
	h := NewNodeUpgradeHandler(&postgres.Store{}, nil, nil, localStore, signer, "http://127.0.0.1:8088", nil)
	signedURL := h.signBundleDownloadURL("aegisvision-agent-0.1.3-cpu.tar.gz", 5*time.Minute)
	reqDL := httptest.NewRequest(http.MethodGet, signedURL, nil)
	recDL := httptest.NewRecorder()
	r.ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusOK || !bytes.Equal(recDL.Body.Bytes(), goodTar) {
		t.Fatalf("expected signed download 200 with exact bytes, got %d (len=%d)", recDL.Code, recDL.Body.Len())
	}

	reqBadDL := httptest.NewRequest(http.MethodGet, "/api/v1/system/node-upgrade/bundles/aegisvision-agent-0.1.3-cpu.tar.gz/download?exp=9999999999&sig=deadbeef", nil)
	recBadDL := httptest.NewRecorder()
	r.ServeHTTP(recBadDL, reqBadDL)
	if recBadDL.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid signature, got %d", recBadDL.Code)
	}
}

func postMultipartBundle(t *testing.T, r http.Handler, token, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/node-upgrade/bundles", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}
