package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/version"
)

func TestSystemVersionEndpointAndHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewRouter(RouterDeps{Store: &postgres.Store{}})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/version", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Aegis-Version"); got != version.Current("aegis-api").Version {
		t.Fatalf("expected X-Aegis-Version=%q, got %q", version.Current("aegis-api").Version, got)
	}

	var payload version.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal version response: %v", err)
	}
	if payload.Service != "aegis-api" {
		t.Fatalf("expected service aegis-api, got %q", payload.Service)
	}
	if payload.Version == "" {
		t.Fatal("expected non-empty version")
	}
}
