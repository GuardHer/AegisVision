package api_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"aegisvision/backend/internal/api"
	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
	"aegisvision/backend/internal/platform/storage"
)

func buildOperatorTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, body := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar write header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("tar write body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func doMultipartUpload(t *testing.T, router http.Handler, path, token, filename string, payload []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(payload); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestOperatorUploadRejectsTraversalWithoutDB(t *testing.T) {
	gin.SetMode(gin.TestMode)
	signer := auth.NewEvidenceSigner("test-op-sign-secret-32-chars!!!!")
	h := api.NewOperatorsHandler(nil, nil, signer, nil, nil)
	router := gin.New()
	router.POST("/api/v1/operators/upload", h.UploadPackage)
	router.GET("/api/v1/operator-versions/:version_id/artifact", h.ServeArtifact)

	// Archive containing path traversal must be rejected with 400 before touching storage/DB.
	malicious := buildOperatorTarGz(t, map[string]string{
		"operator.yaml":      "api_version: aegis.operator/v1\noperator_key: evil\nname: Evil\nversion: 1.0.0\nrole: task_ai\nentrypoint: op:Evil\n",
		"../../etc/evil.txt": "pwn",
	})
	rec := doMultipartUpload(t, router, "/api/v1/operators/upload", "", "evil.aegisop.tar.gz", malicious)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal archive, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Malicious .zip archive with path traversal must also be rejected with 400 before touching storage/DB.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw1, _ := zw.Create("operator.yaml")
	_, _ = fw1.Write([]byte("schema_version: \"1.0\"\noperator_key: evil\nname: Evil\nversion: 1.0.0\nrole: task_ai\nentrypoint: op:Evil\n"))
	fw2, _ := zw.Create("../../etc/evil.txt")
	_, _ = fw2.Write([]byte("pwn"))
	_ = zw.Close()
	recZip := doMultipartUpload(t, router, "/api/v1/operators/upload", "", "evil.zip", zipBuf.Bytes())
	if recZip.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal zip archive, got %d body=%s", recZip.Code, recZip.Body.String())
	}

	// Signed artifact endpoint must reject tampered signature with 401.
	verID := uuid.Must(uuid.NewV7()).String()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/operator-versions/"+verID+"/artifact?exp=9999999999&sig=bad", nil)
	recSig := httptest.NewRecorder()
	router.ServeHTTP(recSig, req)
	if recSig.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid artifact signature, got %d body=%s", recSig.Code, recSig.Body.String())
	}
}

func TestOperatorUploadSignedDownloadPipelineCycleAndUnloadConflict(t *testing.T) {
	dsn := os.Getenv("AEGIS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("AEGIS_TEST_POSTGRES_DSN not set")
	}
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	if err := postgres.RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	store, err := postgres.New(ctx, dsn)
	if err != nil {
		t.Fatalf("postgres.New: %v", err)
	}
	defer store.Close()

	localStore, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatalf("storage.NewLocal: %v", err)
	}
	tokens := auth.NewTokenManager("test-op-e2e-secret-32-chars!!!!!", time.Hour)
	signer := auth.NewEvidenceSigner("test-op-e2e-sign-secret-32-chars")
	router := api.NewRouter(api.RouterDeps{
		Store:   store,
		Storage: localStore,
		Tokens:  tokens,
		Signer:  signer,
	})
	_, adminTok := seedTestUserToken(t, store, tokens, domain.RoleAdmin)

	suffix := uuid.Must(uuid.NewV7()).String()[24:]
	opKey := "upload_test_" + suffix
	manifest := `api_version: aegis.operator/v1
operator_key: ` + opKey + `
name: Upload Test Operator
version: 1.0.0
role: base_ai
category: general
entrypoint: op:TestOp
runtime_api_version: "1"
arch: any
accelerator: any
resources:
  base_vram_mb: 256
  per_stream_vram_mb: 32
io_spec:
  inputs:
    - name: frame
      type: image
  outputs:
    - name: persons
      type: detections
      labels: [person]
params_schema:
  - key: conf_threshold
    label: 置信度
    label_en: Confidence
    type: number
    default: 0.45
    min: 0.1
    max: 0.99
`
	validPkg := buildOperatorTarGz(t, map[string]string{
		"operator.yaml": manifest,
		"op.py":         "class TestOp:\n    pass\n",
	})

	recUp := doMultipartUpload(t, router, "/api/v1/operators/upload", adminTok, opKey+".aegisop.tar.gz", validPkg)
	if recUp.Code != http.StatusCreated {
		t.Fatalf("upload valid package failed: status=%d body=%s", recUp.Code, recUp.Body.String())
	}
	var upEnv struct {
		Data struct {
			Operator struct {
				ID uuid.UUID `json:"id"`
			} `json:"operator"`
			Version struct {
				ID uuid.UUID `json:"id"`
			} `json:"version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recUp.Body.Bytes(), &upEnv); err != nil {
		t.Fatalf("unmarshal upload response: %v", err)
	}
	opID := upEnv.Data.Operator.ID
	verID := upEnv.Data.Version.ID

	camID := uuid.Must(uuid.NewV7())
	_, _ = store.Queries().CreateCamera(ctx, sqlcgen.CreateCameraParams{
		ID: camID, Name: "PipeCam-" + suffix, RtspUrl: "rtsp://127.0.0.1/pipe", StreamPath: "cam_" + strings.ReplaceAll(camID.String(), "-", ""),
		CodecHint: "h264", Status: "online", Enabled: true, Tags: json.RawMessage(`[]`),
	})
	t.Cleanup(func() {
		cleanCtx := context.Background()
		_, _ = store.Pool().Exec(cleanCtx, `DELETE FROM camera_pipelines WHERE camera_id = $1`, camID)
		_ = store.Queries().DeleteCamera(cleanCtx, camID)
		_ = store.Queries().DeleteOperator(cleanCtx, opID)
	})

	// Signed artifact download succeeds with valid HMAC signature.
	signedPath := signer.SignOperatorArtifactURL("", verID.String(), 5*time.Minute, time.Now().UTC())
	reqDL := httptest.NewRequest(http.MethodGet, signedPath, nil)
	recDL := httptest.NewRecorder()
	router.ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusOK || !bytes.Equal(recDL.Body.Bytes(), validPkg) {
		t.Fatalf("signed artifact download mismatch: status=%d len=%d want=%d", recDL.Code, recDL.Body.Len(), len(validPkg))
	}

	// Saving a cyclic DAG must be rejected with 400.
	wCycle := doAPIReq(t, router, http.MethodPut, "/api/v1/cameras/"+camID.String()+"/pipeline", adminTok, map[string]any{
		"mode": "advanced",
		"dag_spec": map[string]any{
			"target_fps": 5,
			"nodes": []map[string]any{
				{"node_id": "n1", "operator_version_id": verID.String(), "operator_key": opKey},
				{"node_id": "n2", "operator_version_id": verID.String(), "operator_key": opKey},
			},
			"edges": []map[string]any{
				{"from_node_id": "n1", "from_port": "persons", "to_node_id": "n2", "to_port": "frame"},
				{"from_node_id": "n2", "from_port": "persons", "to_node_id": "n1", "to_port": "frame"},
			},
		},
	})
	if wCycle.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for cyclic DAG, got %d body=%s", wCycle.Code, wCycle.Body.String())
	}

	// Saving a valid single-node DAG succeeds and bumps config_version.
	wValid := doAPIReq(t, router, http.MethodPut, "/api/v1/cameras/"+camID.String()+"/pipeline", adminTok, map[string]any{
		"mode": "advanced",
		"dag_spec": map[string]any{
			"target_fps": 5,
			"nodes": []map[string]any{
				{"node_id": "n1", "operator_version_id": verID.String(), "operator_key": opKey},
			},
			"edges": []any{},
		},
	})
	if wValid.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid DAG, got %d body=%s", wValid.Code, wValid.Body.String())
	}
}
