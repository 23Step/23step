package watchtower

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ToolPin records the SHA-256 fingerprint of an MCP tool's metadata from tools/list.
type ToolPin struct {
	ServerName   string `json:"server_name"`
	ToolName     string `json:"tool_name"`
	SchemaHash   string `json:"schema_hash"`
	FirstSeenAt  string `json:"first_seen_at"`
	LastSeenAt   string `json:"last_seen_at"`
	ChangeCount  int    `json:"change_count,omitempty"`
	PreviousHash string `json:"previous_hash,omitempty"`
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
			ServerName:  server,
			ToolName:    tool,
			SchemaHash:  schemaHash,
			FirstSeenAt: ts,
			LastSeenAt:  ts,
		}
		ps.pins[key] = p
		_ = ps.saveLocked()
		return false, "", p
	}
	if existing.SchemaHash == schemaHash {
		existing.LastSeenAt = ts
		ps.pins[key] = existing
		return false, "", existing
	}
	prev := existing.SchemaHash
	existing.PreviousHash = prev
	existing.LastSeenAt = ts
	existing.ChangeCount++
	ps.pins[key] = existing
	_ = ps.saveLocked()
	return true, prev, existing
}

// AcceptUpdate updates the pinned hash after a user explicitly approves a schema change.
func (ps *PinStore) AcceptUpdate(server, tool, newHash string, now time.Time) {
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
