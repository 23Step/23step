package agent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/23Step/23step/cli/internal/urlprobe"
)

type cdpPortOwner struct {
	SessionID string  `json:"session_id"`
	StateDir  string  `json:"state_dir"`
	UpdatedAt float64 `json:"updated_at"`
}

type cdpScope struct {
	probe     *urlprobe.Probe
	stateDir  string
	sessionID string
	ownerDir  string
}

func newCDPScope(probe *urlprobe.Probe, stateDir, sessionID string) *cdpScope {
	return &cdpScope{
		probe:     probe,
		stateDir:  strings.TrimSpace(stateDir),
		sessionID: strings.TrimSpace(sessionID),
		ownerDir:  socketFallbackDir(),
	}
}

func (s *cdpScope) resolveBase() (string, bool) {
	if s.stateDir != "" {
		if raw, err := os.ReadFile(filepath.Join(s.stateDir, "cdp_url")); err == nil {
			cand := strings.TrimSpace(string(raw))
			if cand != "" {
				if base, ok := (&urlprobe.Probe{Override: cand}).DevToolsBase(); ok {
					return base, true
				}
			}
		}
	}
	p := s.probe
	if p == nil {
		p = urlprobe.Default
	}
	return p.DevToolsBase()
}

func (s *cdpScope) allowBase(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return false
	}
	port := u.Port()
	if port == "" {
		return false
	}
	ownerPath := s.portOwnerPath(port)
	raw, err := os.ReadFile(ownerPath)
	if err != nil {
		return true
	}
	var owner cdpPortOwner
	if json.Unmarshal(raw, &owner) != nil {
		return true
	}
	if s.ownsRecord(owner) {
		return true
	}
	// A session-scoped daemon (managed by lifecycle hooks) may never attach to a
	// port that was claimed by a different session unless its own session claims
	// the port again on a subsequent browser tool invocation.
	if s.sessionID != "" {
		return false
	}
	if ownerIsLive(owner) {
		return false
	}
	return true
}

func (s *cdpScope) releaseOwnedPorts() {
	dir := s.ownerDir
	if dir == "" {
		dir = socketFallbackDir()
	}
	matches, err := filepath.Glob(filepath.Join(dir, fmt.Sprintf("s23-%d-cdp-*.json", os.Getuid())))
	if err != nil {
		return
	}
	for _, m := range matches {
		raw, rerr := os.ReadFile(m)
		if rerr != nil {
			continue
		}
		var owner cdpPortOwner
		if json.Unmarshal(raw, &owner) != nil {
			continue
		}
		if s.ownsRecord(owner) {
			_ = os.Remove(m)
		}
	}
}

func (s *cdpScope) portOwnerPath(port string) string {
	dir := s.ownerDir
	if dir == "" {
		dir = socketFallbackDir()
	}
	return filepath.Join(dir, fmt.Sprintf("s23-%d-cdp-%s.json", os.Getuid(), port))
}

func (s *cdpScope) ownsRecord(owner cdpPortOwner) bool {
	if s.sessionID != "" && strings.TrimSpace(owner.SessionID) == s.sessionID {
		return true
	}
	if s.stateDir != "" && owner.StateDir != "" && sameStateDir(owner.StateDir, s.stateDir) {
		return true
	}
	return false
}

func ownerIsLive(owner cdpPortOwner) bool {
	dir := strings.TrimSpace(owner.StateDir)
	lockExists := false
	if dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "23step.lock")); err == nil {
			lockExists = true
			if !lockReleased(dir) {
				return true
			}
		}
		if st, err := ReadStatus(dir); err == nil && st.State == "running" && st.PID > 0 && !processGone(st.PID) {
			return true
		}
	}
	if !lockExists && owner.UpdatedAt > 0 {
		age := time.Since(time.UnixMilli(int64(owner.UpdatedAt * 1000)))
		if age >= -5*time.Second && age < 10*time.Second {
			return true
		}
	}
	return false
}

func sameStateDir(a, b string) bool {
	na := normalizeDirPath(a)
	nb := normalizeDirPath(b)
	return na != "" && na == nb
}

func normalizeDirPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	cleaned := filepath.Clean(p)
	if strings.HasPrefix(cleaned, "/private/tmp/") {
		return "/tmp/" + strings.TrimPrefix(cleaned, "/private/tmp/")
	}
	return cleaned
}
