package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
)

func TestOpsAuth_SessionCookieAndVerify(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := "test-secret-32-bytes-minimum-key!!"
	tm := auth.NewTokenManager(secret, time.Hour)
	adminJWT, _, _, err := tm.IssueAccessToken("u-admin", "admin", domain.RoleAdmin)
	if err != nil {
		t.Fatalf("issue admin jwt: %v", err)
	}
	h := NewOpsAuthHandler(secret, "agent-secret-token")

	r := gin.New()
	r.POST("/api/v1/system/ops-session", auth.AuthMiddleware(tm, nil), auth.RequireRoles(domain.RoleAdmin), h.CreateSession)
	r.GET("/internal/ops-auth", h.VerifySession)
	r.GET("/internal/agent-auth", h.VerifyAgentToken)

	// 1. Admin creates ops session cookie
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/ops-session", nil)
	req.Header.Set("Authorization", "Bearer "+adminJWT)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on create session, got %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	var sessCookie *http.Cookie
	for _, ck := range cookies {
		if ck.Name == OpsSessionCookieName {
			sessCookie = ck
			break
		}
	}
	if sessCookie == nil || !sessCookie.HttpOnly || sessCookie.Path != "/ops-logs" {
		t.Fatalf("expected HttpOnly cookie on /ops-logs, got %+v", sessCookie)
	}

	// 2. Valid cookie passes /internal/ops-auth
	reqVerify := httptest.NewRequest(http.MethodGet, "/internal/ops-auth", nil)
	reqVerify.AddCookie(sessCookie)
	recVerify := httptest.NewRecorder()
	r.ServeHTTP(recVerify, reqVerify)
	if recVerify.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for valid ops session cookie, got %d", recVerify.Code)
	}

	// 3. Missing cookie fails with 401
	reqMissing := httptest.NewRequest(http.MethodGet, "/internal/ops-auth", nil)
	recMissing := httptest.NewRecorder()
	r.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing cookie, got %d", recMissing.Code)
	}

	// 4. Tampered cookie fails with 401
	tampered := *sessCookie
	tampered.Value = strings.TrimSuffix(tampered.Value, "a") + "b"
	if tampered.Value == sessCookie.Value {
		tampered.Value = sessCookie.Value + "x"
	}
	reqTamper := httptest.NewRequest(http.MethodGet, "/internal/ops-auth", nil)
	reqTamper.AddCookie(&tampered)
	recTamper := httptest.NewRecorder()
	r.ServeHTTP(recTamper, reqTamper)
	if recTamper.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tampered cookie, got %d", recTamper.Code)
	}

	// 5. Expired cookie fails with 401
	expiredVal := h.signSessionToken("u-admin", domain.RoleAdmin, time.Now().Add(-1*time.Minute))
	reqExp := httptest.NewRequest(http.MethodGet, "/internal/ops-auth", nil)
	reqExp.AddCookie(&http.Cookie{Name: OpsSessionCookieName, Value: expiredVal})
	recExp := httptest.NewRecorder()
	r.ServeHTTP(recExp, reqExp)
	if recExp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired cookie, got %d", recExp.Code)
	}

	// 6. Non-admin cookie fails with 401
	opVal := h.signSessionToken("u-op", domain.RoleOperator, time.Now().Add(time.Hour))
	reqOp := httptest.NewRequest(http.MethodGet, "/internal/ops-auth", nil)
	reqOp.AddCookie(&http.Cookie{Name: OpsSessionCookieName, Value: opVal})
	recOp := httptest.NewRecorder()
	r.ServeHTTP(recOp, reqOp)
	if recOp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for non-admin cookie, got %d", recOp.Code)
	}

	// 7. Agent token auth_request
	reqAgentOK := httptest.NewRequest(http.MethodGet, "/internal/agent-auth", nil)
	reqAgentOK.Header.Set("X-Agent-Token", "agent-secret-token")
	recAgentOK := httptest.NewRecorder()
	r.ServeHTTP(recAgentOK, reqAgentOK)
	if recAgentOK.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for valid X-Agent-Token, got %d", recAgentOK.Code)
	}

	reqAgentBad := httptest.NewRequest(http.MethodGet, "/internal/agent-auth", nil)
	reqAgentBad.Header.Set("X-Agent-Token", "wrong-token")
	recAgentBad := httptest.NewRecorder()
	r.ServeHTTP(recAgentBad, reqAgentBad)
	if recAgentBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid X-Agent-Token, got %d", recAgentBad.Code)
	}
}
