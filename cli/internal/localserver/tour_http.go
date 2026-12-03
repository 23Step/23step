package localserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const localTourDoneKVKey = "local_tour_done"

func (s *Server) isLocalTourDone(ctx context.Context) bool {
	if s == nil || s.store == nil {
		return false
	}
	raw, ok, err := s.store.GetPref(ctx, localTourDoneKVKey)
	if err != nil || !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (s *Server) shouldAutoStartTour(ctx context.Context) bool {
	return !s.isLocalTourDone(ctx)
}

func (s *Server) setLocalTourDone(ctx context.Context, done bool) error {
	val := "0"
	if done {
		val = "1"
	}
	return s.store.SetPref(ctx, localTourDoneKVKey, val)
}

func (s *Server) handleGetTourState(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	done := s.isLocalTourDone(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"tour_done":    done,
		"tour_pending": !done,
	})
}

func (s *Server) handlePostTourState(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if !isSameOriginLocalRequest(r) {
		writeJSONErr(w, http.StatusForbidden, "cross-origin tour update is not allowed")
		return
	}

	var body struct {
		Action string `json:"action"`
		Done   *bool  `json:"done"`
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<10))
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &body); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "invalid json")
			return
		}
	}

	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action == "" {
		if body.Done != nil && !*body.Done {
			action = "reset"
		} else {
			action = "complete"
		}
	}

	var done bool
	switch action {
	case "complete", "skip", "dismiss":
		done = true
	case "reset", "restart":
		done = false
	default:
		writeJSONErr(w, http.StatusBadRequest, "invalid action; expected complete, skip, or reset")
		return
	}

	if err := s.setLocalTourDone(r.Context(), done); err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"action":       action,
		"tour_done":    done,
		"tour_pending": !done,
	})
}
