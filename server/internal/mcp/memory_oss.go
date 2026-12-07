//go:build !ee

package mcp

import (
	"context"

	"github.com/23Step/23step/server/internal/tenant"
)

// MemoryProvider is a stub in AGPLv3 OSS builds (Shared Team Brain semantic
// memory is available in 23step Cloud and Enterprise).
type MemoryProvider interface{}

func (s *Server) recallMemory(ctx context.Context, p tenant.Principal, args map[string]any) (toolResult, error) {
	return toolError("Shared Team Brain recall_memory is available on 23step Cloud & Enterprise. Use search_runs for lexical search in 23step OSS."), nil
}
