//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package memory

import (
	"context"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

// RecallRequest configures a Shared Team Brain hybrid retrieval query.
type RecallRequest struct {
	Query      string `json:"q"`
	Mode       string `json:"mode,omitempty"`   // "hybrid" (default), "semantic", "lexical"
	Repo       string `json:"repo,omitempty"`
	SourceKind string `json:"source,omitempty"` // "", "all", "run", "plugin", "lore", "lastlook", ...
	SessionID  string `json:"session_id,omitempty"`
	Mine       bool   `json:"mine,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// RecallHit is one retrieved, permission-checked memory chunk with provenance and match scores.
type RecallHit struct {
	ChunkID         string  `json:"chunk_id"`
	SourceKind      string  `json:"source_kind"`
	SourceLabel     string  `json:"source_label"`
	SourceID        string  `json:"source_id"`
	RunID           string  `json:"run_id,omitempty"`
	SessionID       string  `json:"session_id,omitempty"`
	ShareID         string  `json:"share_id,omitempty"`
	Title           string  `json:"title"`
	Section         string  `json:"section"`
	Snippet         string  `json:"snippet"`
	Content         string  `json:"-"`
	Score           float64 `json:"score"`
	VectorScore     float64 `json:"vector_score,omitempty"`
	LexicalRank     int     `json:"lexical_rank,omitempty"`
	VectorRank      int     `json:"vector_rank,omitempty"`
	MatchMode       string  `json:"match_mode"` // "hybrid", "semantic", "lexical"
	GitRepo         string  `json:"git_repo,omitempty"`
	GitBranch       string  `json:"git_branch,omitempty"`
	Harness         string  `json:"harness,omitempty"`
	Model           string  `json:"model,omitempty"`
	OwnerEmail      string  `json:"owner_email,omitempty"`
	Visibility      string  `json:"visibility"`
	Discoverability string  `json:"discoverability"`
	CreatedAt       string  `json:"created_at"`
	Href            string  `json:"href"`
}

// RecallResponse is returned by Service.Recall.
type RecallResponse struct {
	Query        string             `json:"q"`
	Mode         string             `json:"mode"`
	EmbedModel   string             `json:"embed_model,omitempty"`
	NativeVector bool               `json:"native_vector"`
	Hits         []RecallHit        `json:"hits"`
	Stats        tenant.MemoryStats `json:"stats"`
}

// AskRequest configures a grounded RAG Q&A request against the Shared Team Brain.
type AskRequest struct {
	Question   string `json:"q"`
	Repo       string `json:"repo,omitempty"`
	SourceKind string `json:"source,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Mine       bool   `json:"mine,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// AskCitation is one numbered source citation backing an AskResponse answer.
type AskCitation struct {
	Index       int     `json:"index"`
	ChunkID     string  `json:"chunk_id"`
	SourceKind  string  `json:"source_kind"`
	SourceLabel string  `json:"source_label"`
	Title       string  `json:"title"`
	Section     string  `json:"section"`
	Snippet     string  `json:"snippet"`
	Href        string  `json:"href"`
	GitRepo     string  `json:"git_repo,omitempty"`
	GitBranch   string  `json:"git_branch,omitempty"`
	OwnerEmail  string  `json:"owner_email,omitempty"`
	CreatedAt   string  `json:"created_at"`
	MatchMode   string  `json:"match_mode"`
	Score       float64 `json:"score"`
}

// AskResponse is returned by Service.Ask.
type AskResponse struct {
	Question     string             `json:"q"`
	Answer       string             `json:"answer"`
	Model        string             `json:"model"`
	InputTokens  int64              `json:"input_tokens,omitempty"`
	OutputTokens int64              `json:"output_tokens,omitempty"`
	Citations    []AskCitation      `json:"citations"`
	Stats        tenant.MemoryStats `json:"stats"`
}

// ReindexResult summarizes a backfill sync pass for an organization.
type ReindexResult struct {
	RunsScanned    int `json:"runs_scanned"`
	PluginsScanned int `json:"plugins_scanned"`
	ChunksIndexed  int `json:"chunks_indexed"`
}

type indexJob struct {
	kind     string // "run" or "plugin"
	orgID    string
	pluginID string
	targetID string
}

// Service coordinates selective async indexing, hybrid RRF semantic + lexical recall,
// and grounded Q&A for the 23step Shared Team Brain.
type Service struct {
	db             *tenant.DB
	embedder       *Embedder
	commentsLoader func(ctx context.Context, runID string) ([]contract.Comment, error)

	jobs      chan indexJob
	pending   sync.Map
	stopCh    chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// Config configures a memory Service.
type Config struct {
	Vertex         VertexConfig
	CommentsLoader func(ctx context.Context, runID string) ([]contract.Comment, error)
	Workers        int
}

func NewService(db *tenant.DB, cfg Config) *Service {
	workers := cfg.Workers
	if workers < 1 {
		workers = 2
	}
	s := &Service{
		db:             db,
		embedder:       NewEmbedder(cfg.Vertex),
		commentsLoader: cfg.CommentsLoader,
		jobs:           make(chan indexJob, 512),
		stopCh:         make(chan struct{}),
	}
	for i := 0; i < workers; i++ {
		s.wg.Add(1)
		go s.workerLoop()
	}
	return s
}

func (s *Service) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		close(s.stopCh)
	})
	s.wg.Wait()
}

func (s *Service) workerLoop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.stopCh:
			return
		case job := <-s.jobs:
			key := job.kind + ":" + job.orgID + ":" + job.pluginID + ":" + job.targetID
			s.pending.Delete(key)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			switch job.kind {
			case "run":
				if _, err := s.IndexRun(ctx, job.orgID, job.targetID); err != nil {
					log.Printf("memory index run %s/%s: %v", job.orgID, job.targetID, err)
				}
			case "plugin":
				if _, err := s.IndexPlugin(ctx, job.orgID, job.pluginID, job.targetID); err != nil {
					log.Printf("memory index plugin %s/%s/%s: %v", job.orgID, job.pluginID, job.targetID, err)
				}
			}
			cancel()
		}
	}
}

// EnqueueRun schedules non-blocking background indexing of a run (deduplicated).
func (s *Service) EnqueueRun(orgID, runID string) {
	if s == nil || s.db == nil || strings.TrimSpace(orgID) == "" || strings.TrimSpace(runID) == "" {
		return
	}
	key := "run:" + orgID + "::" + runID
	if _, loaded := s.pending.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	select {
	case s.jobs <- indexJob{kind: "run", orgID: orgID, targetID: runID}:
	default:
		s.pending.Delete(key)
	}
}

// EnqueuePlugin schedules non-blocking background indexing of a completed plugin document.
func (s *Service) EnqueuePlugin(orgID, pluginID, targetID string) {
	if s == nil || s.db == nil || strings.TrimSpace(orgID) == "" || strings.TrimSpace(pluginID) == "" || strings.TrimSpace(targetID) == "" {
		return
	}
	key := "plugin:" + orgID + ":" + pluginID + ":" + targetID
	if _, loaded := s.pending.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	select {
	case s.jobs <- indexJob{kind: "plugin", orgID: orgID, pluginID: pluginID, targetID: targetID}:
	default:
		s.pending.Delete(key)
	}
}

// IndexRun extracts high-signal chunks from runID, skips unchanged chunks by content hash,
// generates embeddings only for new/changed chunks, and persists them under org RLS.
func (s *Service) IndexRun(ctx context.Context, orgID, runID string) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	run, err := s.db.GetRunForWorker(ctx, orgID, runID)
	if err != nil {
		return 0, err
	}
	events, _ := s.db.ListTraceEvents(ctx, orgID, runID)
	cmds, _ := s.db.ListCommands(ctx, orgID, runID)
	notes, _ := s.db.FrameNotes(ctx, orgID, runID)
	var comments []contract.Comment
	if s.commentsLoader != nil {
		comments, _ = s.commentsLoader(ctx, runID)
	}
	redactPII := s.db.OrgRedactPII(ctx, orgID)
	chunks := BuildRunChunks(run, events, cmds, notes, comments, s.embedder.ModelID(), redactPII)
	if len(chunks) == 0 {
		return 0, nil
	}
	return s.embedAndStore(ctx, orgID, "run", runID, chunks)
}

// IndexPlugin indexes one or more ready plugin rows matching (orgID, pluginID, targetID).
func (s *Service) IndexPlugin(ctx context.Context, orgID, pluginID, targetID string) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	rows, err := s.db.GetPluginDocForMemory(ctx, orgID, pluginID, targetID)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	redactPII := s.db.OrgRedactPII(ctx, orgID)
	total := 0
	for _, r := range rows {
		chunks := BuildPluginChunks(r, s.embedder.ModelID(), redactPII)
		for i := range chunks {
			chunks[i].OrgID = orgID
		}
		n, err := s.embedAndStore(ctx, orgID, r.PluginID, r.SourceID, chunks)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// ReindexOrg backfills recent runs and ready 1st-party plugin docs into the org's Team Brain.
func (s *Service) ReindexOrg(ctx context.Context, orgID string, runLimit int) (ReindexResult, error) {
	var res ReindexResult
	if s == nil || s.db == nil || strings.TrimSpace(orgID) == "" {
		return res, nil
	}
	if runLimit <= 0 {
		runLimit = 120
	}
	if runLimit > 400 {
		runLimit = 400
	}
	runIDs, err := s.db.ListRecentRunsForMemory(ctx, orgID, runLimit)
	if err != nil {
		return res, err
	}
	res.RunsScanned = len(runIDs)
	for _, rid := range runIDs {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if n, ierr := s.IndexRun(ctx, orgID, rid); ierr == nil {
			res.ChunksIndexed += n
		}
	}
	pluginRows, err := s.db.ListPluginDocsForMemory(ctx, orgID, 80)
	if err == nil {
		res.PluginsScanned = len(pluginRows)
		redactPII := s.db.OrgRedactPII(ctx, orgID)
		for _, pr := range pluginRows {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			chunks := BuildPluginChunks(pr, s.embedder.ModelID(), redactPII)
			for i := range chunks {
				chunks[i].OrgID = orgID
			}
			if n, ierr := s.embedAndStore(ctx, orgID, pr.PluginID, pr.SourceID, chunks); ierr == nil {
				res.ChunksIndexed += n
			}
		}
	}
	return res, nil
}

func (s *Service) embedAndStore(ctx context.Context, orgID, sourceKind, sourceID string, chunks []tenant.MemoryChunk) (int, error) {
	if len(chunks) == 0 {
		return 0, nil
	}
	existing, err := s.db.MemoryChunkHashes(ctx, orgID, sourceKind, sourceID)
	if err != nil {
		return 0, err
	}
	allSame := len(existing) == len(chunks)
	if allSame {
		for _, c := range chunks {
			if existing[c.ChunkID] != c.ContentHash {
				allSame = false
				break
			}
		}
	}
	if allSame {
		return 0, nil
	}
	needEmbedText := make([]string, len(chunks))
	for i, c := range chunks {
		needEmbedText[i] = c.Title + "\n" + c.Content
	}
	vecs, usedModel, err := s.embedder.Embed(ctx, "RETRIEVAL_DOCUMENT", needEmbedText)
	if err != nil {
		return 0, err
	}
	for i := range chunks {
		chunks[i].Embedding = vecs[i]
		chunks[i].EmbeddingDim = len(vecs[i])
		chunks[i].EmbeddingBlob = tenant.EncodeHalfVec(vecs[i])
		chunks[i].EmbeddingModel = usedModel
		chunks[i].ContentHash = chunkHash(usedModel, chunks[i].Title, chunks[i].Section, chunks[i].Content)
	}
	if err := s.db.UpsertMemoryChunks(ctx, orgID, sourceKind, sourceID, chunks); err != nil {
		return 0, err
	}
	return len(chunks), nil
}

// Recall executes hybrid Reciprocal Rank Fusion (RRF) across semantic vector search and
// lexical full-text search, strictly honoring org RLS and run/session visibility boundaries.
func (s *Service) Recall(ctx context.Context, p tenant.Principal, req RecallRequest) (RecallResponse, error) {
	mode := normalizeRecallMode(req.Mode)
	limit := req.Limit
	if limit < 1 {
		limit = 8
	}
	if limit > 25 {
		limit = 25
	}
	q := strings.TrimSpace(req.Query)
	stats, _ := s.db.MemoryStatsForOrg(ctx, p)
	resp := RecallResponse{
		Query:        q,
		Mode:         mode,
		EmbedModel:   s.embedder.ModelID(),
		NativeVector: stats.NativeVector,
		Hits:         []RecallHit{},
		Stats:        stats,
	}
	if q == "" {
		return resp, nil
	}

	filter := tenant.MemorySearchFilter{
		Repo:       strings.TrimSpace(req.Repo),
		SourceKind: strings.TrimSpace(req.SourceKind),
		SessionID:  strings.TrimSpace(req.SessionID),
		Mine:       req.Mine,
	}
	candLimit := limit * 4
	if candLimit < 24 {
		candLimit = 24
	}
	if candLimit > 80 {
		candLimit = 80
	}

	var lexHits, vecHits []tenant.MemorySearchHit
	var lexErr, vecErr error
	var usedModel string
	var wg sync.WaitGroup

	if mode == "hybrid" || mode == "lexical" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lexHits, lexErr = s.db.LexicalSearchMemory(ctx, p, q, filter, candLimit)
		}()
	}
	if mode == "hybrid" || mode == "semantic" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vecs, m, e := s.embedder.Embed(ctx, "RETRIEVAL_QUERY", []string{q})
			usedModel = m
			if e != nil || len(vecs) == 0 {
				vecErr = e
				return
			}
			vecHits, vecErr = s.db.VectorSearchMemory(ctx, p, vecs[0], filter, candLimit)
		}()
	}
	wg.Wait()

	if usedModel != "" {
		resp.EmbedModel = usedModel
	}
	if mode == "lexical" && lexErr != nil {
		return resp, lexErr
	}
	if mode == "semantic" && vecErr != nil {
		return resp, vecErr
	}
	if mode == "hybrid" && lexErr != nil && vecErr != nil {
		return resp, vecErr
	}

	// Reciprocal Rank Fusion (k = 60) merges semantic and lexical rankings cleanly
	// without brittle score-scale calibration.
	const rrfK = 60.0
	type fused struct {
		chunk    tenant.MemoryChunk
		rrf      float64
		vecScore float64
		vecRank  int
		lexRank  int
	}
	byID := make(map[string]*fused, len(lexHits)+len(vecHits))
	for i, h := range vecHits {
		// Filter out essentially orthogonal pure-semantic noise (< 0.04 cosine).
		if h.Score < 0.04 {
			continue
		}
		item := byID[h.Chunk.ChunkID]
		if item == nil {
			item = &fused{chunk: h.Chunk}
			byID[h.Chunk.ChunkID] = item
		}
		item.vecRank = i + 1
		item.vecScore = h.Score
		item.rrf += 1.0 / (rrfK + float64(i+1))
	}
	for i, h := range lexHits {
		item := byID[h.Chunk.ChunkID]
		if item == nil {
			item = &fused{chunk: h.Chunk}
			byID[h.Chunk.ChunkID] = item
		}
		item.lexRank = i + 1
		// Slight boost to exact lexical matches in hybrid RRF so identifiers/error codes stay pinned near top.
		item.rrf += 1.05 / (rrfK + float64(i+1))
	}

	ranked := make([]*fused, 0, len(byID))
	for _, it := range byID {
		ranked = append(ranked, it)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].rrf != ranked[j].rrf {
			return ranked[i].rrf > ranked[j].rrf
		}
		if ranked[i].vecScore != ranked[j].vecScore {
			return ranked[i].vecScore > ranked[j].vecScore
		}
		return ranked[i].chunk.UpdatedUnix > ranked[j].chunk.UpdatedUnix
	})

	// Normalize score to 0..1 relative to theoretical top RRF (~2.05/61) for clear UI badges.
	maxRRF := 2.05 / (rrfK + 1.0)
	if mode != "hybrid" {
		maxRRF = 1.05 / (rrfK + 1.0)
	}
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	for _, it := range ranked {
		c := it.chunk
		mm := "hybrid"
		if it.vecRank > 0 && it.lexRank == 0 {
			mm = "semantic"
		} else if it.lexRank > 0 && it.vecRank == 0 {
			mm = "lexical"
		}
		normScore := it.rrf / maxRRF
		if normScore > 1.0 {
			normScore = 1.0
		}
		resp.Hits = append(resp.Hits, RecallHit{
			ChunkID:         c.ChunkID,
			SourceKind:      c.SourceKind,
			SourceLabel:     sourceDisplayLabel(c.SourceKind),
			SourceID:        c.SourceID,
			RunID:           c.RunID,
			SessionID:       c.SessionID,
			ShareID:         c.ShareID,
			Title:           c.Title,
			Section:         c.Section,
			Snippet:         singleLineSnippet(c.Content, 300),
			Content:         c.Content,
			Score:           normScore,
			VectorScore:     it.vecScore,
			LexicalRank:     it.lexRank,
			VectorRank:      it.vecRank,
			MatchMode:       mm,
			GitRepo:         c.GitRepo,
			GitBranch:       c.GitBranch,
			Harness:         c.Harness,
			Model:           c.Model,
			OwnerEmail:      c.OwnerEmail,
			Visibility:      c.Visibility,
			Discoverability: c.Discoverability,
			CreatedAt:       c.CreatedAt,
			Href:            c.StepHref,
		})
	}
	return resp, nil
}

// Ask retrieves relevant Shared Team Brain memories via hybrid search and synthesizes
// a concise, inline-cited answer grounded exclusively in accessible records.
func (s *Service) Ask(ctx context.Context, p tenant.Principal, req AskRequest) (AskResponse, error) {
	limit := req.Limit
	if limit < 1 {
		limit = 8
	}
	if limit > 12 {
		limit = 12
	}
	q := strings.TrimSpace(req.Question)
	recallRes, err := s.Recall(ctx, p, RecallRequest{
		Query:      q,
		Mode:       "hybrid",
		Repo:       req.Repo,
		SourceKind: req.SourceKind,
		SessionID:  req.SessionID,
		Mine:       req.Mine,
		Limit:      limit,
	})
	if err != nil {
		return AskResponse{}, err
	}
	ans, model, inTok, outTok, err := s.embedder.SynthesizeAnswer(ctx, q, recallRes.Hits)
	if err != nil {
		return AskResponse{}, err
	}
	cites := make([]AskCitation, 0, len(recallRes.Hits))
	for i, h := range recallRes.Hits {
		cites = append(cites, AskCitation{
			Index:       i + 1,
			ChunkID:     h.ChunkID,
			SourceKind:  h.SourceKind,
			SourceLabel: h.SourceLabel,
			Title:       h.Title,
			Section:     h.Section,
			Snippet:     h.Snippet,
			Href:        h.Href,
			GitRepo:     h.GitRepo,
			GitBranch:   h.GitBranch,
			OwnerEmail:  h.OwnerEmail,
			CreatedAt:   h.CreatedAt,
			MatchMode:   h.MatchMode,
			Score:       h.Score,
		})
	}
	return AskResponse{
		Question:     q,
		Answer:       ans,
		Model:        model,
		InputTokens:  inTok,
		OutputTokens: outTok,
		Citations:    cites,
		Stats:        recallRes.Stats,
	}, nil
}

func normalizeRecallMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "semantic", "vector":
		return "semantic"
	case "lexical", "keyword", "fts":
		return "lexical"
	default:
		return "hybrid"
	}
}
