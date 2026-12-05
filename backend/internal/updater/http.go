package updater

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"aegisvision/backend/internal/platform/logger"
	"aegisvision/backend/internal/version"
)

type applyRequest struct {
	BundleFile string `json:"bundle_file"`
}

type applyNodeRequest struct {
	BundleFile    string `json:"bundle_file"`
	TargetVersion string `json:"target_version"`
}

type rollbackRequest struct {
	TargetVersion string `json:"target_version"`
}

type errorBody struct {
	Error string `json:"error"`
}

// Handler returns the HTTP handler for the host-side aegis-updater daemon.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"version": version.Current("aegis-updater"),
		})
	})

	mux.HandleFunc("GET /internal/updater/status", s.requireAuth(s.handleStatus))
	mux.HandleFunc("GET /internal/updater/cluster-status", s.requireAuth(s.handleClusterStatus))
	mux.HandleFunc("GET /internal/updater/host-metrics", s.requireAuth(s.handleHostMetrics))
	mux.HandleFunc("GET /internal/updater/log-policy", s.requireAuth(s.handleGetLogPolicy))
	mux.HandleFunc("PUT /internal/updater/log-policy", s.requireAuth(s.handleUpdateLogPolicy))
	mux.HandleFunc("POST /internal/updater/upload", s.requireAuth(s.handleUpload))
	mux.HandleFunc("DELETE /internal/updater/bundles/{filename}", s.requireAuth(s.handleDeleteBundle))
	mux.HandleFunc("POST /internal/updater/apply", s.requireAuth(s.handleApply))
	mux.HandleFunc("POST /internal/updater/apply-node", s.requireAuth(s.handleApplyNode))
	mux.HandleFunc("POST /internal/updater/rollback", s.requireAuth(s.handleRollback))
	return mux
}

func (s *Service) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expected := strings.TrimSpace(s.cfg.Token)
		if expected == "" {
			writeJSON(w, http.StatusServiceUnavailable, errorBody{Error: "updater token is not configured"})
			return
		}
		provided := r.Header.Get("X-Updater-Token")
		if len(provided) != len(expected) || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writeJSON(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
			return
		}
		if tid := logger.SanitizeTraceID(r.Header.Get(logger.HeaderTraceID)); tid != "" {
			r = r.WithContext(logger.WithTraceID(r.Context(), tid))
			w.Header().Set(logger.HeaderTraceID, tid)
		}
		next(w, r)
	}
}

func (s *Service) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Status())
}

func (s *Service) handleClusterStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.GetClusterStatus(r.Context()))
}

func (s *Service) handleHostMetrics(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.GetHostMetrics())
}

func (s *Service) handleGetLogPolicy(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.GetLogPolicy())
}

func (s *Service) handleUpdateLogPolicy(w http.ResponseWriter, r *http.Request) {
	var req LogPolicy
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid request body"})
		return
	}
	if err := s.UpdateLogPolicy(r.Context(), req); err != nil {
		if errors.Is(err, ErrInvalidLogPolicy) {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
			return
		}
		s.logger.ErrorContext(r.Context(), "update log policy failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.GetLogPolicy())
}

func (s *Service) handleUpload(w http.ResponseWriter, r *http.Request) {
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "expected multipart/form-data upload"})
		return
	}

	for {
		part, err := mr.NextPart()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "missing file field in upload"})
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		info, saveErr := s.SaveUploadedBundle(part.FileName(), part)
		_ = part.Close()
		if saveErr != nil {
			switch {
			case errors.Is(saveErr, ErrInvalidFilename), errors.Is(saveErr, ErrInvalidBundle):
				writeJSON(w, http.StatusBadRequest, errorBody{Error: saveErr.Error()})
			default:
				s.logger.Error("save uploaded bundle failed", "err", saveErr)
				writeJSON(w, http.StatusInternalServerError, errorBody{Error: "failed to store upgrade bundle"})
			}
			return
		}
		writeJSON(w, http.StatusCreated, info)
		return
	}
}

func (s *Service) handleDeleteBundle(w http.ResponseWriter, r *http.Request) {
	filename := r.PathValue("filename")
	err := s.DeleteBundle(filename)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidFilename):
			writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
		case errors.Is(err, ErrBundleNotFound):
			writeJSON(w, http.StatusNotFound, errorBody{Error: err.Error()})
		case errors.Is(err, ErrJobRunning):
			writeJSON(w, http.StatusConflict, errorBody{Error: err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, errorBody{Error: "failed to delete bundle"})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": filename})
}

func (s *Service) handleApply(w http.ResponseWriter, r *http.Request) {
	var req applyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid request body"})
		return
	}
	job, err := s.StartUpgrade(req.BundleFile)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidFilename):
			writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
		case errors.Is(err, ErrBundleNotFound):
			writeJSON(w, http.StatusNotFound, errorBody{Error: err.Error()})
		case errors.Is(err, ErrJobRunning):
			writeJSON(w, http.StatusConflict, errorBody{Error: err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, errorBody{Error: "failed to start upgrade"})
		}
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Service) handleApplyNode(w http.ResponseWriter, r *http.Request) {
	var req applyNodeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid request body"})
		return
	}
	job, err := s.StartNodeUpgrade(req.BundleFile, req.TargetVersion)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidFilename), errors.Is(err, ErrInvalidVersion):
			writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
		case errors.Is(err, ErrBundleNotFound):
			writeJSON(w, http.StatusNotFound, errorBody{Error: err.Error()})
		case errors.Is(err, ErrJobRunning):
			writeJSON(w, http.StatusConflict, errorBody{Error: err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, errorBody{Error: "failed to start node upgrade"})
		}
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Service) handleRollback(w http.ResponseWriter, r *http.Request) {
	var req rollbackRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	job, err := s.StartRollback(req.TargetVersion)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidVersion):
			writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
		case errors.Is(err, ErrJobRunning):
			writeJSON(w, http.StatusConflict, errorBody{Error: err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, errorBody{Error: "failed to start rollback"})
		}
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
