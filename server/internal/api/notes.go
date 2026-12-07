package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) postFrameNote(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 {
		writeErr(w, http.StatusBadRequest, "seq is required")
		return
	}
	var body struct {
		Text   string `json:"text"`
		Origin string `json:"origin"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	caller := s.caller(r)
	text := contract.CleanAgentNotePII(body.Text, s.redactPII(r.Context(), caller.OrgID))
	if text == "" {
		writeErr(w, http.StatusBadRequest, "note is empty")
		return
	}
	if !s.ownRun(w, r, id) {
		return
	}
	got, err := s.accounts.AnnotateFrame(r.Context(), caller, id, seq, text, body.Origin)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		if errors.Is(err, tenant.ErrPastFrame) {
			writeErr(w, http.StatusBadRequest, "seq is past the last frame")
			return
		}
		s.fail(w, err)
		return
	}
	s.invalidateRunCache(id)
	s.notifyLive(s.caller(r).OrgID, "run_updated", id)
	s.enqueueMemoryRun(caller.OrgID, id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "seq": got})
}
