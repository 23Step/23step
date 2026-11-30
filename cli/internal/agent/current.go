package agent

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/23Step/23step-client/cli/internal/contract"
)

const maxCurrentRunAge = 6 * time.Hour

// CurrentRun mirrors ~/.local/share/23step/current.json written by turn adapters
// such as 23step-grokbot-turn --begin so `23step start --join-session` attaches
// frames directly to the open run.
type CurrentRun struct {
	SessionID string `json:"session_id"`
	RunID     string `json:"run_id"`
	LastRunID string `json:"last_run_id,omitempty"`
	Open      bool   `json:"open"`
	API       string `json:"api,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	KeyFile   string `json:"key_file,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	EndedAt   string `json:"ended_at,omitempty"`
	StepURL   string `json:"step_url,omitempty"`
	ViewerURL string `json:"viewer_url,omitempty"`
}

// NormalizeAPIBase strips /v1/traces, /v1/logs, and trailing slashes from an endpoint URL.
func NormalizeAPIBase(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	for _, suf := range []string{"/v1/traces", "/v1/logs"} {
		if strings.HasSuffix(strings.ToLower(u), suf) {
			u = strings.TrimRight(u[:len(u)-len(suf)], "/")
			break
		}
	}
	return u
}

// EffectiveAPI returns the API base URL stored in CurrentRun.
func (c CurrentRun) EffectiveAPI() string {
	if a := NormalizeAPIBase(c.API); a != "" {
		return a
	}
	return NormalizeAPIBase(c.Endpoint)
}

// ResolveCurrentRun inspects current.json in stateDir (falling back to DefaultStateDir)
// and returns it when it describes an active open run compatible with explicitSession
// and explicitAPI.
func ResolveCurrentRun(stateDir, explicitSession, explicitAPI string) (CurrentRun, bool) {
	var candidates []string
	if envPath := strings.TrimSpace(os.Getenv("STEP23_CURRENT_FILE")); envPath != "" {
		candidates = append(candidates, envPath)
	} else {
		if strings.TrimSpace(stateDir) != "" {
			candidates = append(candidates, filepath.Join(stateDir, "current.json"))
		}
		if defDir, err := DefaultStateDir(); err == nil && defDir != "" && !sameStateDir(defDir, stateDir) {
			candidates = append(candidates, filepath.Join(defDir, "current.json"))
		}
	}

	wantSession := strings.TrimSpace(explicitSession)
	wantAPI := NormalizeAPIBase(explicitAPI)

	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		var cur CurrentRun
		if json.Unmarshal(raw, &cur) != nil {
			continue
		}
		cur.RunID = strings.TrimSpace(cur.RunID)
		cur.SessionID = strings.TrimSpace(cur.SessionID)
		if !cur.Open || !contract.ValidRunID(cur.RunID) {
			continue
		}
		if tsStr := firstCurrentTimestamp(cur.UpdatedAt, cur.StartedAt); tsStr != "" {
			if ts, ok := contract.ParseStepTime(tsStr); ok && time.Since(ts) > maxCurrentRunAge {
				continue
			}
		}
		if wantSession != "" && cur.SessionID != "" && cur.SessionID != wantSession {
			continue
		}
		if wantAPI != "" && cur.EffectiveAPI() != "" && !sameAPIOrigin(wantAPI, cur.EffectiveAPI()) {
			continue
		}
		return cur, true
	}
	return CurrentRun{}, false
}

func firstCurrentTimestamp(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func sameAPIOrigin(a, b string) bool {
	na := strings.ToLower(NormalizeAPIBase(a))
	nb := strings.ToLower(NormalizeAPIBase(b))
	if na == nb {
		return true
	}
	ua, ea := url.Parse(na)
	ub, eb := url.Parse(nb)
	if ea != nil || eb != nil {
		return false
	}
	return ua.Scheme == ub.Scheme && ua.Host == ub.Host && strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}

func seqFilePath(stateDir, runID string) string {
	if strings.TrimSpace(stateDir) == "" || !contract.ValidRunID(strings.TrimSpace(runID)) {
		return ""
	}
	return filepath.Join(stateDir, "queue", strings.TrimSpace(runID), "last_seq")
}

func readSavedSeq(stateDir, runID string) int {
	p := seqFilePath(stateDir, runID)
	if p == "" {
		return 0
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func writeSavedSeq(stateDir, runID string, seq int) {
	p := seqFilePath(stateDir, runID)
	if p == "" || seq <= 0 {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, []byte(strconv.Itoa(seq)+"\n"), 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func handoffCDPToRunningDaemon(parent context.Context, opt Options, baseCDP string) error {
	cdpFile := filepath.Join(opt.StateDir, "cdp_url")
	want := strings.TrimSpace(baseCDP) + "\n"
	if err := os.WriteFile(cdpFile, []byte(want), 0o600); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	select {
	case <-ctx.Done():
	case <-sig:
	}
	if cur, err := os.ReadFile(cdpFile); err == nil && string(cur) == want {
		_ = os.Remove(cdpFile)
	}
	return nil
}

func writeSavedBytes(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

