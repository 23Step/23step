package localserver

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func newLaunchID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "lnch_" + hex.EncodeToString(b[:]), nil
}

func toUnixSeconds(v int64) int64 {
	if v > 1_000_000_000_000_000 {
		return v / 1_000_000_000
	}
	if v > 1_000_000_000_000 {
		return v / 1_000
	}
	return v
}

func (s *Store) upsertHostHarnessLocked(ctx context.Context, hostname, rawHarness, workspace, model, seenAt string, seenUnix int64, deltaRuns int) {
	hostClean := contract.CleanHostname(hostname)
	hostKey := contract.NormalizeHostname(hostClean)
	if hostKey == "" {
		return
	}
	info := contract.CanonicalLaunchHarness(rawHarness)
	if info.ID == "" {
		return
	}
	sec := toUnixSeconds(seenUnix)
	if sec <= 0 {
		sec = time.Now().UTC().Unix()
	}
	if strings.TrimSpace(seenAt) == "" {
		seenAt = time.Unix(sec, 0).UTC().Format(time.RFC3339Nano)
	}
	ws := contract.CleanLocalWorkspacePath(workspace)
	model = strings.TrimSpace(model)
	if len(model) > 120 {
		model = model[:120]
	}
	if deltaRuns < 0 {
		deltaRuns = 0
	}
	initRuns := deltaRuns
	if initRuns == 0 {
		initRuns = 1
	}
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO host_harnesses (
			host_key, hostname, harness, run_count, first_seen_at, last_seen_at, last_seen_unix, last_workspace, last_model
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(host_key, harness) DO UPDATE SET
			hostname = CASE WHEN excluded.last_seen_unix >= host_harnesses.last_seen_unix AND excluded.hostname != '' THEN excluded.hostname ELSE host_harnesses.hostname END,
			run_count = host_harnesses.run_count + ?,
			first_seen_at = CASE WHEN host_harnesses.first_seen_at = '' OR (excluded.first_seen_at != '' AND excluded.first_seen_at < host_harnesses.first_seen_at) THEN excluded.first_seen_at ELSE host_harnesses.first_seen_at END,
			last_seen_at = CASE WHEN excluded.last_seen_unix >= host_harnesses.last_seen_unix THEN excluded.last_seen_at ELSE host_harnesses.last_seen_at END,
			last_seen_unix = CASE WHEN excluded.last_seen_unix >= host_harnesses.last_seen_unix THEN excluded.last_seen_unix ELSE host_harnesses.last_seen_unix END,
			last_workspace = CASE WHEN excluded.last_workspace != '' AND excluded.last_seen_unix >= host_harnesses.last_seen_unix THEN excluded.last_workspace WHEN host_harnesses.last_workspace = '' THEN excluded.last_workspace ELSE host_harnesses.last_workspace END,
			last_model = CASE WHEN excluded.last_model != '' AND excluded.last_seen_unix >= host_harnesses.last_seen_unix THEN excluded.last_model WHEN host_harnesses.last_model = '' THEN excluded.last_model ELSE host_harnesses.last_model END`,
		hostKey, hostClean, info.ID, initRuns, seenAt, seenAt, sec, ws, model, deltaRuns,
	)
}

// TouchHostDaemon records a CLI launch daemon heartbeat for hostname.
func (s *Store) TouchHostDaemon(ctx context.Context, hostname, cliVersion string, machineID ...string) error {
	hostClean := contract.CleanHostname(hostname)
	hostKey := contract.NormalizeHostname(hostClean)
	if hostKey == "" {
		return fmt.Errorf("hostname is required")
	}
	ver := strings.TrimSpace(cliVersion)
	if len(ver) > 80 {
		ver = ver[:80]
	}
	mid := ""
	if len(machineID) > 0 {
		cand := strings.TrimSpace(machineID[0])
		if contract.IsSafeLaunchID(cand) {
			mid = cand
		}
	}
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO host_daemons (host_key, hostname, machine_id, cli_version, last_seen_at, last_seen_unix)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(host_key) DO UPDATE SET
			hostname = CASE WHEN excluded.hostname != '' THEN excluded.hostname ELSE host_daemons.hostname END,
			machine_id = CASE WHEN excluded.machine_id != '' THEN excluded.machine_id ELSE host_daemons.machine_id END,
			cli_version = CASE WHEN excluded.cli_version != '' THEN excluded.cli_version ELSE host_daemons.cli_version END,
			last_seen_at = excluded.last_seen_at,
			last_seen_unix = excluded.last_seen_unix`,
		hostKey, hostClean, mid, ver, now.Format(time.RFC3339Nano), now.Unix(),
	)
	return err
}

// TouchHostSidecar records an Antigravity App sidecar heartbeat for hostname
// without altering the CLI launch daemon heartbeat columns. Returns becameOnline=true
// when the host transitioned from offline to online so callers can push an SSE update.
func (s *Store) TouchHostSidecar(ctx context.Context, hostname, cliVersion string, machineID ...string) (bool, error) {
	hostClean := contract.CleanHostname(hostname)
	hostKey := contract.NormalizeHostname(hostClean)
	if hostKey == "" {
		return false, fmt.Errorf("hostname is required")
	}
	ver := strings.TrimSpace(cliVersion)
	if len(ver) > 80 {
		ver = ver[:80]
	}
	mid := ""
	if len(machineID) > 0 {
		cand := strings.TrimSpace(machineID[0])
		if contract.IsSafeLaunchID(cand) {
			mid = cand
		}
	}
	now := time.Now().UTC()
	nowUnix := now.Unix()
	nowISO := now.Format(time.RFC3339Nano)
	s.mu.Lock()
	defer s.mu.Unlock()
	var prevUnix int64
	_ = s.db.QueryRowContext(ctx, `SELECT sidecar_last_seen_unix FROM host_daemons WHERE host_key = ?`, hostKey).Scan(&prevUnix)
	wasOnline := prevUnix > 0 && nowUnix-toUnixSeconds(prevUnix) <= contract.DaemonOnlineWindowSeconds
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO host_daemons (host_key, hostname, machine_id, cli_version, last_seen_at, last_seen_unix, sidecar_last_seen_at, sidecar_last_seen_unix)
		VALUES (?, ?, ?, ?, '', 0, ?, ?)
		ON CONFLICT(host_key) DO UPDATE SET
			hostname = CASE WHEN excluded.hostname != '' THEN excluded.hostname ELSE host_daemons.hostname END,
			machine_id = CASE WHEN excluded.machine_id != '' THEN excluded.machine_id ELSE host_daemons.machine_id END,
			cli_version = CASE WHEN excluded.cli_version != '' THEN excluded.cli_version ELSE host_daemons.cli_version END,
			sidecar_last_seen_at = excluded.sidecar_last_seen_at,
			sidecar_last_seen_unix = excluded.sidecar_last_seen_unix`,
		hostKey, hostClean, mid, ver, nowISO, nowUnix,
	)
	if err != nil {
		return false, err
	}
	return !wasOnline, nil
}

// OnlineSidecarHosts returns the normalized host keys whose 23step sidecar has
// heartbeated within DaemonOnlineWindowSeconds.
func (s *Store) OnlineSidecarHosts(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	nowUnix := time.Now().UTC().Unix()
	cutoff := nowUnix - contract.DaemonOnlineWindowSeconds
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT host_key, sidecar_last_seen_unix FROM host_daemons WHERE sidecar_last_seen_unix > 0`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var hk string
		var ts int64
		if err := rows.Scan(&hk, &ts); err != nil {
			continue
		}
		key := contract.NormalizeHostname(hk)
		if key != "" && toUnixSeconds(ts) >= cutoff {
			out[key] = true
		}
	}
	return out
}

// ObservedHostHarnesses returns canonical harness IDs recorded on hostKey.
func (s *Store) ObservedHostHarnesses(ctx context.Context, hostKey string) []string {
	key := contract.NormalizeHostname(hostKey)
	if key == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		info := contract.CanonicalLaunchHarness(raw)
		if info.ID != "" && !seen[info.ID] {
			seen[info.ID] = true
			out = append(out, info.ID)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rows, err := s.db.QueryContext(ctx, `SELECT harness FROM host_harnesses WHERE host_key = ?`, key); err == nil {
		for rows.Next() {
			var h string
			if rows.Scan(&h) == nil {
				add(h)
			}
		}
		_ = rows.Close()
	}
	if rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT harness FROM runs WHERE lower(TRIM(hostname)) = ? AND TRIM(harness) != ''`, key); err == nil {
		for rows.Next() {
			var h string
			if rows.Scan(&h) == nil {
				add(h)
			}
		}
		_ = rows.Close()
	}
	return out
}

// ListHostHarnesses returns all hosts observed in this local store (persisted host_harnesses
// merged with live runs rows so pre-existing runs appear immediately and pruned runs retain
// their observed harnesses), together with daemon heartbeat status and recent workspaces.
func (s *Store) ListHostHarnesses(ctx context.Context, localHostKey, localVersion string) ([]contract.UserHostSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	type harnessAgg struct {
		rec        contract.HostHarnessRecord
		lastUnix   int64
		modelsSeen map[string]int64
	}
	type hostAgg struct {
		summary    contract.UserHostSummary
		lastUnix   int64
		harnesses  map[string]*harnessAgg
		wsSeen     map[string]int64
		liveRunCnt int
	}
	hosts := map[string]*hostAgg{}
	getHost := func(key, display string, ts int64, tsAt string) *hostAgg {
		h, ok := hosts[key]
		if !ok {
			h = &hostAgg{
				summary: contract.UserHostSummary{
					HostKey:  key,
					Hostname: display,
				},
				harnesses: map[string]*harnessAgg{},
				wsSeen:    map[string]int64{},
			}
			hosts[key] = h
		}
		if ts >= h.lastUnix {
			h.lastUnix = ts
			if display != "" {
				h.summary.Hostname = display
			}
			if tsAt != "" {
				h.summary.LastSeenAt = tsAt
			}
		} else if h.summary.Hostname == "" && display != "" {
			h.summary.Hostname = display
		}
		return h
	}
	mergeHarness := func(h *hostAgg, rawHarness string, count int, firstAt, lastAt string, lastUnix int64, ws, model string, extraModels map[string]int64, isLive bool) {
		info := contract.CanonicalLaunchHarness(rawHarness)
		if info.ID == "" {
			return
		}
		ha, ok := h.harnesses[info.ID]
		if !ok {
			ha = &harnessAgg{
				rec: contract.HostHarnessRecord{
					Harness:         info.ID,
					Label:           info.Label,
					Binary:          info.Binary,
					CLILaunchable:   info.CLILaunchable,
					ResumeSupported: info.ResumeSupported,
					UILaunchURL:     info.UILaunchURL,
					Hint:            info.Hint,
				},
				modelsSeen: map[string]int64{},
			}
			h.harnesses[info.ID] = ha
		}
		if isLive {
			if count > ha.rec.RunCount {
				ha.rec.RunCount = count
			}
		} else {
			ha.rec.RunCount += count
		}
		if firstAt != "" && (ha.rec.FirstSeenAt == "" || firstAt < ha.rec.FirstSeenAt) {
			ha.rec.FirstSeenAt = firstAt
		}
		if lastUnix >= ha.lastUnix {
			ha.lastUnix = lastUnix
			if lastAt != "" {
				ha.rec.LastSeenAt = lastAt
			}
			if ws != "" {
				ha.rec.LastWorkspace = ws
			}
			if model != "" {
				ha.rec.LastModel = model
			}
		} else {
			if ha.rec.LastWorkspace == "" && ws != "" {
				ha.rec.LastWorkspace = ws
			}
			if ha.rec.LastModel == "" && model != "" {
				ha.rec.LastModel = model
			}
		}
		recordModel := func(m string, ts int64) {
			m = strings.TrimSpace(m)
			if m == "" || !contract.IsValidLaunchModel(m) {
				return
			}
			if prev, exists := ha.modelsSeen[m]; !exists || ts > prev {
				ha.modelsSeen[m] = ts
			}
		}
		if model != "" {
			recordModel(model, lastUnix)
		}
		for m, ts := range extraModels {
			recordModel(m, ts)
		}
		if ws != "" {
			if prev, exists := h.wsSeen[ws]; !exists || lastUnix > prev {
				h.wsSeen[ws] = lastUnix
			}
		}
	}

	// 1. Persisted host_harnesses rows (preserved even after runs are pruned/deleted).
	rows, err := s.db.QueryContext(ctx, `
		SELECT host_key, hostname, harness, run_count, first_seen_at, last_seen_at, last_seen_unix, last_workspace, last_model
		FROM host_harnesses`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var hk, hn, harness, firstAt, lastAt, ws, model string
		var cnt int
		var lastUnix int64
		if err := rows.Scan(&hk, &hn, &harness, &cnt, &firstAt, &lastAt, &lastUnix, &ws, &model); err != nil {
			_ = rows.Close()
			return nil, err
		}
		key := contract.NormalizeHostname(hk)
		if key == "" {
			key = contract.NormalizeHostname(hn)
		}
		if key == "" {
			continue
		}
		h := getHost(key, contract.CleanHostname(hn), toUnixSeconds(lastUnix), lastAt)
		mergeHarness(h, harness, cnt, firstAt, lastAt, toUnixSeconds(lastUnix), contract.CleanLocalWorkspacePath(ws), strings.TrimSpace(model), nil, false)
	}
	_ = rows.Close()

	// 2. Live runs rows so pre-existing records before schema creation are reflected accurately.
	type livePair struct {
		count      int
		firstAt    string
		lastAt     string
		lastUnix   int64
		ws         string
		model      string
		modelsSeen map[string]int64
		display    string
	}
	liveByHostHarness := map[string]map[string]*livePair{}
	runRows, err := s.db.QueryContext(ctx, `
		SELECT hostname, harness, workspace, model, created_at, updated_unix
		FROM runs
		WHERE TRIM(hostname) != ''
		ORDER BY updated_unix DESC`)
	if err != nil {
		return nil, err
	}
	for runRows.Next() {
		var hn, harness, ws, model, createdAt string
		var updUnix int64
		if err := runRows.Scan(&hn, &harness, &ws, &model, &createdAt, &updUnix); err != nil {
			_ = runRows.Close()
			return nil, err
		}
		cleanHost := contract.CleanHostname(hn)
		key := contract.NormalizeHostname(cleanHost)
		if key == "" {
			continue
		}
		sec := toUnixSeconds(updUnix)
		h := getHost(key, cleanHost, sec, createdAt)
		h.liveRunCnt++
		cleanWS := contract.CleanLocalWorkspacePath(ws)
		if cleanWS != "" {
			if prev, exists := h.wsSeen[cleanWS]; !exists || sec > prev {
				h.wsSeen[cleanWS] = sec
			}
		}
		info := contract.CanonicalLaunchHarness(harness)
		if info.ID == "" {
			continue
		}
		byH, ok := liveByHostHarness[key]
		if !ok {
			byH = map[string]*livePair{}
			liveByHostHarness[key] = byH
		}
		lp, ok := byH[info.ID]
		if !ok {
			lp = &livePair{display: cleanHost, modelsSeen: map[string]int64{}}
			byH[info.ID] = lp
		}
		lp.count++
		if createdAt != "" && (lp.firstAt == "" || createdAt < lp.firstAt) {
			lp.firstAt = createdAt
		}
		cleanModel := strings.TrimSpace(model)
		if cleanModel != "" && contract.IsValidLaunchModel(cleanModel) {
			if prev, exists := lp.modelsSeen[cleanModel]; !exists || sec > prev {
				lp.modelsSeen[cleanModel] = sec
			}
		}
		if sec >= lp.lastUnix {
			lp.lastUnix = sec
			if createdAt != "" {
				lp.lastAt = createdAt
			}
			if cleanWS != "" {
				lp.ws = cleanWS
			}
			if cleanModel != "" {
				lp.model = cleanModel
			}
		} else {
			if lp.ws == "" && cleanWS != "" {
				lp.ws = cleanWS
			}
			if lp.model == "" && cleanModel != "" {
				lp.model = cleanModel
			}
		}
	}
	_ = runRows.Close()

	for key, byH := range liveByHostHarness {
		h := hosts[key]
		if h == nil {
			continue
		}
		for hid, lp := range byH {
			mergeHarness(h, hid, lp.count, lp.firstAt, lp.lastAt, lp.lastUnix, lp.ws, lp.model, lp.modelsSeen, true)
		}
	}

	// 3. Daemon & sidecar heartbeat rows.
	nowUnix := time.Now().UTC().Unix()
	dRows, err := s.db.QueryContext(ctx, `SELECT host_key, machine_id, cli_version, last_seen_at, last_seen_unix, sidecar_last_seen_at, sidecar_last_seen_unix FROM host_daemons`)
	if err == nil {
		for dRows.Next() {
			var hk, mid, ver, lastAt, scLastAt string
			var lastUnix, scLastUnix int64
			if err := dRows.Scan(&hk, &mid, &ver, &lastAt, &lastUnix, &scLastAt, &scLastUnix); err != nil {
				break
			}
			key := contract.NormalizeHostname(hk)
			if h, ok := hosts[key]; ok {
				sec := toUnixSeconds(lastUnix)
				scSec := toUnixSeconds(scLastUnix)
				h.summary.DaemonLastSeenAt = lastAt
				h.summary.DaemonCLIVersion = ver
				h.summary.DaemonMachineID = strings.TrimSpace(mid)
				h.summary.DaemonOnline = sec > 0 && nowUnix-sec <= contract.DaemonOnlineWindowSeconds
				h.summary.SidecarLastSeenAt = scLastAt
				h.summary.SidecarOnline = scSec > 0 && nowUnix-scSec <= contract.DaemonOnlineWindowSeconds
			}
		}
		_ = dRows.Close()
	}

	out := make([]contract.UserHostSummary, 0, len(hosts))
	for _, h := range hosts {
		sum := h.summary
		if sum.Hostname == "" {
			sum.Hostname = sum.HostKey
		}
		if localHostKey != "" && sum.HostKey == localHostKey {
			sum.DaemonOnline = true
			if sum.DaemonCLIVersion == "" {
				sum.DaemonCLIVersion = firstNonEmpty(localVersion, "local")
			}
		}
		hList := make([]contract.HostHarnessRecord, 0, len(h.harnesses))
		totalRuns := 0
		type modelPair struct {
			m  string
			ts int64
		}
		for _, ha := range h.harnesses {
			if len(ha.modelsSeen) > 0 {
				mps := make([]modelPair, 0, len(ha.modelsSeen))
				for m, ts := range ha.modelsSeen {
					mps = append(mps, modelPair{m: m, ts: ts})
				}
				sort.Slice(mps, func(i, j int) bool {
					if mps[i].ts != mps[j].ts {
						return mps[i].ts > mps[j].ts
					}
					return mps[i].m < mps[j].m
				})
				if len(mps) > 20 {
					mps = mps[:20]
				}
				ha.rec.Models = make([]string, len(mps))
				for i, mp := range mps {
					ha.rec.Models[i] = mp.m
				}
			}
			hList = append(hList, ha.rec)
			totalRuns += ha.rec.RunCount
		}
		if h.liveRunCnt > totalRuns {
			totalRuns = h.liveRunCnt
		}
		sum.RunCount = totalRuns
		sort.Slice(hList, func(i, j int) bool {
			if hList[i].CLILaunchable != hList[j].CLILaunchable {
				return hList[i].CLILaunchable
			}
			if hList[i].ResumeSupported != hList[j].ResumeSupported {
				return hList[i].ResumeSupported
			}
			if hList[i].LastSeenAt != hList[j].LastSeenAt {
				return hList[i].LastSeenAt > hList[j].LastSeenAt
			}
			return hList[i].Harness < hList[j].Harness
		})
		sum.Harnesses = hList

		type wsPair struct {
			ws string
			ts int64
		}
		wps := make([]wsPair, 0, len(h.wsSeen))
		for ws, ts := range h.wsSeen {
			wps = append(wps, wsPair{ws: ws, ts: ts})
		}
		sort.Slice(wps, func(i, j int) bool {
			if wps[i].ts != wps[j].ts {
				return wps[i].ts > wps[j].ts
			}
			return wps[i].ws < wps[j].ws
		})
		if len(wps) > 20 {
			wps = wps[:20]
		}
		sum.Workspaces = make([]string, len(wps))
		for i, wp := range wps {
			sum.Workspaces[i] = wp.ws
		}
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DaemonOnline != out[j].DaemonOnline {
			return out[i].DaemonOnline
		}
		if out[i].LastSeenAt != out[j].LastSeenAt {
			return out[i].LastSeenAt > out[j].LastSeenAt
		}
		return out[i].Hostname < out[j].Hostname
	})
	return out, nil
}

// CreateSessionLaunch inserts a new pending session launch job into the local SQLite store.
func (s *Store) CreateSessionLaunch(ctx context.Context, job contract.SessionLaunchJob) (contract.SessionLaunchJob, error) {
	if job.ID == "" {
		id, err := newLaunchID()
		if err != nil {
			return contract.SessionLaunchJob{}, err
		}
		job.ID = id
	}
	now := time.Now().UTC()
	nowISO := now.Format(time.RFC3339Nano)
	nowUnix := now.Unix()
	job.Status = contract.LaunchStatusPending
	job.CreatedAt = nowISO
	job.UpdatedAt = nowISO
	if job.HostKey == "" {
		job.HostKey = contract.NormalizeHostname(job.Hostname)
	}
	info := contract.CanonicalLaunchHarness(job.Harness)
	job.Harness = info.ID
	job.HarnessLabel = info.Label
	ctxJSON := "[]"
	if len(job.ContextItems) > 0 {
		if b, err := json.Marshal(job.ContextItems); err == nil {
			ctxJSON = string(b)
		}
	}

	if tm := strings.TrimSpace(job.TargetMachineID); tm != "" && !contract.IsSafeLaunchID(tm) {
		return contract.SessionLaunchJob{}, fmt.Errorf("invalid target_machine_id")
	} else {
		job.TargetMachineID = tm
	}
	job.SessionID = contract.CleanLaunchSessionID(job.SessionID)
	if job.SessionID == "" && job.ResumeSessionID != "" {
		job.SessionID = contract.CleanLaunchSessionID(job.ResumeSessionID)
	}
	job.RunID = contract.CleanLaunchLinkID(job.RunID)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO session_launch_requests (
			id, host_key, hostname, harness, workspace, model, permission_mode,
			prompt, effective_prompt, mode, mode_reason, resume_session_id, resume_conversation_id,
			session_id, run_id,
			context_items_json, command_preview, status, pid, log_path, output_tail, error,
			claimed_by_host, target_machine_id, claimed_by_machine_id, created_at, created_unix, claimed_at, started_at, finished_at, updated_at, updated_unix
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?, ?,0,'','','','',?,'',?,?, '','','',?,?)`,
		job.ID, job.HostKey, job.Hostname, job.Harness, job.Workspace, job.Model, job.PermissionMode,
		job.Prompt, job.EffectivePrompt, job.Mode, job.ModeReason, job.ResumeSessionID, job.ResumeConversationID,
		job.SessionID, job.RunID,
		ctxJSON, job.CommandPreview, job.Status, job.TargetMachineID, nowISO, nowUnix, nowISO, nowUnix,
	)
	if err != nil {
		return contract.SessionLaunchJob{}, err
	}
	return job, nil
}

const localLaunchSelectCols = `
	id, host_key, hostname, harness, workspace, model, permission_mode,
	prompt, effective_prompt, mode, mode_reason, resume_session_id, resume_conversation_id,
	session_id, run_id,
	context_items_json, command_preview, status, pid, log_path, output_tail, error,
	claimed_by_host, target_machine_id, claimed_by_machine_id, created_at, claimed_at, started_at, finished_at, updated_at`

func scanLocalLaunch(scan func(dest ...any) error) (contract.SessionLaunchJob, error) {
	var j contract.SessionLaunchJob
	var ctxJSON string
	if err := scan(
		&j.ID, &j.HostKey, &j.Hostname, &j.Harness, &j.Workspace, &j.Model, &j.PermissionMode,
		&j.Prompt, &j.EffectivePrompt, &j.Mode, &j.ModeReason, &j.ResumeSessionID, &j.ResumeConversationID,
		&j.SessionID, &j.RunID,
		&ctxJSON, &j.CommandPreview, &j.Status, &j.PID, &j.LogPath, &j.OutputTail, &j.Error,
		&j.ClaimedByHost, &j.TargetMachineID, &j.ClaimedByMachineID, &j.CreatedAt, &j.ClaimedAt, &j.StartedAt, &j.FinishedAt, &j.UpdatedAt,
	); err != nil {
		return contract.SessionLaunchJob{}, err
	}
	j.HarnessLabel = contract.CanonicalLaunchHarness(j.Harness).Label
	if strings.TrimSpace(ctxJSON) != "" && ctxJSON != "[]" {
		_ = json.Unmarshal([]byte(ctxJSON), &j.ContextItems)
	}
	return j, nil
}

// ListSessionLaunches returns the most recent launch jobs (up to limit, default 40).
func (s *Store) ListSessionLaunches(ctx context.Context, limit int) ([]contract.SessionLaunchJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 40
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT `+localLaunchSelectCols+` FROM session_launch_requests ORDER BY created_unix DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.SessionLaunchJob{}
	for rows.Next() {
		j, err := scanLocalLaunch(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, nil
}

// GetSessionLaunch retrieves one launch job by ID.
func (s *Store) GetSessionLaunch(ctx context.Context, id string) (contract.SessionLaunchJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := scanLocalLaunch(s.db.QueryRowContext(ctx, `SELECT `+localLaunchSelectCols+` FROM session_launch_requests WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.SessionLaunchJob{}, ErrNotFound
	}
	return j, err
}

// ClaimSessionLaunches atomically transitions up to limit pending CLI launch jobs
// (excluding Antigravity App sidecar jobs) for hostname to claimed.
// Jobs pinned to a target_machine_id can only be claimed by a daemon presenting that exact machineID.
func (s *Store) ClaimSessionLaunches(ctx context.Context, hostname string, limit int, machineID ...string) ([]contract.SessionLaunchJob, error) {
	mid := ""
	if len(machineID) > 0 {
		mid = machineID[0]
	}
	return s.ClaimSessionLaunchesWithModes(ctx, hostname, limit, mid, nil)
}

// ClaimSessionLaunchesWithModes atomically transitions up to limit pending jobs for hostname
// to claimed, isolated by execution mode:
//   - empty modes (regular CLI daemon): excludes mode = 'sidecar' so CLI daemons never steal Antigravity sidecar jobs.
//   - modes containing only 'sidecar' (23step sidecar): selects only mode = 'sidecar' jobs.
func (s *Store) ClaimSessionLaunchesWithModes(ctx context.Context, hostname string, limit int, machineID string, modes []string) ([]contract.SessionLaunchJob, error) {
	hostClean := contract.CleanHostname(hostname)
	hostKey := contract.NormalizeHostname(hostClean)
	if hostKey == "" {
		return nil, fmt.Errorf("hostname is required")
	}
	mid := ""
	if cand := strings.TrimSpace(machineID); contract.IsSafeLaunchID(cand) {
		mid = cand
	}
	if limit <= 0 {
		limit = 4
	}
	if limit > 4 {
		limit = 4
	}
	sidecarOnly := false
	includeSidecar := false
	for _, m := range modes {
		if strings.EqualFold(strings.TrimSpace(m), contract.LaunchModeSidecar) {
			includeSidecar = true
		}
	}
	if len(modes) > 0 && includeSidecar {
		sidecarOnly = true
		for _, m := range modes {
			if !strings.EqualFold(strings.TrimSpace(m), contract.LaunchModeSidecar) {
				sidecarOnly = false
				break
			}
		}
	}
	modeFilterSQL := " AND mode <> 'sidecar'"
	if sidecarOnly {
		modeFilterSQL = " AND mode = 'sidecar'"
	} else if includeSidecar {
		modeFilterSQL = ""
	}
	now := time.Now().UTC()
	nowISO := now.Format(time.RFC3339Nano)
	nowUnix := now.Unix()

	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM session_launch_requests
		WHERE host_key = ? AND status = ? AND (target_machine_id = '' OR target_machine_id = ?)`+modeFilterSQL+`
		ORDER BY created_unix ASC, rowid ASC
		LIMIT ?`, hostKey, contract.LaunchStatusPending, mid, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()

	claimed := make([]contract.SessionLaunchJob, 0, len(ids))
	for _, id := range ids {
		res, err := s.db.ExecContext(ctx, `
			UPDATE session_launch_requests
			SET status = ?, claimed_by_host = ?, claimed_by_machine_id = ?, claimed_at = ?, updated_at = ?, updated_unix = ?
			WHERE id = ? AND status = ? AND (target_machine_id = '' OR target_machine_id = ?)`+modeFilterSQL,
			contract.LaunchStatusClaimed, hostClean, mid, nowISO, nowISO, nowUnix, id, contract.LaunchStatusPending, mid,
		)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n != 1 {
			continue
		}
		if j, err := scanLocalLaunch(s.db.QueryRowContext(ctx, `SELECT `+localLaunchSelectCols+` FROM session_launch_requests WHERE id = ?`, id).Scan); err == nil {
			claimed = append(claimed, j)
		}
	}
	return claimed, nil
}

// ClaimSessionLaunchByID atomically claims a specific pending launch job for immediate local execution.
func (s *Store) ClaimSessionLaunchByID(ctx context.Context, id, claimedByHost string) (contract.SessionLaunchJob, bool, error) {
	now := time.Now().UTC()
	nowISO := now.Format(time.RFC3339Nano)
	nowUnix := now.Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE session_launch_requests
		SET status = ?, claimed_by_host = ?, claimed_at = ?, updated_at = ?, updated_unix = ?
		WHERE id = ? AND status = ?`,
		contract.LaunchStatusClaimed, contract.CleanHostname(claimedByHost), nowISO, nowISO, nowUnix, id, contract.LaunchStatusPending,
	)
	if err != nil {
		return contract.SessionLaunchJob{}, false, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return contract.SessionLaunchJob{}, false, nil
	}
	j, err := scanLocalLaunch(s.db.QueryRowContext(ctx, `SELECT `+localLaunchSelectCols+` FROM session_launch_requests WHERE id = ?`, id).Scan)
	if err != nil {
		return contract.SessionLaunchJob{}, false, err
	}
	return j, true, nil
}

// UpdateSessionLaunchStatus records running/completed/failed transitions reported by the daemon or local launcher.
func (s *Store) UpdateSessionLaunchStatus(ctx context.Context, id string, upd contract.UpdateSessionLaunchStatusRequest) (contract.SessionLaunchJob, error) {
	status := strings.ToLower(strings.TrimSpace(upd.Status))
	switch status {
	case contract.LaunchStatusRunning, contract.LaunchStatusCompleted, contract.LaunchStatusFailed:
	default:
		return contract.SessionLaunchJob{}, fmt.Errorf("invalid status %q", upd.Status)
	}
	now := time.Now().UTC()
	nowISO := now.Format(time.RFC3339Nano)
	nowUnix := now.Unix()
	tail := strings.TrimSpace(upd.OutputTail)
	if tail != "" {
		tail, _, _ = contract.RedactTracePII(tail, true)
		tail = strings.TrimSpace(tail)
	}
	if len(tail) > 4096 {
		tail = tail[len(tail)-4096:]
	}
	errMsg := strings.TrimSpace(upd.Error)
	if errMsg != "" {
		errMsg, _, _ = contract.RedactTracePII(errMsg, true)
		errMsg = strings.TrimSpace(errMsg)
	}
	if len(errMsg) > 1024 {
		errMsg = errMsg[:1024]
	}
	logPath := strings.TrimSpace(upd.LogPath)
	if logPath != "" {
		normLog := strings.ReplaceAll(logPath, "\\", "/")
		base := path.Base(normLog)
		if base == "." || base == "/" {
			logPath = ""
		} else {
			logPath = base
		}
	}
	if len(logPath) > 512 {
		logPath = logPath[:512]
	}
	preview := strings.TrimSpace(upd.CommandPreview)
	if preview != "" {
		preview, _, _ = contract.RedactTracePII(preview, true)
		preview = strings.TrimSpace(preview)
	}
	if len(preview) > 1024 {
		preview = preview[:1024]
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := scanLocalLaunch(s.db.QueryRowContext(ctx, `SELECT `+localLaunchSelectCols+` FROM session_launch_requests WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.SessionLaunchJob{}, ErrNotFound
	}
	if err != nil {
		return contract.SessionLaunchJob{}, err
	}
	if cur.Status == contract.LaunchStatusCanceled {
		return cur, nil
	}
	startedAt := cur.StartedAt
	finishedAt := cur.FinishedAt
	if status == contract.LaunchStatusRunning && startedAt == "" {
		startedAt = nowISO
	}
	if (status == contract.LaunchStatusCompleted || status == contract.LaunchStatusFailed) && finishedAt == "" {
		finishedAt = nowISO
	}
	pid := cur.PID
	if upd.PID > 0 {
		pid = upd.PID
	}
	if logPath == "" {
		logPath = cur.LogPath
	}
	if preview == "" {
		preview = cur.CommandPreview
	}
	if tail == "" {
		tail = cur.OutputTail
	}
	sessID := cur.SessionID
	if sessID == "" {
		sessID = contract.CleanLaunchSessionID(upd.SessionID)
	}
	runID := cur.RunID
	if runID == "" {
		runID = contract.CleanLaunchLinkID(upd.RunID)
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE session_launch_requests
		SET status = ?, pid = ?, log_path = ?, command_preview = ?, output_tail = ?, error = ?,
			session_id = ?, run_id = ?,
			started_at = ?, finished_at = ?, updated_at = ?, updated_unix = ?
		WHERE id = ?`,
		status, pid, logPath, preview, tail, errMsg, sessID, runID, startedAt, finishedAt, nowISO, nowUnix, id,
	)
	if err != nil {
		return contract.SessionLaunchJob{}, err
	}
	return scanLocalLaunch(s.db.QueryRowContext(ctx, `SELECT `+localLaunchSelectCols+` FROM session_launch_requests WHERE id = ?`, id).Scan)
}

// LinkSessionLaunchRun attaches a recorded session_id and/or foreground run_id to an existing launch job.
func (s *Store) LinkSessionLaunchRun(ctx context.Context, launchID, sessionID, runID string, isBackground bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.linkSessionLaunchRunLocked(ctx, launchID, sessionID, runID, isBackground)
}

func (s *Store) linkSessionLaunchRunLocked(ctx context.Context, launchID, sessionID, runID string, isBackground bool) {
	id := strings.TrimSpace(launchID)
	if !contract.IsSafeLaunchID(id) {
		return
	}
	sessID := contract.CleanLaunchSessionID(sessionID)
	rid := contract.CleanLaunchLinkID(runID)
	if isBackground {
		rid = ""
	}
	if sessID == "" && rid == "" {
		return
	}
	var status, curSess, curRun string
	if err := s.db.QueryRowContext(ctx, `SELECT status, session_id, run_id FROM session_launch_requests WHERE id = ?`, id).Scan(&status, &curSess, &curRun); err != nil {
		return
	}
	if status == contract.LaunchStatusCanceled {
		return
	}
	nextSess := curSess
	if nextSess == "" && sessID != "" {
		nextSess = sessID
	}
	nextRun := curRun
	if nextRun == "" && rid != "" {
		nextRun = rid
	}
	if nextSess == curSess && nextRun == curRun {
		return
	}
	now := time.Now().UTC()
	_, _ = s.db.ExecContext(ctx, `
		UPDATE session_launch_requests
		SET session_id = ?, run_id = ?, updated_at = ?, updated_unix = ?
		WHERE id = ?`,
		nextSess, nextRun, now.Format(time.RFC3339Nano), now.Unix(), id,
	)
}

// CancelSessionLaunch cancels a still-pending launch job.
func (s *Store) CancelSessionLaunch(ctx context.Context, id string) (contract.SessionLaunchJob, bool, error) {
	now := time.Now().UTC()
	nowISO := now.Format(time.RFC3339Nano)
	nowUnix := now.Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE session_launch_requests
		SET status = ?, finished_at = ?, updated_at = ?, updated_unix = ?
		WHERE id = ? AND status = ?`,
		contract.LaunchStatusCanceled, nowISO, nowISO, nowUnix, id, contract.LaunchStatusPending,
	)
	if err != nil {
		return contract.SessionLaunchJob{}, false, err
	}
	n, _ := res.RowsAffected()
	j, gerr := scanLocalLaunch(s.db.QueryRowContext(ctx, `SELECT `+localLaunchSelectCols+` FROM session_launch_requests WHERE id = ?`, id).Scan)
	if errors.Is(gerr, sql.ErrNoRows) {
		return contract.SessionLaunchJob{}, false, ErrNotFound
	}
	if gerr != nil {
		return contract.SessionLaunchJob{}, false, gerr
	}
	return j, n == 1, nil
}
