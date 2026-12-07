package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) postUploadToken(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	p := s.caller(r)
	if !p.CanMintTokens() {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to create tokens")
		return
	}
	if !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site token creation is not allowed")
		return
	}
	id := r.PathValue("id")
	if !s.ownRun(w, r, id) {
		return
	}
	var body struct {
		TTL int `json:"ttl_seconds"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body)
	}
	ttl := time.Duration(body.TTL) * time.Second
	plain, exp, err := s.accounts.CreateUploadToken(r.Context(), p, id, ttl)
	if err != nil {
		if errors.Is(err, tenant.ErrScope) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to create tokens")
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{
		"token": plain, "expires_at": exp.UTC().Format(time.RFC3339), "run_id": id,
	})
}

func (s *Server) postCommand(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.ownRun(w, r, id) {
		return
	}
	var body struct {
		Command      string `json:"command"`
		Cwd          string `json:"cwd"`
		Shell        string `json:"shell"`
		Hostname     string `json:"hostname"`
		ExitCode     *int   `json:"exit_code"`
		StartedAt    string `json:"started_at"`
		DurationMS   *int   `json:"duration_ms"`
		Branch       string `json:"branch"`
		ParentBranch string `json:"parent_branch"`
		ForkKind     string `json:"fork_kind"`
		ForkSeq      int    `json:"fork_seq"`
		ForkBranch   string `json:"fork_branch"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	raw := strings.TrimSpace(body.Command)
	if raw == "" {
		writeErr(w, http.StatusBadRequest, "command is empty")
		return
	}
	caller := s.caller(r)
	redacted, was := contract.RedactCommandPII(raw, s.redactPII(r.Context(), caller.OrgID))
	stored, truncated := contract.CapCommand(redacted)
	branch := contract.NormalizeBranch(body.Branch)
	if branch != "" && !contract.ValidActorID(branch) {
		writeErr(w, http.StatusBadRequest, "branch is invalid")
		return
	}
	if body.StartedAt == "" {
		body.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	host := contract.CleanHostname(body.Hostname)
	saved, err := s.accounts.RecordCommand(r.Context(), caller, tenant.CommandInput{
		RunID: id, Command: stored, Truncated: truncated, Redacted: was,
		Cwd: body.Cwd, Shell: body.Shell, Hostname: host, ExitCode: body.ExitCode, StartedAt: body.StartedAt, DurationMS: body.DurationMS,
		Branch: branch, ParentBranch: body.ParentBranch, ForkKind: body.ForkKind, ForkSeq: body.ForkSeq, ForkBranch: body.ForkBranch,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if host != "" {
		s.backfillRunHostname(r.Context(), s.caller(r), id, host)
	}
	s.notifyLive(s.caller(r).OrgID, "run_updated", id)
	writeJSON(w, http.StatusCreated, map[string]any{"seq": saved.Seq, "branch": saved.BranchID, "received_at": saved.ReceivedAt})
}
