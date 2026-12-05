package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/updater"
)

func TestLogPolicyHandler_GetAndUpdateProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stored := updater.DefaultLogPolicy()
	mockUpdater := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Updater-Token") != "tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(stored)
		case http.MethodPut:
			var next updater.LogPolicy
			if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			stored = next
			_ = json.NewEncoder(w).Encode(stored)
		}
	}))
	defer mockUpdater.Close()

	h := NewLogPolicyHandler(nil, mockUpdater.URL, "tok-1", nil)
	r := gin.New()
	r.GET("/api/v1/system/log-policy", h.Get)
	r.PUT("/api/v1/system/log-policy", h.Update)

	// 1. Invalid policy rejected with 400 before hitting updater
	badBody := []byte(`{"retention_period_days":0,"max_disk_gb":10,"future_retention_days":2,"memory_allowed_percent":30,"max_query_duration_sec":30,"max_concurrent_queries":4,"logger_level":"INFO"}`)
	reqBad := httptest.NewRequest(http.MethodPut, "/api/v1/system/log-policy", bytes.NewReader(badBody))
	recBad := httptest.NewRecorder()
	r.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid policy, got %d body=%s", recBad.Code, recBad.Body.String())
	}

	// 2. Valid update succeeds
	goodBody := []byte(`{"retention_period_days":60,"max_disk_gb":25,"future_retention_days":5,"memory_allowed_percent":35,"max_query_duration_sec":45,"max_concurrent_queries":6,"logger_level":"WARN"}`)
	reqPut := httptest.NewRequest(http.MethodPut, "/api/v1/system/log-policy", bytes.NewReader(goodBody))
	recPut := httptest.NewRecorder()
	r.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusOK {
		t.Fatalf("expected 200 on update, got %d body=%s", recPut.Code, recPut.Body.String())
	}

	// 3. GET reflects updated values
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/system/log-policy", nil)
	recGet := httptest.NewRecorder()
	r.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("expected 200 on get, got %d", recGet.Code)
	}
	var env struct {
		Data struct {
			UpdaterConnected bool              `json:"updater_connected"`
			Policy           updater.LogPolicy `json:"policy"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !env.Data.UpdaterConnected || env.Data.Policy.RetentionPeriodDays != 60 || env.Data.Policy.LoggerLevel != "WARN" {
		t.Fatalf("unexpected get response: %+v", env.Data)
	}
}
