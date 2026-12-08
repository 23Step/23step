//go:build e2e_agents

package e2eagents

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type liveWidgetMemberCreds struct {
	Role          string   `json:"role"`
	Email         string   `json:"email"`
	Teams         []string `json:"teams"`
	Squads        []string `json:"squads"`
	WriteKey      string   `json:"write_key"`
	ReadKey       string   `json:"read_key"`
	RWKey         string   `json:"rw_key"`
	LegacyRWUIKey string   `json:"rw_ui_key"`
	SessionCookie string   `json:"session_cookie"`
}

func (m liveWidgetMemberCreds) effectiveRWKey() string {
	if m.RWKey != "" {
		return m.RWKey
	}
	return m.LegacyRWUIKey
}

type liveWidgetProvisionDoc struct {
	OrgID         string                           `json:"org_id"`
	OrgName       string                           `json:"org_name"`
	OwnerEmail    string                           `json:"owner_email"`
	Plan          string                           `json:"plan"`
	RetentionDays int                              `json:"retention_days"`
	Topology      string                           `json:"topology"`
	Teams         map[string]string                `json:"teams"`
	Squads        map[string]string                `json:"squads"`
	Members       map[string]liveWidgetMemberCreds `json:"members"`
}

func TestLiveWidgetElectronTeamAndSquadNotifications(t *testing.T) {
	cfg := loadE2EConfig(t)
	if cfg.AgentFilter != "all" && cfg.AgentFilter != "live-widget" {
		t.Skipf("skipping live-widget Electron GUI test for STEP23_E2E_AGENT=%s", cfg.AgentFilter)
	}

	provPath := strings.TrimSpace(os.Getenv("STEP23_E2E_PROVISION_FILE"))
	if provPath == "" {
		if cfg.AgentFilter == "all" {
			t.Skip("STEP23_E2E_PROVISION_FILE unset; skipping live-widget GUI suite during STEP23_E2E_AGENT=all")
		}
		t.Fatal("STEP23_E2E_PROVISION_FILE is required for STEP23_E2E_AGENT=live-widget (run ./web-app/deploy/provision-dev-e2e.sh --mint-keys --owner-email e2e-live-widget-owner@23step.com --org-name \"23step E2E Live Widget\" --topology live-widget --out-file <path>)")
	}

	rawProv, err := os.ReadFile(provPath)
	if err != nil {
		t.Fatalf("read provision file %s: %v", provPath, err)
	}
	var prov liveWidgetProvisionDoc
	if err := json.Unmarshal(rawProv, &prov); err != nil {
		t.Fatalf("parse provision file %s: %v", provPath, err)
	}
	if prov.OrgID == "" || prov.OrgName != "23step E2E Live Widget" {
		t.Fatalf("expected org \"23step E2E Live Widget\", got id=%q name=%q", prov.OrgID, prov.OrgName)
	}
	for _, role := range []string{"owner", "squadmate", "teammate", "orgonly"} {
		m, ok := prov.Members[role]
		if !ok || m.Email == "" || m.WriteKey == "" || m.ReadKey == "" || m.effectiveRWKey() == "" || m.SessionCookie == "" {
			t.Fatalf("provision file missing complete credentials for member role %q", role)
		}
	}
	for _, teamName := range []string{"Core Engineering", "Platform"} {
		if prov.Teams[teamName] == "" {
			t.Fatalf("provision file missing team %q (teams=%+v)", teamName, prov.Teams)
		}
	}
	for _, squadName := range []string{"Checkout", "Payments", "Infra"} {
		if prov.Squads[squadName] == "" {
			t.Fatalf("provision file missing squad %q (squads=%+v)", squadName, prov.Squads)
		}
	}

	t.Run("ProvisionedOrgAndMembersSnapshotPreflight", func(t *testing.T) {
		for _, role := range []string{"owner", "squadmate", "teammate", "orgonly"} {
			m := prov.Members[role]
			res, body := doHTTP(t, http.MethodGet, cfg.APIURL+"/app/live/snapshot", m.ReadKey, "", nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("GET /app/live/snapshot for %s (%s) = %d: %s", role, m.Email, res.StatusCode, body)
			}
			var snap struct {
				NotifySquads *bool `json:"notify_squads"`
				NotifyTeams  *bool `json:"notify_teams"`
			}
			if err := json.Unmarshal([]byte(body), &snap); err != nil {
				t.Fatalf("decode snapshot for %s: %v\n%s", role, err, body)
			}
			if snap.NotifySquads == nil || !*snap.NotifySquads || snap.NotifyTeams == nil || !*snap.NotifyTeams {
				t.Fatalf("expected default notify_squads=true and notify_teams=true for %s (%s), got body=%s", role, m.Email, body)
			}
		}
		t.Logf("[live-widget] verified org=%s (%s) with 4 active members on %s", prov.OrgID, prov.OrgName, cfg.APIURL)
	})

	t.Run("ElectronGUI_TeamAndSquadNotifications", func(t *testing.T) {
		electronBin := strings.TrimSpace(os.Getenv("STEP23_ELECTRON_BIN"))
		if electronBin == "" {
			electronBin = "/opt/step23-overlay-electron/node_modules/electron/dist/electron"
		}
		if _, err := os.Stat(electronBin); err != nil {
			if p, lerr := exec.LookPath("step23-electron"); lerr == nil {
				electronBin = p
			} else if cfg.AgentFilter == "all" {
				t.Skip("Electron runtime not installed in this container; skipping live-widget GUI suite during STEP23_E2E_AGENT=all")
			} else {
				t.Fatalf("Electron binary not found at %s (run inside step23-live-widget-e2e:latest)", electronBin)
			}
		}

		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		driverScript := filepath.Join(wd, "playwright_live_widget.mjs")
		desktopDir := filepath.Join(cfg.RepoRoot, "..", "desktop")

		var (
			ctx    context.Context
			cancel context.CancelFunc
		)
		if isVncHoldEnabled() {
			ctx, cancel = context.WithCancel(context.Background())
		} else {
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		}
		defer cancel()

		cmd := exec.CommandContext(ctx, "node", driverScript,
			"--api", cfg.APIURL,
			"--provision-file", provPath,
			"--desktop-dir", desktopDir,
			"--electron-bin", electronBin,
		)
		cmd.Dir = cfg.RepoRoot
		cmd.Env = os.Environ()
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		if isVncEnabled() {
			cmd.Stderr = io.MultiWriter(&stderr, os.Stderr)
		} else {
			cmd.Stderr = &stderr
		}
		runErr := cmd.Run()
		if runErr != nil {
			t.Fatalf("[live-widget] Electron GUI E2E driver failed (%v)\nstdout:\n%s\nstderr:\n%s", runErr, stdout.String(), stderr.String())
		}

		var summary struct {
			OK                     bool              `json:"ok"`
			OrgID                  string            `json:"org_id"`
			OrgName                string            `json:"org_name"`
			Members                map[string]string `json:"members"`
			Phases                 []string          `json:"phases"`
			HarnessPromptLatencyMS map[string]int    `json:"harness_prompt_latency_ms"`
		}
		parsed := false
		for _, line := range strings.Split(stdout.String(), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "{") {
				continue
			}
			if json.Unmarshal([]byte(line), &summary) == nil && summary.OK {
				parsed = true
				break
			}
		}
		if !parsed || !summary.OK {
			t.Fatalf("[live-widget] unexpected driver output (missing ok:true summary)\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		}
		wantPhases := []string{
			"1_boot_4_electron_instances_and_linux_geometry",
			"2_visibility_matrix_and_authenticated_shot_popups",
			"3_bidirectional_multi_member_isolation",
			"4_electron_settings_mute_teams_and_suppress_shot_popup",
			"5_electron_settings_mute_squads_self_unmuted_and_restore",
			"6_server_settings_sse_sync_to_electron_gui",
			"7_owner_self_runs_always_unmuted",
			"8_live_completion_transition_across_members",
			"9_waiting_for_user_question_and_inline_notif_presets",
			"10_background_subagent_tab_isolation",
			"11_all_harnesses_prompt_to_live_widget_latency",
		}
		gotPhase := make(map[string]bool, len(summary.Phases))
		for _, p := range summary.Phases {
			gotPhase[p] = true
		}
		for _, wp := range wantPhases {
			if !gotPhase[wp] {
				t.Fatalf("[live-widget] missing completed phase %q (got phases=%v)", wp, summary.Phases)
			}
		}
		for _, hid := range []string{"claude", "codex", "cursor", "gemini", "antigravity", "antigravity_turn2", "cline", "grokbot"} {
			if _, ok := summary.HarnessPromptLatencyMS[hid]; !ok {
				t.Fatalf("[live-widget] missing prompt latency measurement for harness %q (got=%v)", hid, summary.HarnessPromptLatencyMS)
			}
		}
		t.Logf("[live-widget] ALL %d Electron GUI phases passed for org=%s (%s): %v (prompt_latency_ms=%v)",
			len(summary.Phases), summary.OrgID, summary.OrgName, summary.Phases, summary.HarnessPromptLatencyMS)
	})
}
