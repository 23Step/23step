//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package mcp

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/23Step/23step/server/ee/memory"
	"github.com/23Step/23step/server/internal/tenant"
)

// MemoryProvider executes Shared Team Brain hybrid semantic + lexical retrieval.
type MemoryProvider interface {
	Recall(ctx context.Context, p tenant.Principal, req memory.RecallRequest) (memory.RecallResponse, error)
}

func (s *Server) recallMemory(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	q := strings.TrimSpace(firstArgStr(args, "q", "query"))
	if q == "" {
		return toolError("q is required"), nil
	}
	limit := intArg(args, "limit", 8)
	if limit < 1 {
		limit = 8
	}
	if limit > 20 {
		limit = 20
	}
	mode := strings.TrimSpace(strArg(args, "mode"))
	repo := strings.TrimSpace(strArg(args, "repo"))
	source := strings.TrimSpace(firstArgStr(args, "source", "source_kind", "kind"))
	sessionID := strings.TrimSpace(strArg(args, "session_id"))
	mine := boolArg(args, "mine")

	req := memory.RecallRequest{
		Query:      q,
		Mode:       mode,
		Repo:       repo,
		SourceKind: source,
		SessionID:  sessionID,
		Mine:       mine,
		Limit:      limit,
	}

	var (
		res memory.RecallResponse
		err error
	)
	if s.Memory != nil {
		res, err = s.Memory.Recall(ctx, p, req)
	} else {
		// Stateless fallback when Server is constructed directly without an injected Memory service.
		svc := memory.NewService(s.DB, memory.Config{Workers: 1})
		defer svc.Close()
		res, err = svc.Recall(ctx, p, req)
	}
	if err != nil {
		return toolResult{}, err
	}

	baseURL := strings.TrimRight(strings.TrimSpace(s.AppURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
	}
	resolveHref := func(href string) string {
		if href == "" || strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
			return href
		}
		if baseURL != "" && strings.HasPrefix(href, "/") {
			return baseURL + href
		}
		return href
	}

	var tb strings.Builder
	fmt.Fprintf(&tb, "%d Shared Team Brain memory hits (%s) for %q\n", len(res.Hits), res.Mode, q)
	structuredHits := make([]map[string]any, 0, len(res.Hits))
	for i, h := range res.Hits {
		fullURL := resolveHref(h.Href)
		pct := int(math.Round(h.Score * 100))
		if pct > 100 {
			pct = 100
		}
		fmt.Fprintf(&tb, "[%d] %s/%s (%s %d%%) | %s", i+1, h.SourceKind, h.Section, h.MatchMode, pct, singleLine(h.Title, 80))
		if h.GitRepo != "" {
			fmt.Fprintf(&tb, " | repo=%s", h.GitRepo)
		}
		if h.RunID != "" {
			fmt.Fprintf(&tb, " | run=%s", h.RunID)
		}
		if h.SessionID != "" {
			fmt.Fprintf(&tb, " | session=%s", h.SessionID)
		}
		if fullURL != "" {
			fmt.Fprintf(&tb, " | %s", fullURL)
		}
		tb.WriteString("\n  " + singleLine(h.Snippet, 220) + "\n")

		structuredHits = append(structuredHits, map[string]any{
			"index":       i + 1,
			"chunk_id":    h.ChunkID,
			"source_kind": h.SourceKind,
			"source_id":   h.SourceID,
			"run_id":      h.RunID,
			"session_id":  h.SessionID,
			"title":       h.Title,
			"section":     h.Section,
			"snippet":     h.Snippet,
			"score":       math.Round(h.Score*1000) / 1000,
			"match_mode":  h.MatchMode,
			"git_repo":    h.GitRepo,
			"git_branch":  h.GitBranch,
			"owner_email": h.OwnerEmail,
			"visibility":  h.Visibility,
			"created_at":  h.CreatedAt,
			"url":         fullURL,
		})
	}
	if len(res.Hits) == 0 {
		tb.WriteString("No matching team memories found. Try search_run_logs or broaden repo/source filters.\n")
	}

	rendered := s.fence("recall_memory:"+q, strings.TrimRight(tb.String(), "\n"))
	if err := s.DB.Audit(ctx, p, "recall_memory", "", "ok", len(rendered)); err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Content: []any{map[string]any{"type": "text", "text": rendered}},
		StructuredContent: map[string]any{
			"q":             q,
			"mode":          res.Mode,
			"native_vector": res.NativeVector,
			"hits":          structuredHits,
		},
	}, nil
}
