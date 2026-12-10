package watchtower

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ToolPin records the SHA-256 fingerprint of an MCP tool's metadata from tools/list,
// plus compact non-secret structural metadata for human-readable drift summaries.
type ToolPin struct {
	ServerName     string   `json:"server_name"`
	ToolName       string   `json:"tool_name"`
	SchemaHash     string   `json:"schema_hash"`
	FirstSeenAt    string   `json:"first_seen_at"`
	LastSeenAt     string   `json:"last_seen_at"`
	ChangeCount    int      `json:"change_count,omitempty"`
	PreviousHash   string   `json:"previous_hash,omitempty"`
	DescriptionLen int      `json:"description_len,omitempty"`
	SchemaKeys     []string `json:"schema_keys,omitempty"`
}

// ExtractSchemaKeys returns sorted top-level inputSchema.properties parameter names
// (names only, capped at 32) for zero-secret drift summarization.
func ExtractSchemaKeys(inputSchema any) []string {
	m, ok := inputSchema.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	props, ok := m["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		clean := strings.TrimSpace(k)
		if clean == "" {
			continue
		}
		if len(clean) > 64 {
			clean = clean[:64]
		}
		keys = append(keys, clean)
	}
	sort.Strings(keys)
	if len(keys) > 32 {
		keys = keys[:32]
	}
	return keys
}

// DescribeMCPToolDrift builds a concise, zero-secret summary of what changed
// between a previously pinned MCP tool definition and a newly observed one.
func DescribeMCPToolDrift(prev ToolPin, newDescLen int, newSchemaKeys []string) string {
	var parts []string
	if prev.DescriptionLen > 0 || newDescLen > 0 {
		delta := newDescLen - prev.DescriptionLen
		switch {
		case delta > 0:
			parts = append(parts, fmt.Sprintf("description +%d chars", delta))
		case delta < 0:
			parts = append(parts, fmt.Sprintf("description %d chars", delta))
		}
	}

	prevSet := make(map[string]bool, len(prev.SchemaKeys))
	for _, k := range prev.SchemaKeys {
		prevSet[k] = true
	}
	nextSet := make(map[string]bool, len(newSchemaKeys))
	for _, k := range newSchemaKeys {
		nextSet[k] = true
	}
	var added, removed []string
	for _, k := range newSchemaKeys {
		if !prevSet[k] {
			added = append(added, k)
		}
	}
	for _, k := range prev.SchemaKeys {
		if !nextSet[k] {
			removed = append(removed, k)
		}
	}
	if len(added) > 0 {
		preview := added
		if len(preview) > 3 {
			preview = preview[:3]
		}
		parts = append(parts, fmt.Sprintf("+%d param (%s)", len(added), strings.Join(preview, ", ")))
	}
	if len(removed) > 0 {
		preview := removed
		if len(preview) > 3 {
			preview = preview[:3]
		}
		parts = append(parts, fmt.Sprintf("-%d param (%s)", len(removed), strings.Join(preview, ", ")))
	}
	if len(parts) == 0 {
		return "description or inputSchema updated"
	}
	return strings.Join(parts, "; ")
}

// HashMCPToolDefinition deterministically hashes an MCP tool's name, description,
// and JSON schema for rug-pull / tool-poisoning drift detection.
func HashMCPToolDefinition(name, description string, inputSchema any) string {
	canonical, _ := json.Marshal(struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		InputSchema any    `json:"inputSchema,omitempty"`
	}{
		Name:        name,
		Description: description,
		InputSchema: inputSchema,
	})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// PinStore persists MCP tool schema hashes in a private JSON file (0600).
type PinStore struct {
	mu   sync.Mutex
	path string
	pins map[string]ToolPin
}

// OpenPinStore loads (or initializes) a PinStore at path.
func OpenPinStore(path string) *PinStore {
	ps := &PinStore{
		path: path,
		pins: make(map[string]ToolPin),
	}
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			var list []ToolPin
			if json.Unmarshal(raw, &list) == nil {
				for _, p := range list {
					ps.pins[pinKey(p.ServerName, p.ToolName)] = p
				}
			}
		}
	}
	return ps
}

func pinKey(server, tool string) string {
	return server + "\x00" + tool
}

// CheckOrPin records a tool schema hash. Returns (changed, prevHash, currentPin).
func (ps *PinStore) CheckOrPin(server, tool, schemaHash string, now time.Time) (bool, string, ToolPin) {
	changed, prev, _, pin := ps.CheckOrPinWithDetails(server, tool, schemaHash, 0, nil, now)
	return changed, prev, pin
}

// CheckOrPinWithDetails records a tool schema hash along with compact structural metadata
// and returns a human-readable drift summary whenever the schema hash changes.
func (ps *PinStore) CheckOrPinWithDetails(server, tool, schemaHash string, descLen int, schemaKeys []string, now time.Time) (bool, string, string, ToolPin) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := now.UTC().Format(time.RFC3339)
	key := pinKey(server, tool)

	ps.mu.Lock()
	defer ps.mu.Unlock()

	existing, ok := ps.pins[key]
	if !ok {
		p := ToolPin{
			ServerName:     server,
			ToolName:       tool,
			SchemaHash:     schemaHash,
			FirstSeenAt:    ts,
			LastSeenAt:     ts,
			DescriptionLen: descLen,
			SchemaKeys:     append([]string(nil), schemaKeys...),
		}
		ps.pins[key] = p
		_ = ps.saveLocked()
		return false, "", "", p
	}
	if existing.SchemaHash == schemaHash {
		existing.LastSeenAt = ts
		if existing.DescriptionLen == 0 && descLen > 0 {
			existing.DescriptionLen = descLen
		}
		if len(existing.SchemaKeys) == 0 && len(schemaKeys) > 0 {
			existing.SchemaKeys = append([]string(nil), schemaKeys...)
		}
		ps.pins[key] = existing
		return false, "", "", existing
	}
	summary := DescribeMCPToolDrift(existing, descLen, schemaKeys)
	prev := existing.SchemaHash
	existing.PreviousHash = prev
	existing.LastSeenAt = ts
	existing.ChangeCount++
	ps.pins[key] = existing
	_ = ps.saveLocked()
	return true, prev, summary, existing
}

// AcceptUpdate updates the pinned hash after a user explicitly approves a schema change.
func (ps *PinStore) AcceptUpdate(server, tool, newHash string, now time.Time) {
	ps.AcceptUpdateWithDetails(server, tool, newHash, 0, nil, now)
}

// AcceptUpdateWithDetails updates the pinned hash and baseline structural metadata.
func (ps *PinStore) AcceptUpdateWithDetails(server, tool, newHash string, descLen int, schemaKeys []string, now time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	key := pinKey(server, tool)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p := ps.pins[key]
	p.ServerName = server
	p.ToolName = tool
	p.PreviousHash = p.SchemaHash
	p.SchemaHash = newHash
	if descLen > 0 {
		p.DescriptionLen = descLen
	}
	if schemaKeys != nil {
		p.SchemaKeys = append([]string(nil), schemaKeys...)
	}
	if p.FirstSeenAt == "" {
		p.FirstSeenAt = now.UTC().Format(time.RFC3339)
	}
	p.LastSeenAt = now.UTC().Format(time.RFC3339)
	ps.pins[key] = p
	_ = ps.saveLocked()
}

// List returns all pinned MCP tools.
func (ps *PinStore) List() []ToolPin {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	out := make([]ToolPin, 0, len(ps.pins))
	for _, p := range ps.pins {
		out = append(out, p)
	}
	return out
}

func (ps *PinStore) saveLocked() error {
	if ps.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(ps.path), 0o700); err != nil {
		return err
	}
	out := make([]ToolPin, 0, len(ps.pins))
	for _, p := range ps.pins {
		out = append(out, p)
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	tmp := ps.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, ps.path)
}
