package localserver

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	otelmap "github.com/23Step/23step/cli/pkg/otel"
	"github.com/23Step/23step/cli/pkg/watchtower"
)

const (
	otelMaxBody  = 2 << 20
	imageMaxBody = 24 << 20
)

// Config configures the standalone local 23step server.
type Config struct {
	DataDir         string
	PublicBase      string // optional override; auto-derived from request Host when empty
	Token           string // optional bearer token; empty allows keyless loopback access
	RedactPII       bool   // redact secrets + PII by default
	Retain          time.Duration
	MaxDiskBytes    int64
	StaleRunTimeout time.Duration // inactivity timeout before auto-finalizing open runs (0 = default 30m, <0 = disabled)
	Version         string
	PrefsFile       string // optional shared ~/.config/23step/preferences.json path for syncing showProgressBar
}

// Server serves the local single-user 23step API, OTLP receiver, SSE hub, MCP server, and embedded replay UI.
type Server struct {
	store          *Store
	cfg            Config
	hub            *liveHub
	mux            *http.ServeMux
	staleTimeout   time.Duration
	staleReapMu    sync.Mutex
	lastStaleReap  time.Time
	mcpFenceOnce   sync.Once
	mcpFenceKey    [32]byte
	mcpFPCache     sync.Map
	openHarnessURL func(ctx context.Context, safeURL string) error
	localHostname  string
	launchHomeDir  string
	launchLogDir   string
	launchLookPath func(string) (string, error)
	launchCSRF     string
	wtMu           sync.Mutex
	wtEngine       *watchtower.Engine
	wtEngineETag   string
	wtBundle       watchtower.ConfigBundle
	uqWaitMu       sync.Mutex
	uqWaiters      map[string]map[chan struct{}]struct{}
}

// New opens the local store and builds the HTTP server handler.
func New(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.DataDir) == "" {
		dir, err := DefaultDataDir()
		if err != nil {
			return nil, err
		}
		cfg.DataDir = dir
	}
	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	var csrfBuf [32]byte
	if _, err := rand.Read(csrfBuf[:]); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("generate launch csrf token: %w", err)
	}
	s := &Server{
		store:        store,
		cfg:          cfg,
		hub:          newLiveHub(),
		mux:          http.NewServeMux(),
		staleTimeout: ResolveStaleRunTimeout(cfg.StaleRunTimeout, resolveLocalStaleEnv()),
		launchCSRF:   hex.EncodeToString(csrfBuf[:]),
	}
	s.routes()
	return s, nil
}

// LaunchCSRFToken returns the per-process CSRF token required on keyless local launch POSTs.
func (s *Server) LaunchCSRFToken() string { return s.launchCSRF }

// Store returns the underlying local store.
func (s *Server) Store() *Store { return s.store }

// Close releases store resources.
func (s *Server) Close() error { return s.store.Close() }

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler { return s.mux }

// StartPruner runs periodic retention/disk cleanup until ctx is canceled.
func (s *Server) StartPruner(ctx context.Context) {
	if s.cfg.Retain <= 0 && s.cfg.MaxDiskBytes <= 0 {
		return
	}
	go func() {
		_, _ = s.store.Prune(ctx, s.cfg.Retain, s.cfg.MaxDiskBytes)
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_, _ = s.store.Prune(ctx, s.cfg.Retain, s.cfg.MaxDiskBytes)
			}
		}
	}()
}

// IsLoopbackAddr reports whether addr binds exclusively to localhost / 127.0.0.1 / ::1.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		host = strings.TrimSpace(addr)
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /health", s.handleHealth)

	// Standard OTLP ingest (traces + logs, protobuf or JSON, hex or base64 IDs).
	m.HandleFunc("POST /v1/traces", s.handleOTLPTraces)
	m.HandleFunc("POST /v1/logs", s.handleOTLPLogs)

	// Local Streamable HTTP MCP server for token-efficient cross-harness context sharing.
	m.HandleFunc("POST /mcp", s.handleMCP)
	m.HandleFunc("OPTIONS /mcp", s.handleMCPPreflight)

	// Daemon & direct SDK capture contract.
	m.HandleFunc("POST /runs", s.handlePostRun)
	m.HandleFunc("GET /runs/reconcile/open", s.handleOpenReconcile)
	m.HandleFunc("POST /runs/reconcile", s.handlePostReconcile)
	m.HandleFunc("POST /sessions/launches/claim", s.handleClaimSessionLaunches)
	m.HandleFunc("POST /sessions/launches/{id}/status", s.handleUpdateSessionLaunchStatus)
	m.HandleFunc("POST /runs/{id}/frames", s.handlePostFrames)
	m.HandleFunc("POST /runs/{id}/frames/{seq}/note", s.handlePostFrameNote)
	m.HandleFunc("POST /runs/{id}/artifacts", s.handlePostArtifact)
	m.HandleFunc("POST /runs/{id}/heartbeat", s.handleHeartbeat)
	m.HandleFunc("POST /runs/{id}/finalize", s.handleFinalize)
	m.HandleFunc("POST /runs/{id}/share", s.handleShare)
	m.HandleFunc("GET /runs/{id}", s.handleGetRun)
	m.HandleFunc("GET /runs/{id}/feedback", s.handleGetFeedback)
	m.HandleFunc("DELETE /runs/{id}", s.handleDeleteRun)
	m.HandleFunc("DELETE /sessions/{id}", s.handleDeleteSession)

	// Binary uploads (PUT without bearer, matching GCS signed URL contract).
	m.HandleFunc("PUT /upload/{id}/{seq}", s.handlePutFrame)
	m.HandleFunc("PUT /upload-thumb/{id}/{seq}", s.handlePutThumb)

	// Image serving (both /runs/... and /s/... routes).
	m.HandleFunc("GET /runs/{id}/frames/{seq}", s.handleGetFrameImage)
	m.HandleFunc("GET /runs/{id}/thumb/{seq}", s.handleGetFrameThumb)
	m.HandleFunc("GET /s/{id}/frames/{seq}", s.handleGetFrameImage)
	m.HandleFunc("GET /s/{id}/thumb/{seq}", s.handleGetFrameThumb)

	// Shared open-source viewer assets (CSS, JS, font, icons).
	m.HandleFunc("GET /app/assets/{file}", s.handleLocalAsset)
	m.HandleFunc("HEAD /app/assets/{file}", s.handleLocalAsset)
	m.HandleFunc("GET /favicon.ico", s.handleFavicon)
	m.HandleFunc("GET /app/mark.png", s.handleMarkPNG)
	m.HandleFunc("GET /app/font/inter-latin.woff2", s.handleInterFont)

	// Live Overlay HUD, Web Live Widget & SSE.
	m.HandleFunc("GET /app/live/snapshot", s.handleLiveSnapshot)
	m.HandleFunc("GET /app/live/events", s.handleLiveEvents)
	m.HandleFunc("GET /app/live/preferences", s.handleGetLivePreferences)
	m.HandleFunc("POST /app/live/preferences", s.handlePostLivePreferences)
	m.HandleFunc("POST /app/live/open-harness", s.handlePostOpenHarness)
	m.HandleFunc("POST /app/live/sessions/complete", s.handleCompleteLiveSession)
	m.HandleFunc("POST /app/live/sessions/background", s.handleBackgroundLiveSession)
	m.HandleFunc("GET /app/tour", s.handleGetTourState)
	m.HandleFunc("POST /app/tour", s.handlePostTourState)

	// Step Viewer interactive APIs (trace hydration, comments, annotations).
	m.HandleFunc("GET /s/{id}/trace-events", s.handleStepTraceEvents)
	m.HandleFunc("GET /s/{id}/trace-events/{eid}", s.handleStepTraceEventByID)
	m.HandleFunc("POST /s/{id}/comments", s.handleStepPostComment)
	m.HandleFunc("DELETE /s/{id}/comments/{cid}", s.handleStepDeleteComment)
	m.HandleFunc("PUT /s/{id}/frames/{seq}/annotations", s.handlePutFrameAnnotations)
	m.HandleFunc("PUT /s/{id}/commands/{seq}/annotations", s.handlePutCommandAnnotations)
	m.HandleFunc("PUT /s/{id}/events/{eid}/annotations", s.handlePutEventAnnotations)
	m.HandleFunc("PUT /s/{id}/prompt/annotations", s.handlePutPromptAnnotations)

	// Local Web UI JSON API.
	m.HandleFunc("GET /api/runs", s.handleAPIRuns)
	m.HandleFunc("GET /api/runs/{id}", s.handleAPIRunDetail)
	m.HandleFunc("POST /api/runs/{id}/comments", s.handlePostComment)
	m.HandleFunc("GET /api/info", s.handleAPIInfo)

	// Full Shared Web UI: Dashboard, Sessions, Runs, Plugins, Settings, and Step Viewer (Player, Run Graph, Connection Graph, Live Widget).
	m.HandleFunc("GET /app/dashboard", s.handleDashboardPage)
	m.HandleFunc("GET /app", s.handleDashboardPage)
	m.HandleFunc("GET /app/plugins", s.handlePluginsPage)
	s.registerLocalWatchtowerRoutes(m)
	s.registerLocalQuestionRoutes(m)
	m.HandleFunc("GET /app/launch", s.handleLaunchPage)
	m.HandleFunc("GET /app/launch/data", s.handleLaunchData)
	m.HandleFunc("POST /app/launch", s.handlePostLaunch)
	m.HandleFunc("POST /app/launch/{id}/cancel", s.handleCancelLaunch)
	m.HandleFunc("GET /app/settings", s.handleSettingsPage)
	m.HandleFunc("POST /app/settings", s.handlePostSettings)
	m.HandleFunc("GET /s/{id}", s.handleStepPage)
	m.HandleFunc("GET /runs/{id}/view", s.handleStepPage)
	m.HandleFunc("GET /app/runs", s.handleRunsPage)
	m.HandleFunc("GET /app/steps", s.handleRunsPage)
	m.HandleFunc("GET /app/runs/{id}", s.handleStepPage)
	m.HandleFunc("GET /app/steps/{id}", s.handleStepPage)
	m.HandleFunc("POST /app/runs/delete", s.handlePostDeleteRuns)
	m.HandleFunc("POST /app/steps/delete", s.handlePostDeleteRuns)
	m.HandleFunc("GET /app/sessions", s.handleSessionsPage)
	m.HandleFunc("GET /app/sessions/{id}", s.handleSessionDetailPage)
	m.HandleFunc("POST /app/sessions/delete", s.handlePostDeleteSessions)
	m.HandleFunc("GET /{$}", s.handleDashboardPage)
}

func (s *Server) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimSpace(s.cfg.Token) == "" {
		return true
	}
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(hdr) >= 7 && strings.EqualFold(hdr[:7], "bearer ") {
		got := strings.TrimSpace(hdr[7:])
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.Token)) == 1 {
			return true
		}
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeJSONErr(w, http.StatusUnauthorized, "unauthorized")
	return false
}

func (s *Server) baseURL(r *http.Request) string {
	if s.cfg.PublicBase != "" {
		return strings.TrimRight(s.cfg.PublicBase, "/")
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:8787"
	}
	return scheme + "://" + host
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"mode":     "local",
		"version":  firstNonEmpty(s.cfg.Version, "dev"),
		"data_dir": s.store.Root(),
	})
}

func (s *Server) handleAPIInfo(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":          "local",
		"version":       firstNonEmpty(s.cfg.Version, "dev"),
		"data_dir":      s.store.Root(),
		"base_url":      s.baseURL(r),
		"redact_pii":    s.cfg.RedactPII,
		"retain":        s.cfg.Retain.String(),
		"max_disk":      s.cfg.MaxDiskBytes,
		"feedback_seq":  s.store.FeedbackSeq(),
		"otlp_endpoint": s.baseURL(r) + "/v1/traces",
		"mcp_endpoint":  s.baseURL(r) + "/mcp",
	})
}

func (s *Server) handleOTLPTraces(w http.ResponseWriter, r *http.Request) {
	s.handleOTLP(w, r, true)
}

func (s *Server) handleOTLPLogs(w http.ResponseWriter, r *http.Request) {
	s.handleOTLP(w, r, false)
}

func (s *Server) handleOTLP(w http.ResponseWriter, r *http.Request, traces bool) {
	if !s.checkAuth(w, r) {
		return
	}
	body, tooBig, err := readCompressedBody(r, otelMaxBody)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if tooBig {
		writeJSONErr(w, http.StatusRequestEntityTooLarge, "request too large")
		return
	}
	asJSON := strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json")
	var events []otelmap.Event
	var rejected int64
	if traces {
		rs, derr := otelmap.DecodeTraces(body, asJSON)
		if derr != nil {
			writeJSONErr(w, http.StatusBadRequest, "invalid otlp trace payload")
			return
		}
		events, rejected = otelmap.FromSpansPII(rs, s.cfg.RedactPII)
	} else {
		rl, derr := otelmap.DecodeLogs(body, asJSON)
		if derr != nil {
			writeJSONErr(w, http.StatusBadRequest, "invalid otlp logs payload")
			return
		}
		events, rejected = otelmap.FromLogsPII(rl, s.cfg.RedactPII)
	}

	stored, runID, err := s.store.StoreTraceEvents(r.Context(), events, s.cfg.RedactPII)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordOTLPProgressHints(r.Context(), events, runID)
	s.recordLocalPassiveInventory(r.Context(), events, runID)
	if runID != "" {
		w.Header().Set("X-Step23-Run-Id", runID)
		w.Header().Set("X-Step23-Step-Url", s.baseURL(r)+"/s/"+runID)
		w.Header().Set("X-Step23-Feedback-Seq", strconv.FormatInt(s.store.FeedbackSeq(), 10))
	}
	if stored > 0 {
		s.hub.notify()
	}

	if asJSON {
		out := map[string]any{}
		if rejected > 0 {
			if traces {
				out["partialSuccess"] = map[string]any{"rejectedSpans": rejected}
			} else {
				out["partialSuccess"] = map[string]any{"rejectedLogRecords": rejected}
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	// Empty protobuf ExportTraceServiceResponse / ExportLogsServiceResponse is valid empty bytes.
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handlePostRun(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var in contract.CreateRunRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	cleanIn, err := contract.ValidateCreatePII(in, s.cfg.RedactPII)
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	run, _, err := s.store.CreateOrJoinRun(r.Context(), cleanIn)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.notify()
	writeJSON(w, http.StatusOK, contract.CreateRunResponse{
		RunID:     run.ID,
		ViewerURL: s.baseURL(r) + "/s/" + run.ID,
	})
}

func (s *Server) handlePostFrames(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	var batchReq contract.BatchFrameRequest
	var frames []contract.Frame
	isBatch := false
	if json.Unmarshal(raw, &batchReq) == nil && batchReq.Frames != nil {
		isBatch = true
		frames = batchReq.Frames
	} else {
		var single contract.Frame
		if err := json.Unmarshal(raw, &single); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "invalid frame json")
			return
		}
		frames = []contract.Frame{single}
	}
	if len(frames) == 0 || len(frames) > 50 {
		writeJSONErr(w, http.StatusBadRequest, "between 1 and 50 frames required")
		return
	}
	for i, f := range frames {
		cf, verr := contract.ValidateFramePII(f, s.cfg.RedactPII)
		if verr != nil {
			writeJSONErr(w, http.StatusBadRequest, verr.Error())
			return
		}
		frames[i] = cf
	}
	uploads, err := s.store.RecordFrames(r.Context(), id, frames, s.baseURL(r))
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if errors.Is(err, ErrFinalized) {
		writeJSONErr(w, http.StatusConflict, "run is finalized")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("X-Step23-Feedback-Seq", strconv.FormatInt(s.store.FeedbackSeq(), 10))
	s.hub.notify()
	if isBatch {
		writeJSON(w, http.StatusOK, contract.BatchFrameResponse{Frames: uploads})
		return
	}
	writeJSON(w, http.StatusOK, uploads[0])
}

func (s *Server) handlePutFrame(w http.ResponseWriter, r *http.Request) {
	s.handlePutBlob(w, r, false)
}

func (s *Server) handlePutThumb(w http.ResponseWriter, r *http.Request) {
	s.handlePutBlob(w, r, true)
}

func (s *Server) handlePutBlob(w http.ResponseWriter, r *http.Request, isThumb bool) {
	id := r.PathValue("id")
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if !contract.ValidRunID(id) || seq < 1 || seq > contract.MaxSeq || err != nil {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, imageMaxBody+1))
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, "read failed")
		return
	}
	if len(data) == 0 || len(data) > imageMaxBody {
		writeJSONErr(w, http.StatusBadRequest, "invalid image size")
		return
	}
	ifGenZero := strings.TrimSpace(r.Header.Get(contract.GenerationMatchHeader)) == contract.GenerationMatchValue
	existed, err := s.store.SaveFrameBlob(r.Context(), id, r.URL.Query().Get("branch"), seq, isThumb, data, ifGenZero)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existed {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	s.hub.notify()
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleGetFrameImage(w http.ResponseWriter, r *http.Request) {
	s.serveFrameBlob(w, r, false)
}

func (s *Server) handleGetFrameThumb(w http.ResponseWriter, r *http.Request) {
	s.serveFrameBlob(w, r, true)
}

func (s *Server) serveFrameBlob(w http.ResponseWriter, r *http.Request, isThumb bool) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if !contract.ValidRunID(id) || seq < 1 || seq > contract.MaxSeq || err != nil {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	data, ct, err := s.store.ReadFrameBlob(r.Context(), id, r.URL.Query().Get("branch"), seq, isThumb)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handlePostFrameNote(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if !contract.ValidRunID(id) || err != nil || seq < 0 {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	cleanText, _, _ := contract.RedactTracePII(body.Text, s.cfg.RedactPII)
	if err := s.store.SetFrameNote(r.Context(), id, seq, cleanText); errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordNoteEstimate(r.Context(), id, cleanText)
	s.hub.notify()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePostArtifact(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	var req contract.ArtifactRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 24<<20)).Decode(&req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	seqs, err := s.store.RecordArtifact(r.Context(), id, req)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if errors.Is(err, ErrFinalized) {
		writeJSONErr(w, http.StatusConflict, "run is finalized")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.notify()
	writeJSON(w, http.StatusOK, contract.ArtifactResponse{Seqs: seqs})
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	err := s.store.Heartbeat(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if errors.Is(err, ErrFinalized) {
		writeJSONErr(w, http.StatusConflict, "run is finalized")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleFinalize(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	var req contract.FinalizeRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	resp, err := s.store.FinalizeRun(r.Context(), id, req)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.invalidateProgressCal()
	s.hub.notify()
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleShare(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.store.GetRun(r.Context(), id); errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, contract.ShareResponse{
		ShareID:    id,
		StepURL:    s.baseURL(r) + "/s/" + id,
		Visibility: "local",
		Owner:      "local",
	})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	man, err := s.store.GetManifest(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, man)
}

func (s *Server) handleGetFeedback(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	curSeq := s.store.FeedbackSeq()
	w.Header().Set("X-Step23-Feedback-Seq", strconv.FormatInt(curSeq, 10))
	if rawSince := strings.TrimSpace(r.URL.Query().Get("since_seq")); rawSince != "" {
		if since, err := strconv.ParseInt(rawSince, 10, 64); err == nil && since >= curSeq {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	includeSession := r.URL.Query().Get("include_session") == "1" || strings.EqualFold(r.URL.Query().Get("include_session"), "true")
	comments, err := s.store.ListComments(r.Context(), id, includeSession)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	base := s.baseURL(r)
	items := make([]contract.FeedbackItem, 0, len(comments))
	for _, c := range comments {
		kind := "step_comment"
		frameKind := "step"
		if c.Seq > 0 {
			frameKind = "image"
			if c.X != nil && c.Y != nil {
				kind = "pin"
			} else {
				kind = "frame_comment"
			}
		} else if c.EventID != "" {
			kind = "event_comment"
			frameKind = "event"
		}
		items = append(items, contract.FeedbackItem{
			ID:        c.ID,
			RunID:     c.RunID,
			ShareID:   c.RunID,
			StepURL:   base + "/s/" + c.RunID,
			Kind:      kind,
			FrameKind: frameKind,
			EventID:   c.EventID,
			Seq:       c.Seq,
			Comment:   c.Text,
			X:         c.X,
			Y:         c.Y,
			Author:    c.Author,
			CreatedAt: c.CreatedAt,
		})
	}
	if annRecs, aerr := s.store.ListSessionAnnotations(r.Context(), id, includeSession); aerr == nil {
		for _, rec := range annRecs {
			frameKind := "image"
			seq := rec.Ann.Seq
			evID := ""
			switch {
			case rec.Key == promptAnnKey:
				frameKind = "prompt"
			case strings.HasPrefix(rec.Key, "event:"):
				frameKind = "event"
				evID = strings.TrimPrefix(rec.Key, "event:")
			case strings.HasPrefix(rec.Key, "cmd:"):
				frameKind = "command"
				if n, err := strconv.Atoi(strings.TrimPrefix(rec.Key, "cmd:")); err == nil {
					seq = n
				}
			case strings.HasPrefix(rec.Key, "frame:"):
				frameKind = "image"
				if n, err := strconv.Atoi(strings.TrimPrefix(rec.Key, "frame:")); err == nil {
					seq = n
				}
			}
			for _, p := range rec.Ann.Notes {
				kind := "pin"
				var xp, yp *float64
				if p.SelectedText != "" {
					kind = "text_pin"
				} else if frameKind == "image" {
					vx, vy := p.X, p.Y
					xp, yp = &vx, &vy
				}
				items = append(items, contract.FeedbackItem{
					ID:           p.ID,
					RunID:        rec.RunID,
					ShareID:      rec.RunID,
					StepURL:      base + "/s/" + rec.RunID,
					Kind:         kind,
					FrameKind:    frameKind,
					EventID:      evID,
					Seq:          seq,
					Comment:      p.Text,
					SelectedText: p.SelectedText,
					X:            xp,
					Y:            yp,
					Author:       p.Author,
					CreatedAt:    p.CreatedAt,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, contract.FeedbackResponse{
		RunID:   id,
		ShareID: id,
		StepURL: base + "/s/" + id,
		Items:   items,
	})
}

func (s *Server) handlePostComment(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	var body struct {
		Seq     int      `json:"seq"`
		EventID string   `json:"event_id"`
		X       *float64 `json:"x"`
		Y       *float64 `json:"y"`
		Author  string   `json:"author"`
		Text    string   `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	c, err := s.store.AddComment(r.Context(), id, body.Seq, body.EventID, body.X, body.Y, body.Author, body.Text)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.hub.notify()
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) handleDeleteRun(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.store.DeleteRun(r.Context(), id); errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.invalidateProgressCal()
	s.hub.notify()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	sid := strings.TrimSpace(r.PathValue("id"))
	if sid == "" {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	n, err := s.store.DeleteSession(r.Context(), sid)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.invalidateProgressCal()
	s.hub.notify()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

func (s *Server) handleOpenReconcile(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	s.maybeReapStale(r.Context())
	runs, err := s.store.OpenReconcileRuns(r.Context(), r.URL.Query().Get("hostname"))
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, contract.OpenReconcileRunsResponse{Runs: runs})
}

func (s *Server) handlePostReconcile(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	var req contract.ReconcileRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	resp, levels, err := s.store.applyReconcileWithLevels(r.Context(), req, s.cfg.RedactPII)
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	levelChanged := false
	for runID, lvl := range levels {
		if norm := contract.NormalizeThinkingLevel(lvl); norm != "" && s.hub.getThinkingLevel(runID) != norm {
			s.hub.setThinkingLevel(runID, norm)
			levelChanged = true
		}
	}
	if resp.RunsFinalized > 0 {
		s.hub.invalidateProgressCal()
	}
	if levelChanged || resp.RunsCreated > 0 || resp.RunsUpdated > 0 || resp.StepsInserted > 0 || resp.StepsEnriched > 0 || resp.RunsFinalized > 0 || resp.SessionsUpdated > 0 {
		s.hub.notify()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) recordOTLPProgressHints(ctx context.Context, events []otelmap.Event, primaryRunID string) {
	if s == nil || s.hub == nil || len(events) == 0 {
		return
	}
	workCache := map[string]int{}
	curWorkFor := func(runID string) int {
		if w, ok := workCache[runID]; ok {
			return w
		}
		w := 0
		if run, err := s.store.GetRun(ctx, runID); err == nil {
			w = (run.EventCount+1)/2 + run.FrameCount
		}
		workCache[runID] = w
		return w
	}
	for _, ev := range events {
		rid := strings.TrimSpace(ev.RunID)
		if rid == "" {
			rid = primaryRunID
		}
		if rid == "" {
			continue
		}
		if ev.ThinkingLevel != "" {
			s.hub.setThinkingLevel(rid, ev.ThinkingLevel)
		}
		if ev.ProgressPct > 0 || ev.EstimatedSteps > 0 || ev.ETASeconds > 0 {
			s.hub.setRunEstimate(rid, ev.ProgressPct, ev.EstimatedSteps, ev.ETASeconds, curWorkFor(rid))
		}
	}
}

func (s *Server) recordNoteEstimate(ctx context.Context, runID, text string) {
	if s == nil || s.hub == nil || runID == "" || strings.TrimSpace(text) == "" {
		return
	}
	sig, ok := contract.ParseAIEstimateText(text, true)
	if !ok || (!sig.HasPct && !sig.HasSteps && !sig.HasDuration) {
		return
	}
	curWork := 0
	if run, err := s.store.GetRun(ctx, runID); err == nil {
		curWork = (run.EventCount+1)/2 + run.FrameCount
	}
	s.hub.setRunEstimate(runID, sig.Pct, sig.EstimatedSteps, sig.EstimatedSeconds, curWork)
}

func (s *Server) handleLiveSnapshot(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	s.maybeReapStale(r.Context())
	snap, err := s.buildLiveSnapshot(r.Context(), s.baseURL(r))
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleLiveEvents(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	base := s.baseURL(r)
	send := func(reason string) bool {
		snap, err := s.buildLiveSnapshotWithReason(r.Context(), base, reason)
		if err != nil {
			return false
		}
		b, err := json.Marshal(snap)
		if err != nil {
			return false
		}
		_, err = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", b)
		if err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	lastPrefsMtime := s.sharedPrefsFileMtime()
	if !send("snapshot") {
		return
	}
	ch, unsub := s.hub.subscribe()
	defer unsub()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	var prefsWatchCh <-chan time.Time
	if strings.TrimSpace(s.cfg.PrefsFile) != "" {
		prefsWatch := time.NewTicker(2500 * time.Millisecond)
		defer prefsWatch.Stop()
		prefsWatchCh = prefsWatch.C
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case reason := <-ch:
			lastPrefsMtime = s.sharedPrefsFileMtime()
			if !send(reason) {
				return
			}
		case <-prefsWatchCh:
			curMtime := s.sharedPrefsFileMtime()
			if curMtime != 0 && curMtime != lastPrefsMtime {
				lastPrefsMtime = curMtime
				if !send("settings_changed") {
					return
				}
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleAPIRuns(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	runs, err := s.store.ListRuns(r.Context(), ListFilter{
		Query:     q.Get("q"),
		Harness:   q.Get("harness"),
		Model:     q.Get("model"),
		SessionID: q.Get("session"),
		Status:    q.Get("status"),
		HasShots:  q.Get("shots") == "1" || strings.EqualFold(q.Get("shots"), "true"),
		Limit:     limit,
	})
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":     "local",
		"data_dir": s.store.Root(),
		"runs":     runs,
	})
}

func (s *Server) handleAPIRunDetail(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	detail, err := s.store.GetRunDetail(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSONErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeJSONErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func renderMarkdownExport(d RunDetail, baseURL string) string {
	var b strings.Builder
	title := firstNonEmpty(d.Run.RunName, contract.PromptTitle(d.Run.Prompt), "Local Step "+d.Run.ID[:8])
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- **Run ID:** `%s`\n", d.Run.ID)
	if d.Run.SessionID != "" {
		fmt.Fprintf(&b, "- **Session:** `%s`\n", d.Run.SessionID)
	}
	if d.Run.Harness != "" || d.Run.Model != "" {
		fmt.Fprintf(&b, "- **Harness / Model:** `%s` / `%s`\n", firstNonEmpty(d.Run.Harness, "unknown"), firstNonEmpty(d.Run.Model, "unknown"))
	}
	if d.Run.GitRepo != "" {
		fmt.Fprintf(&b, "- **Repository:** `%s` (`%s`)\n", d.Run.GitRepo, firstNonEmpty(d.Run.GitBranch, "HEAD"))
	}
	fmt.Fprintf(&b, "- **Tokens:** %d total (%d in / %d out / %d cached)\n", d.Run.TotalTokens, d.Run.InputTokens, d.Run.OutputTokens, d.Run.CacheReadTokens)
	fmt.Fprintf(&b, "- **Frames:** %d · **Events:** %d · **Thoughts:** %d\n\n", len(d.Frames), len(d.Events), d.Run.ThoughtCount)

	if d.Run.Prompt != "" {
		fmt.Fprintf(&b, "## Prompt\n\n%s\n\n", d.Run.Prompt)
	}

	if len(d.Events) > 0 {
		b.WriteString("## Trace Timeline\n\n")
		for _, ev := range d.Events {
			switch ev.Kind {
			case "thought":
				fmt.Fprintf(&b, "### Thought (%s)\n\n%s\n\n", ev.Ts, ev.Text)
			case "tool_call":
				fmt.Fprintf(&b, "### Tool Call: `%s` (%s)\n\n```json\n%s\n```\n\n", firstNonEmpty(ev.ToolName, "tool"), ev.Ts, ev.Args)
			case "tool_result":
				fmt.Fprintf(&b, "### Tool Result: `%s` (%s)\n\n```\n%s\n```\n\n", firstNonEmpty(ev.ToolName, "tool"), ev.Ts, ev.Result)
			case "assistant_response":
				fmt.Fprintf(&b, "### Assistant Response (%s)\n\n%s\n\n", ev.Ts, ev.Text)
			default:
				if ev.Text != "" {
					fmt.Fprintf(&b, "- **%s** (%s): %s\n", ev.Kind, ev.Ts, ev.Text)
				}
			}
		}
	}

	if len(d.Frames) > 0 {
		b.WriteString("## Browser & Screen Frames\n\n")
		for _, f := range d.Frames {
			label := f.Trigger
			if f.Element != nil && f.Element.Name != "" {
				label += " on " + f.Element.Name
			}
			fmt.Fprintf(&b, "- **#%d** `%s` at (%d, %d) — %s — %s/s/%s/frames/%d\n",
				f.Seq, label, f.X, f.Y, firstNonEmpty(f.URL, f.WindowTitle, f.App), baseURL, d.Run.ID, f.Seq)
		}
		b.WriteString("\n")
	}

	if len(d.Comments) > 0 {
		b.WriteString("## Local Notes & Feedback\n\n")
		for _, c := range d.Comments {
			loc := "step"
			if c.Seq > 0 {
				loc = fmt.Sprintf("frame #%d", c.Seq)
			}
			fmt.Fprintf(&b, "- **%s** (%s, %s): %s\n", c.Author, loc, c.CreatedAt, c.Text)
		}
	}
	return b.String()
}

func readCompressedBody(r *http.Request, limit int64) ([]byte, bool, error) {
	var reader io.Reader = http.MaxBytesReader(nil, r.Body, limit+1)
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return nil, false, err
		}
		defer gz.Close()
		reader = gz
	}
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if int64(len(body)) > limit {
		return nil, true, nil
	}
	return body, false, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
