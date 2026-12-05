package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"aegisvision/backend/internal/auth"
	"aegisvision/backend/internal/domain"
)

const (
	// OpsSessionCookieName is the HttpOnly HMAC cookie verified by Nginx auth_request for /ops-logs/.
	OpsSessionCookieName = "aegis_ops_session"
	opsSessionTTL        = 2 * time.Hour
)

// OpsAuthHandler issues short-lived admin session cookies for embedded VictoriaLogs vmui
// and verifies internal Nginx auth_request subrequests for both vmui and compute-node log ingest.
type OpsAuthHandler struct {
	signingKey []byte
	agentToken string
}

// NewOpsAuthHandler constructs an OpsAuthHandler deriving a dedicated HMAC key from jwtSecret.
func NewOpsAuthHandler(jwtSecret, agentToken string) *OpsAuthHandler {
	mac := sha256.Sum256([]byte("aegisvision-ops-session:" + strings.TrimSpace(jwtSecret)))
	return &OpsAuthHandler{
		signingKey: mac[:],
		agentToken: strings.TrimSpace(agentToken),
	}
}

// CreateSession handles POST /api/v1/system/ops-session (admin-only JWT) and sets an HttpOnly cookie for /ops-logs.
func (h *OpsAuthHandler) CreateSession(c *gin.Context) {
	claims, ok := auth.CurrentClaims(c)
	if !ok || claims == nil || claims.Role != domain.RoleAdmin {
		respondErr(c, &domain.AppError{Code: domain.CodeForbidden, Message: "admin role required", HTTPStatus: http.StatusForbidden})
		return
	}

	exp := time.Now().UTC().Add(opsSessionTTL)
	val := h.signSessionToken(claims.UserID, claims.Role, exp)
	secure := c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(OpsSessionCookieName, val, int(opsSessionTTL.Seconds()), "/ops-logs", "", secure, true)

	respondOK(c, gin.H{
		"expires_at": exp.Format(time.RFC3339),
	})
}

// VerifySession handles GET /internal/ops-auth called by Nginx auth_request for /ops-logs/.
func (h *OpsAuthHandler) VerifySession(c *gin.Context) {
	raw, err := c.Cookie(OpsSessionCookieName)
	if err != nil || strings.TrimSpace(raw) == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	if !h.verifySessionToken(raw, time.Now().UTC()) {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	c.Status(http.StatusNoContent)
}

// VerifyAgentToken handles GET /internal/agent-auth called by Nginx auth_request for compute-node Vector ingestion.
func (h *OpsAuthHandler) VerifyAgentToken(c *gin.Context) {
	if h.agentToken == "" {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	provided := strings.TrimSpace(c.GetHeader("X-Agent-Token"))
	if len(provided) != len(h.agentToken) || subtle.ConstantTimeCompare([]byte(provided), []byte(h.agentToken)) != 1 {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *OpsAuthHandler) signSessionToken(userID, role string, exp time.Time) string {
	payload := fmt.Sprintf("%s|%s|%d", userID, role, exp.Unix())
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	mac := hmac.New(sha256.New, h.signingKey)
	_, _ = mac.Write([]byte(encoded))
	sig := hex.EncodeToString(mac.Sum(nil))
	return encoded + "." + sig
}

func (h *OpsAuthHandler) verifySessionToken(raw string, now time.Time) bool {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	mac := hmac.New(sha256.New, h.signingKey)
	_, _ = mac.Write([]byte(parts[0]))
	expectedSig := hex.EncodeToString(mac.Sum(nil))
	if len(parts[1]) != len(expectedSig) || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedSig)) != 1 {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	fields := strings.Split(string(decoded), "|")
	if len(fields) != 3 || fields[0] == "" || fields[1] != domain.RoleAdmin {
		return false
	}
	expUnix, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || now.Unix() > expUnix {
		return false
	}
	return true
}
