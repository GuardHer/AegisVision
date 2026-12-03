package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
)

func TestUpgradeHandlerUnconfigured(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokens := auth.NewTokenManager("test-jwt-secret", 0)
	adminTok, _, _, err := tokens.IssueAccessToken("u-admin", "admin", domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	r := NewRouter(RouterDeps{
		Store:  &postgres.Store{},
		Tokens: tokens,
	})

	// Status returns 200 with configured=false when updater is not configured
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrade/status", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := env.Data["configured"].(bool); cfg {
		t.Fatalf("expected configured=false, got %v", env.Data)
	}

	// Apply returns 503 when updater is not configured
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/system/upgrade/apply", strings.NewReader(`{"bundle_file":"a.tar.gz"}`))
	req2.Header.Set("Authorization", "Bearer "+adminTok)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestUpgradeHandlerRBACAndProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var seenToken, seenPath, seenMethod string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.Header.Get("X-Updater-Token")
		seenPath = r.URL.Path
		seenMethod = r.Method
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"configured":true,"current_version":"0.1.0","available_releases":["0.1.0"],"uploaded_bundles":[]}`))
	}))
	defer upstream.Close()

	tokens := auth.NewTokenManager("test-jwt-secret", 0)
	viewerTok, _, _, _ := tokens.IssueAccessToken("u-viewer", "viewer", domain.RoleViewer)
	adminTok, _, _, _ := tokens.IssueAccessToken("u-admin", "admin", domain.RoleAdmin)

	r := NewRouter(RouterDeps{
		Store:        &postgres.Store{},
		Tokens:       tokens,
		UpdaterURL:   upstream.URL,
		UpdaterToken: "secret-updater-token",
	})

	// Viewer must be rejected with 403
	reqV := httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrade/status", nil)
	reqV.Header.Set("Authorization", "Bearer "+viewerTok)
	recV := httptest.NewRecorder()
	r.ServeHTTP(recV, reqV)
	if recV.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer, got %d", recV.Code)
	}

	// Admin proxies to upstream with X-Updater-Token
	reqA := httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrade/status", nil)
	reqA.Header.Set("Authorization", "Bearer "+adminTok)
	recA := httptest.NewRecorder()
	r.ServeHTTP(recA, reqA)
	if recA.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin, got %d: %s", recA.Code, recA.Body.String())
	}
	if seenToken != "secret-updater-token" || seenPath != "/internal/updater/status" || seenMethod != http.MethodGet {
		t.Fatalf("unexpected proxy call: token=%q path=%q method=%q", seenToken, seenPath, seenMethod)
	}
}
