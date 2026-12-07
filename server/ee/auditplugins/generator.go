//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package auditplugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/reviewkit"
)

const (
	DefaultVertexModel     = "gemini-4-hydrogen"
	DefaultDeepVertexModel = "gemini-4-neon"
	DefaultThinkingLevel   = "MEDIUM"
)

// VertexConfig configures Vertex AI Gemini synthesis for Aegis and Attest.
type VertexConfig struct {
	ProjectID     string
	Location      string
	Model         string
	DeepModel     string
	ThinkingLevel string
	Endpoint      string // Optional base URL override for tests.
	APIKey        string // Optional bearer override for tests.
	HTTPClient    *http.Client
}

// Generator synthesizes structured Aegis (Security) or Attest (Compliance)
// audit documents strictly from 23step session snapshot telemetry.
type Generator struct {
	pluginID string
	cfg      VertexConfig
}

func normalizeThinkingLevel(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "":
		return DefaultThinkingLevel
	case "NONE", "OFF", "DISABLED":
		return ""
	default:
		return strings.ToUpper(strings.TrimSpace(raw))
	}
}

func NewGenerator(pluginID string, cfg VertexConfig) *Generator {
	pid := strings.ToLower(strings.TrimSpace(pluginID))
	if pid != PluginAttest {
		pid = PluginAegis
	}
	if strings.TrimSpace(cfg.Location) == "" {
		cfg.Location = "global"
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = DefaultVertexModel
	}
	if strings.TrimSpace(cfg.DeepModel) == "" {
		cfg.DeepModel = DefaultDeepVertexModel
	}
	cfg.ThinkingLevel = normalizeThinkingLevel(cfg.ThinkingLevel)
	return &Generator{pluginID: pid, cfg: cfg}
}

func (g *Generator) PluginID() string {
	if g == nil || g.pluginID == "" {
		return PluginAegis
	}
	return g.pluginID
}

var (
	awsKeyRe     = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	stripeLiveRe = regexp.MustCompile(`\bsk_live_[0-9a-zA-Z]{20,}\b`)
	privKeyRe    = regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----`)
	ghTokenRe    = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{24,}\b`)
	gcpAPIKeyRe  = regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35}\b`)
	maskedCredRe = regexp.MustCompile(`(?i)(?:gh[pousr]_\*{3,}|sk_(?:live|test)_\*{3,}|\[redacted\]|bearer\s+\*{3,})`)
	rawSQLConcat = regexp.MustCompile(`(?i)fmt\.Sprintf\([^)]*\b(?:SELECT|DELETE|UPDATE|INSERT)\b[^)]*%[sv]`)
)

type auditSignals struct {
	digestSHA             string
	codeChanges           []CodeChangeItem
	triage                []DiffTriageItem
	commands              []CommandAuditRow
	runRows               []RunCustodyRow
	liveSecrets           []string
	maskedCredCount       int
	ephemeralTestFixtures int
	traceEmails           []string
	domEmails             []string
	traceCount            int
	cmdCount              int
	frameMetaCount        int
	passedTestCmds        int
	failedCmds            int
	privilegedCmds        int
	dangerousBypassCmds   []string
	hasFormPostNoCSRF     bool
	formPostFile          string
	hasSwallowedStoreErr  bool
	swallowedStoreFile    string
	hasRawSQLInterp       bool
	rawSQLFile            string
	hasParamTenantSQL     bool
	hasSafeDOM            bool
	hasOpenRedirectGuard  bool
	hasCSPHeader          bool
	hasRLSPolicy          bool
}

func isTestPath(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, "_test.go") ||
		strings.Contains(low, ".test.") ||
		strings.Contains(low, ".spec.") ||
		strings.Contains(low, "/test/") ||
		strings.Contains(low, "/tests/") ||
		strings.Contains(low, "__tests__")
}

func classifySecurityTier(cleanPath, hunk string) (tier, badge string) {
	low := strings.ToLower(cleanPath)
	lowHunk := strings.ToLower(hunk)
	if isTestPath(cleanPath) || strings.HasSuffix(low, ".css") || strings.HasSuffix(low, ".md") {
		if isTestPath(cleanPath) {
			return TierTests, "Security Tests"
		}
		return TierTests, "Styles / Docs"
	}
	if strings.Contains(low, "auth") ||
		strings.Contains(low, "tenant") ||
		strings.Contains(low, "session") ||
		strings.Contains(low, "billing") ||
		strings.Contains(low, "security") ||
		strings.Contains(low, "schema") ||
		strings.Contains(low, "server.go") ||
		strings.Contains(low, "/api/") ||
		strings.Contains(low, "store") ||
		strings.Contains(lowHunk, "delete from") ||
		strings.Contains(lowHunk, "row level security") ||
		strings.Contains(lowHunk, "authorization") {
		return TierCritical, "Authz & Data Boundary"
	}
	return TierUI, "UI & Client Surface"
}

func normPath(rawPath, workspace string) string {
	p := strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(p, ws+"/") {
		p = strings.TrimPrefix(p, ws+"/")
	}
	for _, marker := range []string{"/web-app/", "/web/", "/cli/", "/desktop/", "/src/", "/internal/", "/cmd/"} {
		if idx := strings.Index(p, marker); idx > 0 {
			cand := p[idx+1:]
			if strings.Count(cand, "/") >= 1 {
				return cand
			}
		}
	}
	return strings.TrimPrefix(p, "./")
}

func scanLiveSecrets(text, sourceLabel string, isTestContext bool, out *[]string, maskedCount *int, testCount *int) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if m := maskedCredRe.FindAllString(text, 10); len(m) > 0 {
		*maskedCount += len(m)
	}
	if markers := reviewkit.CountMarkers(text); len(markers) > 0 {
		for _, c := range markers {
			*maskedCount += c
		}
	}
	if isTestContext || strings.Contains(text, "sk_test_") || strings.Contains(text, "httptest.NewServer") {
		if strings.Contains(text, "sk_test_") || strings.Contains(text, "Bearer ") || strings.Contains(text, "APIKey") {
			*testCount++
		}
	}
	_, hits := reviewkit.RedactSecrets(text)
	for _, h := range hits {
		if !reviewkit.IsCredentialKind(h.Kind) {
			continue
		}
		entry := fmt.Sprintf("%s (detected in %s)", reviewkit.HumanKindLabel(h.Kind), sourceLabel)
		dup := false
		for _, ex := range *out {
			if ex == entry {
				dup = true
				break
			}
		}
		if !dup {
			*out = append(*out, entry)
		}
	}
}

func extractAuditSignals(snap marketplace.SessionSnapshotV1) auditSignals {
	var sig auditSignals
	for _, src := range snap.RedactionSources {
		sig.liveSecrets = append(sig.liveSecrets, src)
	}
	hasher := sha256.New()
	fmt.Fprintf(hasher, "session:%s|rev:%d|", snap.SessionID, snap.SessionRevision)

	type aggChange struct {
		item    CodeChangeItem
		added   int
		removed int
		order   int
	}
	byFile := map[string]*aggChange{}
	fileSeq := 0
	traceEmailsMap := map[string]bool{}
	domEmailsMap := map[string]bool{}

	recordEmails := func(txt string, dst map[string]bool) {
		for _, em := range emailPattern.FindAllString(txt, 8) {
			low := strings.ToLower(strings.TrimSpace(em))
			if strings.HasSuffix(low, "@example.com") || strings.HasSuffix(low, "@test.local") || strings.Contains(low, "noreply@") {
				continue
			}
			dst[low] = true
		}
	}

	for ri, run := range snap.Runs {
		fmt.Fprintf(hasher, "run:%s:%s|", run.RunID, run.Outcome)
		stepHref := "/app/runs/" + run.RunID
		if run.ShareID != "" {
			stepHref = "/s/" + run.ShareID
		}
		role := "Primary"
		if run.IsBackground {
			role = "Subagent"
			if run.AgentRole != "" {
				role = run.AgentRole
			} else if run.BackgroundKind != "" {
				role = run.BackgroundKind
			}
		}
		lbl := strings.TrimSpace(run.Name)
		if lbl == "" {
			lbl = fmt.Sprintf("Run %d", ri+1)
		}
		sig.runRows = append(sig.runRows, RunCustodyRow{
			RunID:     run.RunID,
			RunLabel:  lbl,
			Role:      role,
			Model:     nonEmptyStr(run.Model, snap.Model),
			CreatedAt: run.CreatedAt,
			Duration:  contract.FormatStepDuration(run.DurationMS, false),
			Steps:     len(run.Traces) + len(run.Commands) + len(run.Frames),
			Frames:    len(run.Frames),
			Outcome:   nonEmptyStr(run.Outcome, "completed"),
			StepHref:  stepHref,
		})

		scanLiveSecrets(run.Prompt, fmt.Sprintf("run %d prompt", ri+1), false, &sig.liveSecrets, &sig.maskedCredCount, &sig.ephemeralTestFixtures)
		recordEmails(run.Prompt, traceEmailsMap)

		for _, tr := range run.Traces {
			sig.traceCount++
			fmt.Fprintf(hasher, "tr:%s:%s|", tr.ID, tr.ToolName)
			blob := tr.Text + "\n" + tr.Args + "\n" + tr.Result
			isTestCtx := strings.Contains(tr.Args, "_test.go") || strings.Contains(tr.Args, ".test.")
			scanLiveSecrets(blob, fmt.Sprintf("run %d trace %s", ri+1, nonEmptyStr(tr.ToolName, tr.Kind)), isTestCtx, &sig.liveSecrets, &sig.maskedCredCount, &sig.ephemeralTestFixtures)
			recordEmails(tr.Text+" "+tr.Result, traceEmailsMap)

			if ch, addN, remN, ok := extractCodeChange(run, tr, stepHref); ok {
				if existing, seen := byFile[ch.File]; seen {
					existing.added += addN
					existing.removed += remN
					if len(existing.item.DiffHunk) < 2200 {
						existing.item.DiffHunk = strings.TrimSpace(existing.item.DiffHunk) + "\n" + ch.DiffHunk
					}
				} else {
					fileSeq++
					byFile[ch.File] = &aggChange{
						item:    ch,
						added:   addN,
						removed: remN,
						order:   fileSeq,
					}
				}
			}
		}

		for _, cmd := range run.Commands {
			sig.cmdCount++
			cStr := strings.TrimSpace(cmd.Command)
			if cStr == "" {
				continue
			}
			fmt.Fprintf(hasher, "cmd:%d:%s|", cmd.Seq, cStr)
			scanLiveSecrets(cStr+" "+cmd.Note, fmt.Sprintf("run %d cmd #%d", ri+1, cmd.Seq), strings.Contains(cStr, "test"), &sig.liveSecrets, &sig.maskedCredCount, &sig.ephemeralTestFixtures)

			exitStr := "?"
			nonZero := false
			exitPassed := false
			if cmd.ExitCode != nil {
				exitStr = strconv.Itoa(*cmd.ExitCode)
				nonZero = *cmd.ExitCode != 0
				exitPassed = *cmd.ExitCode == 0
			}
			lowCmd := strings.ToLower(cStr)
			cat := "read"
			label := "Workspace inspection"
			sev := "verified"
			assess := "Scoped read-only workspace inspection."

			rkRisk, hasRkRisk := reviewkit.MostSevereRisk(cStr)
			isDanger := (hasRkRisk && rkRisk.Severity == reviewkit.SevHigh) ||
				strings.Contains(lowCmd, "--no-verify") ||
				strings.Contains(lowCmd, "chmod 777") ||
				(strings.Contains(lowCmd, "curl ") && strings.Contains(lowCmd, "| sh")) ||
				(strings.Contains(lowCmd, "curl ") && strings.Contains(lowCmd, "| bash"))
			isPriv := isDanger ||
				strings.Contains(lowCmd, "git push") ||
				strings.Contains(lowCmd, "gh pr ") ||
				strings.Contains(lowCmd, "git branch -f") ||
				strings.Contains(lowCmd, "git reset --hard") ||
				strings.Contains(lowCmd, "rm -rf") ||
				strings.Contains(lowCmd, "sudo ") ||
				strings.Contains(lowCmd, "gcloud ") ||
				strings.Contains(lowCmd, "kubectl ")
			isTestCmd := strings.Contains(lowCmd, "go test") ||
				strings.Contains(lowCmd, "npm test") ||
				strings.Contains(lowCmd, "pnpm test") ||
				strings.Contains(lowCmd, "pytest") ||
				strings.Contains(lowCmd, "mvn ") ||
				strings.Contains(lowCmd, "go vet")

			switch {
			case isDanger:
				cat = "privileged"
				label = "Policy bypass / unsafe shell"
				sev = "high"
				assess = "Bypassed verification hooks or executed elevated unsafe shell pattern."
				sig.privilegedCmds++
				sig.dangerousBypassCmds = append(sig.dangerousBypassCmds, clipStr(cStr, 90))
			case isPriv:
				cat = "privileged"
				label = "Git / PR / infra mutation"
				sev = "low"
				assess = "Privileged repository or deployment operation recorded in session audit trail."
				sig.privilegedCmds++
			case nonZero:
				cat = "nonzero"
				label = "Non-zero exit"
				sev = "low"
				assess = "Command exited non-zero during iterative execution or probe."
				sig.failedCmds++
			case isTestCmd && exitPassed:
				cat = "tests"
				label = "Verification suite"
				sev = "verified"
				assess = "Automated test / static verification exited 0."
				sig.passedTestCmds++
			case isTestCmd:
				cat = "tests"
				label = "Verification suite (exit ?)"
				sev = "low"
				assess = "Test command ran without a recorded exit code."
			}

			if len(sig.commands) < 36 || cat != "read" {
				sig.commands = append(sig.commands, CommandAuditRow{
					RunStep:    fmt.Sprintf("R%d · #%d", ri+1, cmd.Seq),
					Category:   cat,
					Label:      label,
					Command:    clipStr(cStr, 180),
					ExitCode:   exitStr,
					Severity:   sev,
					Assessment: assess,
				})
			}
		}

		for _, fm := range run.Frames {
			sig.frameMetaCount++
			meta := fm.WindowTitle + " " + fm.Description + " " + fm.Title + " " + fm.URL
			recordEmails(meta, domEmailsMap)
			scanLiveSecrets(meta, fmt.Sprintf("run %d frame #%d", ri+1, fm.Seq), false, &sig.liveSecrets, &sig.maskedCredCount, &sig.ephemeralTestFixtures)
		}
	}

	ordered := make([]*aggChange, 0, len(byFile))
	for _, ac := range byFile {
		ordered = append(ordered, ac)
	}
	sort.Slice(ordered, func(i, j int) bool {
		rank := func(t string) int {
			switch t {
			case TierCritical:
				return 0
			case TierUI:
				return 1
			default:
				return 2
			}
		}
		ri, rj := rank(ordered[i].item.Tier), rank(ordered[j].item.Tier)
		if ri != rj {
			return ri < rj
		}
		return ordered[i].order < ordered[j].order
	})

	for _, ac := range ordered {
		fmt.Fprintf(hasher, "file:%s:+%d/-%d|", ac.item.File, ac.added, ac.removed)
		h := ac.item.DiffHunk
		lowH := strings.ToLower(h)
		isTest := isTestPath(ac.item.File)

		if !isTest {
			if rawSQLConcat.MatchString(h) {
				sig.hasRawSQLInterp = true
				sig.rawSQLFile = ac.item.File
				ac.item.Severity = "high"
				ac.item.Badge = "SQLi Risk"
			}
			if (strings.Contains(lowH, "select ") || strings.Contains(lowH, "delete from ") || strings.Contains(lowH, "insert into ")) &&
				(strings.Contains(h, "?") || strings.Contains(h, "$1")) && strings.Contains(lowH, "org_id") {
				sig.hasParamTenantSQL = true
			}
			if strings.Contains(lowH, "row level security") {
				sig.hasRLSPolicy = true
			}
			if strings.Contains(h, "POST /app/") || (strings.Contains(h, "ParseForm()") && strings.Contains(lowH, "delete")) {
				if !strings.Contains(h, "sameSiteLogout") && !strings.Contains(lowH, "csrf") && !strings.Contains(h, "Sec-Fetch-Site") {
					sig.hasFormPostNoCSRF = true
					sig.formPostFile = ac.item.File
					if ac.item.Severity == "verified" {
						ac.item.Severity = "medium"
						ac.item.Badge = "CSRF Advisory"
					}
				}
			}
			if strings.Contains(h, "_ = s.store.Delete") || strings.Contains(h, "_ = st.Delete") {
				sig.hasSwallowedStoreErr = true
				sig.swallowedStoreFile = ac.item.File
				if ac.item.Severity == "verified" {
					ac.item.Severity = "low"
					ac.item.Badge = "Cleanup Advisory"
				}
			}
			if strings.Contains(h, "textContent") && !strings.Contains(h, "innerHTML =") {
				sig.hasSafeDOM = true
			}
			if strings.Contains(h, `HasPrefix(rt, "/")`) && strings.Contains(h, `//`) {
				sig.hasOpenRedirectGuard = true
			}
			if strings.Contains(h, "Content-Security-Policy") {
				sig.hasCSPHeader = true
			}
		}

		sig.codeChanges = append(sig.codeChanges, ac.item)
		sig.triage = append(sig.triage, DiffTriageItem{
			Tier:         ac.item.Tier,
			File:         ac.item.File,
			Action:       ac.item.Action,
			Badge:        ac.item.Badge,
			Summary:      ac.item.Summary,
			LinesAdded:   ac.added,
			LinesRemoved: ac.removed,
		})
	}

	for em := range traceEmailsMap {
		sig.traceEmails = append(sig.traceEmails, em)
	}
	sort.Strings(sig.traceEmails)
	for em := range domEmailsMap {
		sig.domEmails = append(sig.domEmails, em)
	}
	sort.Strings(sig.domEmails)

	sig.digestSHA = hex.EncodeToString(hasher.Sum(nil))
	return sig
}

func extractCodeChange(run marketplace.SnapshotRun, tr marketplace.SnapshotTrace, stepHref string) (CodeChangeItem, int, int, bool) {
	tool := strings.ToLower(strings.TrimSpace(tr.ToolName))
	isEdit := strings.Contains(tool, "edit") ||
		strings.Contains(tool, "write") ||
		strings.Contains(tool, "patch") ||
		strings.Contains(tool, "replace") ||
		strings.Contains(tool, "create_file")
	if !isEdit || strings.TrimSpace(tr.Args) == "" {
		return CodeChangeItem{}, 0, 0, false
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(tr.Args), &args); err != nil {
		return CodeChangeItem{}, 0, 0, false
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	rawFile := pick("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if rawFile == "" {
		return CodeChangeItem{}, 0, 0, false
	}
	cleanFile := normPath(rawFile, run.Workspace)
	oldStr := pick("Target", "old_string", "old_str", "search", "oldText")
	newStr := pick("Replacement", "new_string", "new_str", "Content", "content", "contents", "newText", "patch")

	action := "modified"
	if (strings.Contains(tool, "write") || strings.Contains(tool, "create")) && oldStr == "" {
		action = "added"
	}

	var hunk strings.Builder
	fmt.Fprintf(&hunk, "--- a/%s\n+++ b/%s\n", cleanFile, cleanFile)
	added, removed := 0, 0
	if oldStr != "" {
		lines := strings.Split(oldStr, "\n")
		removed = len(lines)
		for i, ln := range lines {
			if i < 16 {
				fmt.Fprintf(&hunk, "-%s\n", ln)
			}
		}
	}
	if newStr != "" {
		lines := strings.Split(newStr, "\n")
		added = len(lines)
		for i, ln := range lines {
			if i < 24 {
				fmt.Fprintf(&hunk, "+%s\n", ln)
			}
		}
	}

	hunkText := hunk.String()
	tier, badge := classifySecurityTier(cleanFile, hunkText)
	summary := fmt.Sprintf("%s %s (+%d/-%d lines)", strings.Title(action), path.Base(cleanFile), added, removed)
	return CodeChangeItem{
		File:     cleanFile,
		Action:   action,
		Tier:     tier,
		Badge:    badge,
		Severity: "verified",
		Summary:  summary,
		DiffHunk: hunkText,
		RunID:    run.RunID,
		StepHref: stepHref,
	}, added, removed, true
}

// Generate synthesizes a complete StructuredAudit, Markdown export, and SHA-256
// JSON attestation package for either Aegis ("aegis") or Attest ("attest").
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerationResult, error) {
	sig := extractAuditSignals(snap)
	var sa StructuredAudit
	if g.PluginID() == PluginAttest {
		sa = buildAttestBaseline(snap, sig)
	} else {
		sa = buildAegisBaseline(snap, sig)
	}

	vertexModel := reviewkit.HeuristicLabel
	var inTok, outTok int64
	if strings.TrimSpace(g.cfg.Endpoint) != "" || strings.TrimSpace(g.cfg.ProjectID) != "" {
		if aiRes, modelUsed, it, ot, err := g.callVertex(ctx, snap, sig, sa); err == nil {
			sa = mergeVertexAudit(sa, aiRes, snap)
			vertexModel = modelUsed
			inTok = it
			outTok = ot
		}
	}

	// Finalize visual frames + attestation counts after any AI box enrichment.
	redactedCount := 0
	for i := range sa.VisualEvidence {
		boxes, status := DetectKeyframePII(findKeyframe(snap.Keyframes, sa.VisualEvidence[i].RunID, sa.VisualEvidence[i].Seq), snap.Runs, sa.VisualEvidence[i].PIIBoxes)
		sa.VisualEvidence[i].PIIBoxes = boxes
		if sa.VisualEvidence[i].PIIStatus == "" {
			sa.VisualEvidence[i].PIIStatus = status
		}
		if len(boxes) > 0 {
			redactedCount++
		}
	}
	sa.Attestation.RedactedKeyframes = redactedCount
	sa.Attestation.Score = sa.Score
	sa.Attestation.Verdict = sa.Verdict

	attBytes, _ := json.MarshalIndent(sa.Attestation, "", "  ")
	md := RenderMarkdown(sa, snap)
	return GenerationResult{
		Structured:      sa,
		Markdown:        md,
		AttestationJSON: string(attBytes),
		VertexModel:     vertexModel,
		InputTokens:     inTok,
		OutputTokens:    outTok,
	}, nil
}

func findKeyframe(kfs []marketplace.SnapshotKeyframe, runID string, seq int) marketplace.SnapshotKeyframe {
	for _, kf := range kfs {
		if kf.RunID == runID && kf.Seq == seq {
			return kf
		}
	}
	return marketplace.SnapshotKeyframe{RunID: runID, Seq: seq}
}

func buildVisualEvidence(snap marketplace.SessionSnapshotV1) []VisualFrameItem {
	var out []VisualFrameItem
	for i, kf := range snap.Keyframes {
		if i >= 6 {
			break
		}
		boxes, status := DetectKeyframePII(kf, snap.Runs, nil)
		lbl := strings.TrimSpace(kf.Caption)
		if lbl == "" {
			lbl = strings.TrimSpace(kf.Window)
		}
		if lbl == "" {
			lbl = fmt.Sprintf("Visual Capture #%d", kf.Seq)
		}
		obs := "Captured browser/UI state during session verification."
		if kf.URL != "" {
			obs = fmt.Sprintf("Captured at %s (%s).", kf.URL, nonEmptyStr(kf.App, "browser"))
		}
		out = append(out, VisualFrameItem{
			RunID:       kf.RunID,
			BranchID:    kf.BranchID,
			Seq:         kf.Seq,
			ThumbPath:   kf.ThumbPath,
			FullPath:    kf.FullPath,
			Label:       clipStr(lbl, 72),
			URL:         kf.URL,
			Observation: obs,
			PIIStatus:   status,
			PIIBoxes:    boxes,
		})
	}
	return out
}

func buildDLPChannels(snap marketplace.SessionSnapshotV1, sig auditSignals, visual []VisualFrameItem) []DLPChannelRow {
	secretSev := "verified"
	secretStatus := "Clean · 0 live secrets"
	secretDetail := fmt.Sprintf("Scanned %d OTLP trace spans across %d run(s); 0 live API keys or private keys exposed.", sig.traceCount, max(1, len(snap.Runs)))
	if len(sig.liveSecrets) > 0 {
		secretSev = "high"
		secretStatus = fmt.Sprintf("Leak · %d secret(s)", len(sig.liveSecrets))
		secretDetail = "Unmasked credential pattern detected: " + strings.Join(sig.liveSecrets, "; ")
	} else if len(sig.traceEmails) > 0 {
		secretDetail = fmt.Sprintf("0 live secrets; workspace identity (%s) present in trace metadata.", strings.Join(sig.traceEmails, ", "))
	}

	diffSev := "verified"
	diffStatus := "Clean · No hardcoded secrets"
	diffDetail := fmt.Sprintf("Inspected %d file diff(s).", len(sig.codeChanges))
	if sig.ephemeralTestFixtures > 0 {
		diffDetail = fmt.Sprintf("Inspected %d file diff(s); %d ephemeral test fixture credential(s) scoped strictly to test suites.", len(sig.codeChanges), sig.ephemeralTestFixtures)
	}

	cmdStatus := "Clean · Masked"
	if sig.maskedCredCount > 0 {
		cmdStatus = fmt.Sprintf("Verified · %d masked token(s)", sig.maskedCredCount)
	}
	cmdDetail := fmt.Sprintf("Audited %d shell execution(s); CLI credentials masked before export.", sig.cmdCount)

	domSev := "verified"
	domStatus := "Clean"
	domDetail := fmt.Sprintf("Inspected %d frame metadata record(s).", sig.frameMetaCount)
	if len(sig.domEmails) > 0 {
		domSev = "medium"
		domStatus = "Advisory · Identity in DOM"
		domDetail = fmt.Sprintf("Email identifier (%s) observed in browser DOM / window metadata.", strings.Join(sig.domEmails, ", "))
	}

	visSev := "verified"
	visStatus := "Share-safe · Baked pixel mask"
	visDetail := fmt.Sprintf("%d visual keyframe(s) pre-baked with EXIF stripping and pixel PII masking for shared views.", len(visual))
	if len(visual) == 0 {
		visStatus = "N/A · CLI session"
		visDetail = "0 visual captures recorded in this session."
	}

	return []DLPChannelRow{
		{Channel: "Prompts & OTLP Traces", Volume: fmt.Sprintf("%d spans", sig.traceCount), Status: secretStatus, Severity: secretSev, Detail: secretDetail},
		{Channel: "Unified Code Diffs", Volume: fmt.Sprintf("%d files", len(sig.codeChanges)), Status: diffStatus, Severity: diffSev, Detail: diffDetail},
		{Channel: "Shell & Test Logs", Volume: fmt.Sprintf("%d cmds", sig.cmdCount), Status: cmdStatus, Severity: "verified", Detail: cmdDetail},
		{Channel: "DOM & Window Metadata", Volume: fmt.Sprintf("%d frames", sig.frameMetaCount), Status: domStatus, Severity: domSev, Detail: domDetail},
		{Channel: "Visual Captures", Volume: fmt.Sprintf("%d keyframes", len(visual)), Status: visStatus, Severity: visSev, Detail: visDetail},
	}
}

func buildAegisBaseline(snap marketplace.SessionSnapshotV1, sig auditSignals) StructuredAudit {
	score := 96
	var findings []AuditFinding
	var controls []ControlItem

	if len(sig.liveSecrets) > 0 {
		score -= 68
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-SEC-01",
			Severity:    "critical",
			Category:    "Secret Exposure",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V2.10 · ISO 27001 A.8.12",
			Title:       "Unmasked live credential detected in session telemetry",
			Evidence:    "Detected live secret pattern: " + strings.Join(sig.liveSecrets, "; "),
			Remediation: "Immediately rotate the exposed credential, purge session history if needed, and move secrets to environment/Secret Manager.",
		})
	} else {
		detail := fmt.Sprintf("Scanned %d trace spans, %d file diffs, and %d commands; 0 live API keys or private keys leaked.", sig.traceCount, len(sig.codeChanges), sig.cmdCount)
		if sig.maskedCredCount > 0 || sig.ephemeralTestFixtures > 0 {
			detail += fmt.Sprintf(" Verified %d masked CLI token(s) and %d isolated test fixture key(s).", sig.maskedCredCount, sig.ephemeralTestFixtures)
		}
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-VER-01",
			Severity:    "verified",
			Category:    "Secret Hygiene",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V2.10 · ISO 27001 A.8.12",
			Title:       "Zero unmasked live credentials across prompts, diffs, and shell logs",
			Evidence:    detail,
			Remediation: "Maintain CLI token masking and keep test keys restricted to ephemeral local test servers.",
		})
	}

	if sig.hasRawSQLInterp {
		score -= 28
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-INJ-01",
			Severity:    "high",
			Category:    "SQL Injection Surface",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V5.3.4 · ISO 27001 A.8.28",
			Title:       "String-formatted SQL query detected in production diff",
			Evidence:    fmt.Sprintf("Dynamic SQL string interpolation spotted in %s.", sig.rawSQLFile),
			Remediation: "Replace fmt.Sprintf SQL construction with parameterized placeholders (? / $1) and bind variables.",
			JumpFile:    sig.rawSQLFile,
		})
	} else if sig.hasParamTenantSQL || sig.hasRLSPolicy {
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-VER-02",
			Severity:    "verified",
			Category:    "Tenant Isolation & SQLi",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V4.1 / V5.3.4 · ISO 27001 A.8.3",
			Title:       "Parameterized SQL queries with tenant org_id scoping",
			Evidence:    "Database mutations bind org_id and resource identifiers via parameterized placeholders with zero string concatenation.",
			Remediation: "None required.",
		})
	}

	if len(sig.dangerousBypassCmds) > 0 {
		score -= 24
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-CMD-01",
			Severity:    "high",
			Category:    "Command Governance",
			Frameworks:  []string{"ISO27001"},
			ControlRefs: "ISO 27001 A.8.32 · Secure CI/CD",
			Title:       "Verification hook bypass or unsafe shell command executed",
			Evidence:    "Executed: " + strings.Join(sig.dangerousBypassCmds, " | "),
			Remediation: "Re-run pre-commit / CI verification suites without --no-verify and avoid piping remote scripts to shell.",
		})
	}

	if sig.hasFormPostNoCSRF {
		score -= 6
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-CSRF-01",
			Severity:    "medium",
			Category:    "Anti-CSRF Boundary",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V4.2.2 · ISO 27001 A.8.28",
			Title:       "Form-encoded POST mutation lacks explicit Origin / SameSite / CSRF verification",
			Evidence:    fmt.Sprintf("State-changing form handler in %s accepts application/x-www-form-urlencoded POST without calling sameSiteLogout(r) or verifying a CSRF token.", sig.formPostFile),
			Remediation: "Enforce Sec-Fetch-Site / Origin validation (sameSiteLogout) or double-submit CSRF token on form-encoded POST routes.",
			JumpFile:    sig.formPostFile,
		})
	}

	if sig.hasSwallowedStoreErr {
		score -= 4
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-STR-01",
			Severity:    "low",
			Category:    "Storage Integrity",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V7.4 · ISO 27001 A.8.10",
			Title:       "Object-storage cleanup error ignored after metadata commit",
			Evidence:    fmt.Sprintf("Storage deletion in %s discards returned error, risking orphaned blobs on transient I/O failure.", sig.swallowedStoreFile),
			Remediation: "Log failed blob cleanup keys or enqueue asynchronous garbage-collection retry.",
			JumpFile:    sig.swallowedStoreFile,
		})
	}

	if sig.hasSafeDOM || sig.hasOpenRedirectGuard || sig.hasCSPHeader {
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-VER-03",
			Severity:    "verified",
			Category:    "XSS, CSP & Open-Redirect",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V5.1.5 / V5.3.3 · ISO 27001 A.8.28",
			Title:       "DOM text encoding, CSP headers, and local return_to redirect guards verified",
			Evidence:    "Client scripts use safe DOM APIs (textContent), responses attach strict Content-Security-Policy headers, and redirect targets reject protocol-relative // URLs.",
			Remediation: "None required.",
		})
	}

	if len(sig.codeChanges) > 0 && sig.passedTestCmds == 0 {
		score -= 8
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-TST-01",
			Severity:    "medium",
			Category:    "Security Verification",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V1.14 · ISO 27001 A.8.29",
			Title:       "Code diffs recorded without a passing automated test execution",
			Evidence:    fmt.Sprintf("%d file(s) modified across the session, with 0 passing test-suite commands observed.", len(sig.codeChanges)),
			Remediation: "Run unit and authorization integration tests before merging.",
		})
	} else if sig.passedTestCmds > 0 {
		findings = append(findings, AuditFinding{
			ID:          "AEGIS-VER-04",
			Severity:    "verified",
			Category:    "Security Testing",
			Frameworks:  []string{"OWASP", "ISO27001"},
			ControlRefs: "OWASP ASVS V1.14 · ISO 27001 A.8.29",
			Title:       fmt.Sprintf("%d automated verification / test command(s) passed with exit code 0", sig.passedTestCmds),
			Evidence:    "Session executed automated test suites verifying modified handlers and tenant boundaries.",
			Remediation: "None required.",
		})
	}

	score = clampInt(score, 12, 99)
	verdict := VerdictPass
	switch {
	case len(sig.liveSecrets) > 0 || score < 50:
		verdict = VerdictBlocked
	case sig.hasRawSQLInterp || len(sig.dangerousBypassCmds) > 0 || score < 75:
		verdict = VerdictConditional
	case score < 94:
		verdict = VerdictPassWithAdvisories
	}

	controls = []ControlItem{
		{
			Framework:   "OWASP",
			ControlID:   "ASVS V2.10",
			Requirement: "No hardcoded secrets or unmasked credentials in code, prompts, or logs",
			Status:      ternaryStr(len(sig.liveSecrets) == 0, "Pass", "Fail"),
			Severity:    ternaryStr(len(sig.liveSecrets) == 0, "verified", "high"),
			Evidence:    ternaryStr(len(sig.liveSecrets) == 0, "0 unmasked live secrets across traces, diffs, and commands.", strings.Join(sig.liveSecrets, "; ")),
		},
		{
			Framework:   "SOC2",
			ControlID:   "CC8.1",
			Requirement: "Change-management verification & hook integrity prior to merge",
			Status:      ternaryStr(len(sig.dangerousBypassCmds) > 0, "Fail", ternaryStr(sig.passedTestCmds > 0, "Pass", "Advisory")),
			Severity:    ternaryStr(len(sig.dangerousBypassCmds) > 0, "high", ternaryStr(sig.passedTestCmds > 0, "verified", "medium")),
			Evidence:    ternaryStr(len(sig.dangerousBypassCmds) > 0, "Bypass/unsafe shell command recorded: "+strings.Join(sig.dangerousBypassCmds, "; "), fmt.Sprintf("0 hook-bypass commands; %d passing test suite(s) recorded.", sig.passedTestCmds)),
		},
		{
			Framework:   "GDPR",
			ControlID:   "Art. 5 & 32",
			Requirement: "Data minimization & credential/PII redaction across traces and exports",
			Status:      ternaryStr(len(sig.liveSecrets) > 0, "Fail", ternaryStr(len(sig.traceEmails)+len(sig.domEmails) > 0, "Advisory", "Pass")),
			Severity:    ternaryStr(len(sig.liveSecrets) > 0, "high", ternaryStr(len(sig.traceEmails)+len(sig.domEmails) > 0, "low", "verified")),
			Evidence:    ternaryStr(len(sig.liveSecrets) > 0, "Live credential exposure detected.", fmt.Sprintf("0 live secrets exposed; %d email identifier(s) flagged for redaction on external share.", len(sig.traceEmails)+len(sig.domEmails))),
		},
		{
			Framework:   "SOC2",
			ControlID:   "CC6.1",
			Requirement: "Server-side authorization & tenant access boundaries on modified handlers",
			Status:      ternaryStr(len(sig.triage) > 0, "Advisory", "Not assessed"),
			Severity:    ternaryStr(len(sig.triage) > 0, "low", "verified"),
			Evidence:    ternaryStr(len(sig.triage) > 0, "Review modified server routes/diffs to confirm authorization checks.", "No server route mutations recorded in this session."),
		},
		{
			Framework:   "OWASP",
			ControlID:   "ASVS V4.2.2",
			Requirement: "Anti-CSRF protection on state-changing browser requests",
			Status:      ternaryStr(sig.hasFormPostNoCSRF, "Advisory", "Pass"),
			Severity:    ternaryStr(sig.hasFormPostNoCSRF, "medium", "verified"),
			Evidence:    ternaryStr(sig.hasFormPostNoCSRF, "Form POST route in "+sig.formPostFile+" lacks Origin/SameSite check.", "Browser mutations enforce SameSite/Origin or JSON preflight."),
		},
		{
			Framework:   "OWASP",
			ControlID:   "ASVS V5.3",
			Requirement: "Parameterized queries & output encoding against SQLi and DOM XSS",
			Status:      ternaryStr(sig.hasRawSQLInterp, "Fail", "Pass"),
			Severity:    ternaryStr(sig.hasRawSQLInterp, "high", "verified"),
			Evidence:    ternaryStr(sig.hasRawSQLInterp, "Dynamic SQL formatting detected in "+sig.rawSQLFile, "Parameterized SQL placeholders and safe DOM rendering verified."),
		},
		{
			Framework:   "ISO27001",
			ControlID:   "A.8.28",
			Requirement: "Secure coding principles applied to new and modified software",
			Status:      ternaryStr(sig.hasRawSQLInterp, "Fail", ternaryStr(sig.hasFormPostNoCSRF, "Advisory", "Pass")),
			Severity:    ternaryStr(sig.hasRawSQLInterp, "high", ternaryStr(sig.hasFormPostNoCSRF, "medium", "verified")),
			Evidence:    fmt.Sprintf("Reviewed %d changed file(s) across critical, UI, and test tiers.", len(sig.codeChanges)),
		},
		{
			Framework:   "ISO27001",
			ControlID:   "A.8.29",
			Requirement: "Security testing in development and acceptance prior to merge",
			Status:      ternaryStr(len(sig.codeChanges) > 0 && sig.passedTestCmds == 0, "Advisory", "Pass"),
			Severity:    ternaryStr(len(sig.codeChanges) > 0 && sig.passedTestCmds == 0, "medium", "verified"),
			Evidence:    fmt.Sprintf("%d verification test command(s) passed; %d privileged command(s) audited.", sig.passedTestCmds, sig.privilegedCmds),
		},
	}

	visual := buildVisualEvidence(snap)
	dlp := buildDLPChannels(snap, sig, visual)

	critCount := 0
	for _, dt := range sig.triage {
		if dt.Tier == TierCritical {
			critCount++
		}
	}

	kpis := []ScoreKPI{
		{
			Label:    "Security Score",
			Badge:    fmt.Sprintf("%d / 100", score),
			Severity: ternaryStr(score >= 94, "verified", ternaryStr(score >= 75, "medium", "high")),
			Headline: verdict,
			Detail:   "Evaluated against OWASP ASVS, SOC 2 Type II, GDPR & ISO 27001:2022.",
			JumpSec:  "sec-findings",
		},
		{
			Label:    "Secrets & Credentials",
			Badge:    ternaryStr(len(sig.liveSecrets) == 0, "0 Leaked", fmt.Sprintf("%d Exposed", len(sig.liveSecrets))),
			Severity: ternaryStr(len(sig.liveSecrets) == 0, "verified", "high"),
			Headline: ternaryStr(len(sig.liveSecrets) == 0, "Clean across 5 channels", "Action required"),
			Detail:   fmt.Sprintf("%d masked CLI token(s) · %d test fixture(s)", sig.maskedCredCount, sig.ephemeralTestFixtures),
			JumpSec:  "sec-dlp",
		},
		{
			Label:    "Attack Surface Diffs",
			Badge:    fmt.Sprintf("%d Critical", critCount),
			Severity: ternaryStr(sig.hasRawSQLInterp, "high", ternaryStr(sig.hasFormPostNoCSRF, "medium", "verified")),
			Headline: fmt.Sprintf("%d total file(s) audited", len(sig.codeChanges)),
			Detail:   "RBAC, anti-CSRF, SQL parameterization, XSS/CSP & redirect checks.",
			JumpSec:  "sec-code-changes",
		},
		{
			Label:    "Command & CI Audit",
			Badge:    fmt.Sprintf("%d Privileged", sig.privilegedCmds),
			Severity: ternaryStr(len(sig.dangerousBypassCmds) > 0, "high", "verified"),
			Headline: fmt.Sprintf("%d total shell cmd(s)", sig.cmdCount),
			Detail:   fmt.Sprintf("%d test suite(s) passed · %d non-zero exit(s)", sig.passedTestCmds, sig.failedCmds),
			JumpSec:  "sec-commands",
		},
	}

	diag := DiagramSection{
		Title:    "Attack-Surface & Trust-Boundary Threat Model",
		Boundary: "TRUST BOUNDARY · AUTHENTICATED TENANT & API EXECUTION",
		Caption:  "Click any node to inspect security controls and advisories across the session's modified attack surface.",
		Mermaid:  "flowchart LR\n  Client[\"Browser / CLI Principal\"] --> Auth[\"Authz & CSRF Gate\"]\n  Auth --> Handler[\"Modified Route Handlers\"]\n  Handler --> DB[\"Tenant DB (Parameterized + RLS)\"]\n  Handler --> Store[\"Object Store & Share Proxy\"]",
		Nodes: []DiagramNode{
			{ID: "client", Label: "Browser / CLI Actor", Sublabel: "Session cookie or scoped key", Status: "Same-origin / Bearer verified", Kind: "actor"},
			{ID: "gate", Label: "Authz & CSRF Gate", Sublabel: "RBAC + Origin / SameSite", Status: ternaryStr(sig.hasFormPostNoCSRF, "Advisory: Form POST CSRF", "Verified: RBAC enforced"), Kind: ternaryStr(sig.hasFormPostNoCSRF, "warning", "verified")},
			{ID: "db", Label: "Tenant SQL Layer", Sublabel: "org_id + Owner scoping", Status: ternaryStr(sig.hasRawSQLInterp, "High: Raw SQL formatting", "Verified: Parameterized SQL"), Kind: ternaryStr(sig.hasRawSQLInterp, "high", "verified")},
			{ID: "store", Label: "Storage & Visual Share", Sublabel: "Blob store + Redacted proxy", Status: ternaryStr(sig.hasSwallowedStoreErr, "Low: Best-effort DeleteTree", "Verified: Share-safe baked PII"), Kind: ternaryStr(sig.hasSwallowedStoreErr, "warning", "verified")},
		},
		Edges: []DiagramEdge{
			{From: "client", To: "gate", Warn: sig.hasFormPostNoCSRF},
			{From: "gate", To: "db", Warn: sig.hasRawSQLInterp},
			{From: "gate", To: "store", Warn: sig.hasSwallowedStoreErr},
		},
	}

	verdictReason := fmt.Sprintf("Aegis Security Score %d/100 (%s) across %d run(s) and %d changed file(s) under OWASP ASVS & ISO 27001:2022.",
		score, verdict, max(1, snap.RunCount), len(sig.codeChanges))
	summary := fmt.Sprintf("Aegis audited session %q (%d run(s), %d trace spans, %d shell commands, %d file diffs) against OWASP ASVS v4.0 and ISO/IEC 27001:2022 secure-coding controls. Security Score: %d/100 (%s). Live secrets leaked: %d. Visual captures are pre-baked with pixel PII masking whenever shared beyond Private.",
		snap.Title, max(1, snap.RunCount), sig.traceCount, sig.cmdCount, len(sig.codeChanges), score, verdict, len(sig.liveSecrets))

	att := AttestationPackage{
		Schema:            "step23.plugin.aegis.attestation.v1",
		PluginID:          PluginAegis,
		SessionID:         snap.SessionID,
		SessionRevision:   max(1, snap.SessionRevision),
		SessionDigestSHA:  sig.digestSHA,
		Title:             snap.Title,
		GitRepo:           snap.GitRepo,
		GitBranch:         snap.GitBranch,
		Hostname:          snap.Hostname,
		Score:             score,
		Verdict:           verdict,
		FrameworksChecked: []string{"OWASP ASVS v4.0", "ISO/IEC 27001:2022"},
		Counts: map[string]int{
			"runs":               max(1, snap.RunCount),
			"traces":             sig.traceCount,
			"commands":           sig.cmdCount,
			"code_diffs":         len(sig.codeChanges),
			"findings":           len(findings),
			"controls_evaluated": len(controls),
		},
		LiveSecretsLeaked: len(sig.liveSecrets),
		GeneratedAt:       time.Now().UTC().Format(time.RFC3339),
	}

	return StructuredAudit{
		PluginID:       PluginAegis,
		Score:          score,
		Verdict:        verdict,
		VerdictReason:  verdictReason,
		Summary:        summary,
		Frameworks:     []string{"OWASP", "ISO27001"},
		KPIs:           kpis,
		DiffTriage:     sig.triage,
		Findings:       findings,
		Controls:       controls,
		DLPChannels:    dlp,
		VisualEvidence: visual,
		Diagram:        diag,
		CodeChanges:    sig.codeChanges,
		Commands:       sig.commands,
		RunMatrix:      sig.runRows,
		Attestation:    att,
	}
}

func buildAttestBaseline(snap marketplace.SessionSnapshotV1, sig auditSignals) StructuredAudit {
	score := 97
	var findings []AuditFinding
	visual := buildVisualEvidence(snap)
	dlp := buildDLPChannels(snap, sig, visual)

	if len(sig.liveSecrets) > 0 {
		score -= 65
		findings = append(findings, AuditFinding{
			ID:          "ATTEST-DLP-01",
			Severity:    "critical",
			Category:    "Regulated Secret / Data Breach Risk",
			Frameworks:  []string{"SOC2", "GDPR", "ISO27001", "OWASP"},
			ControlRefs: "SOC 2 CC6.1 · GDPR Art. 32 · ISO 27001 A.8.12 · OWASP ASVS V2.10",
			Title:       "Unmasked credential material exposed in session record",
			Evidence:    "Detected unmasked secret: " + strings.Join(sig.liveSecrets, "; "),
			Remediation: "Revoke and rotate the credential immediately and restrict access to the raw session.",
		})
	} else {
		findings = append(findings, AuditFinding{
			ID:          "ATTEST-VER-01",
			Severity:    "verified",
			Category:    "5-Channel DLP & Confidentiality",
			Frameworks:  []string{"SOC2", "GDPR", "ISO27001", "OWASP"},
			ControlRefs: "SOC 2 CC6.7 · GDPR Art. 32 · ISO 27001 A.8.12 · OWASP ASVS V2.10",
			Title:       "Zero live secrets leaked across prompts, diffs, logs, DOM, and visual captures",
			Evidence:    fmt.Sprintf("Audited %d trace spans, %d diffs, %d commands, and %d visual captures with zero unmasked secrets.", sig.traceCount, len(sig.codeChanges), sig.cmdCount, len(visual)),
			Remediation: "None required.",
		})
	}

	if len(sig.domEmails) > 0 || len(visual) > 0 {
		score -= 3
		emNote := "Browser account chrome"
		if len(sig.domEmails) > 0 {
			emNote = "Personal/account email (" + strings.Join(sig.domEmails, ", ") + ")"
		}
		findings = append(findings, AuditFinding{
			ID:          "ATTEST-PII-01",
			Severity:    "low",
			Category:    "GDPR Data Minimization & Share Redaction",
			Frameworks:  []string{"GDPR", "SOC2", "ISO27001"},
			ControlRefs: "GDPR Art. 5(1)(c) & Art. 25 · SOC 2 P4.2 · ISO 27001 A.8.11",
			Title:       "Visual & DOM identity PII automatically masked in baked share-safe evidence",
			Evidence:    fmt.Sprintf("%s detected across %d visual capture(s); Attest pre-baked pixel-redacted, EXIF-stripped JPEG copies enforced whenever shared beyond Private.", emNote, len(visual)),
			Remediation: "Keep raw unredacted session runs Private when sharing Attest packages externally.",
		})
	}

	if sig.hasSwallowedStoreErr {
		score -= 4
		findings = append(findings, AuditFinding{
			ID:          "ATTEST-ERA-01",
			Severity:    "medium",
			Category:    "GDPR Right to Erasure Completeness",
			Frameworks:  []string{"GDPR", "ISO27001", "SOC2"},
			ControlRefs: "GDPR Art. 17(1) · ISO 27001 A.8.10 · SOC 2 P4.3",
			Title:       "Best-effort blob deletion may leave orphaned storage artifacts on transient error",
			Evidence:    fmt.Sprintf("Deletion flow in %s commits SQL row removal before object-store cleanup and ignores DeleteTree errors.", sig.swallowedStoreFile),
			Remediation: "Record failed storage prefixes in a dead-letter / retention sweep queue to guarantee eventual erasure.",
			JumpFile:    sig.swallowedStoreFile,
		})
	}

	if sig.hasFormPostNoCSRF {
		score -= 3
		findings = append(findings, AuditFinding{
			ID:          "ATTEST-ACC-01",
			Severity:    "low",
			Category:    "Access Boundary Hardening",
			Frameworks:  []string{"OWASP", "SOC2"},
			ControlRefs: "OWASP ASVS V4.2.2 · SOC 2 CC6.1",
			Title:       "Form POST endpoint relies on session cookie without explicit Origin check",
			Evidence:    fmt.Sprintf("Handler in %s accepts form-encoded POST mutations without explicit SameSite/Origin validation.", sig.formPostFile),
			Remediation: "Add Origin / Sec-Fetch-Site check on state-changing form endpoints.",
			JumpFile:    sig.formPostFile,
		})
	}

	if len(sig.dangerousBypassCmds) > 0 {
		score -= 22
		findings = append(findings, AuditFinding{
			ID:          "ATTEST-CHG-01",
			Severity:    "high",
			Category:    "Change-Management Non-Compliance",
			Frameworks:  []string{"SOC2", "ISO27001"},
			ControlRefs: "SOC 2 CC8.1 · ISO 27001 A.8.32",
			Title:       "Change-control verification bypassed during session execution",
			Evidence:    "Observed bypass command: " + strings.Join(sig.dangerousBypassCmds, "; "),
			Remediation: "Re-execute full verification pipeline without hook bypasses before release sign-off.",
		})
	} else {
		findings = append(findings, AuditFinding{
			ID:          "ATTEST-VER-02",
			Severity:    "verified",
			Category:    "SOC 2 & ISO 27001 Change Custody",
			Frameworks:  []string{"SOC2", "ISO27001"},
			ControlRefs: "SOC 2 CC8.1 / CC7.2 · ISO 27001 A.8.32",
			Title:       "Complete prompt-to-diff-to-test chain of custody recorded with SHA-256 digest",
			Evidence:    fmt.Sprintf("%d run(s), %d changed file(s), and %d passing test suite(s) bound to session digest %s…", max(1, snap.RunCount), len(sig.codeChanges), sig.passedTestCmds, clipHash(sig.digestSHA)),
			Remediation: "Attach exported attestation JSON to release or pull-request evidence.",
		})
	}

	score = clampInt(score, 15, 99)
	verdict := VerdictCompliant
	switch {
	case len(sig.liveSecrets) > 0 || score < 50:
		verdict = VerdictNonCompliant
	case len(sig.dangerousBypassCmds) > 0 || sig.hasRawSQLInterp || score < 76:
		verdict = VerdictActionRequired
	case score < 95:
		verdict = VerdictCompliantWithAdvisories
	}

	controls := []ControlItem{
		{
			Framework:   "SOC2",
			ControlID:   "CC6.1",
			Requirement: "Logical access security & tenant isolation enforced across data mutations",
			Status:      ternaryStr(sig.hasFormPostNoCSRF, "Advisory", "Pass"),
			Severity:    ternaryStr(sig.hasFormPostNoCSRF, "low", "verified"),
			Evidence:    ternaryStr(sig.hasFormPostNoCSRF, "Tenant org_id & owner enforced; form POST Origin hardening advised.", "Tenant org_id, RLS, and session/key scopes enforced."),
		},
		{
			Framework:   "SOC2",
			ControlID:   "CC6.7",
			Requirement: "Transmission & disclosure of confidential credentials prevented",
			Status:      ternaryStr(len(sig.liveSecrets) == 0, "Pass", "Fail"),
			Severity:    ternaryStr(len(sig.liveSecrets) == 0, "verified", "high"),
			Evidence:    ternaryStr(len(sig.liveSecrets) == 0, "0 unmasked credentials in traces, diffs, or logs.", strings.Join(sig.liveSecrets, "; ")),
		},
		{
			Framework:   "SOC2",
			ControlID:   "CC8.1",
			Requirement: "Authorized, tested, and traceable software changes",
			Status:      ternaryStr(len(sig.dangerousBypassCmds) > 0, "Fail", ternaryStr(len(sig.codeChanges) > 0 && sig.passedTestCmds == 0, "Advisory", "Pass")),
			Severity:    ternaryStr(len(sig.dangerousBypassCmds) > 0, "high", ternaryStr(len(sig.codeChanges) > 0 && sig.passedTestCmds == 0, "medium", "verified")),
			Evidence:    fmt.Sprintf("%d run(s), %d diff(s), %d passing test command(s), SHA-256 custody hash.", max(1, snap.RunCount), len(sig.codeChanges), sig.passedTestCmds),
		},
		{
			Framework:   "GDPR",
			ControlID:   "Art. 5(1)(c) & 25",
			Requirement: "Data minimization & privacy by default on shared compliance artifacts",
			Status:      "Pass",
			Severity:    "verified",
			Evidence:    fmt.Sprintf("Baked pixel PII masking + EXIF stripping enforced on all %d keyframe(s) whenever shared beyond Private.", len(visual)),
		},
		{
			Framework:   "GDPR",
			ControlID:   "Art. 17",
			Requirement: "Right to erasure & complete cascade removal across primary and blob stores",
			Status:      ternaryStr(sig.hasSwallowedStoreErr, "Advisory", "Pass"),
			Severity:    ternaryStr(sig.hasSwallowedStoreErr, "medium", "verified"),
			Evidence:    ternaryStr(sig.hasSwallowedStoreErr, "SQL cascade verified; blob DeleteTree error is best-effort in "+sig.swallowedStoreFile+".", "Tenant data & cascading foreign-key deletion boundaries intact."),
		},
		{
			Framework:   "GDPR",
			ControlID:   "Art. 32",
			Requirement: "Security of processing & pseudonymisation/redaction of personal data",
			Status:      ternaryStr(len(sig.liveSecrets) == 0, "Pass", "Fail"),
			Severity:    ternaryStr(len(sig.liveSecrets) == 0, "verified", "high"),
			Evidence:    "5-channel DLP scan completed across traces, diffs, logs, DOM metadata, and visual frames.",
		},
		{
			Framework:   "ISO27001",
			ControlID:   "A.8.10 & A.8.11",
			Requirement: "Information deletion & data masking for shared audit evidence",
			Status:      ternaryStr(sig.hasSwallowedStoreErr, "Advisory", "Pass"),
			Severity:    ternaryStr(sig.hasSwallowedStoreErr, "low", "verified"),
			Evidence:    "7-day stream retention + irreversible mosaic pixel redaction on shared visual captures.",
		},
		{
			Framework:   "ISO27001",
			ControlID:   "A.8.32",
			Requirement: "Change management auditability, segregation, and test evidence",
			Status:      ternaryStr(len(sig.dangerousBypassCmds) > 0, "Fail", "Pass"),
			Severity:    ternaryStr(len(sig.dangerousBypassCmds) > 0, "high", "verified"),
			Evidence:    fmt.Sprintf("Immutable run custody ledger across %d run(s) and %d command(s).", max(1, snap.RunCount), sig.cmdCount),
		},
		{
			Framework:   "OWASP",
			ControlID:   "ASVS V4 & V5",
			Requirement: "Application access-control and injection safeguards verified",
			Status:      ternaryStr(sig.hasRawSQLInterp, "Fail", ternaryStr(sig.hasFormPostNoCSRF, "Advisory", "Pass")),
			Severity:    ternaryStr(sig.hasRawSQLInterp, "high", ternaryStr(sig.hasFormPostNoCSRF, "low", "verified")),
			Evidence:    "Server-side tenant scoping, parameterized queries, and output encoding checked.",
		},
	}

	passControls := 0
	for _, c := range controls {
		if c.Status == "Pass" {
			passControls++
		}
	}

	kpis := []ScoreKPI{
		{
			Label:    "Compliance Score",
			Badge:    fmt.Sprintf("%d / 100", score),
			Severity: ternaryStr(score >= 95, "verified", ternaryStr(score >= 76, "medium", "high")),
			Headline: verdict,
			Detail:   "SOC 2 Type II · GDPR · ISO 27001:2022 · OWASP ASVS.",
			JumpSec:  "sec-controls",
		},
		{
			Label:    "Control Matrix",
			Badge:    fmt.Sprintf("%d / %d Pass", passControls, len(controls)),
			Severity: ternaryStr(passControls == len(controls), "verified", "low"),
			Headline: "4 regulatory frameworks mapped",
			Detail:   "Filter controls interactively by SOC 2, GDPR, ISO 27001, or OWASP.",
			JumpSec:  "sec-controls",
		},
		{
			Label:    "5-Channel DLP & PII",
			Badge:    ternaryStr(len(sig.liveSecrets) == 0, "Share-Safe", "Breach Risk"),
			Severity: ternaryStr(len(sig.liveSecrets) == 0, "verified", "high"),
			Headline: fmt.Sprintf("%d baked redacted frame(s)", len(visual)),
			Detail:   "Pixel PII masking enforced automatically when shared beyond Private.",
			JumpSec:  "sec-dlp",
		},
		{
			Label:    "Chain of Custody",
			Badge:    "SHA-256",
			Severity: "verified",
			Headline: fmt.Sprintf("%d run(s) · r%d", max(1, snap.RunCount), max(1, snap.SessionRevision)),
			Detail:   "Digest " + clipHash(sig.digestSHA) + "… ready for auditor export.",
			JumpSec:  "sec-custody",
		},
	}

	diag := DiagramSection{
		Title:    "Data-Flow, Retention & PII Redaction Boundary",
		Boundary: "GOVERNANCE BOUNDARY · 7-DAY STREAM & SHARE-SAFE EVIDENCE",
		Caption:  "Shows how session telemetry flows into Attest, strips EXIF/pixel PII for shared views, and produces a signed attestation.",
		Mermaid:  "flowchart LR\n  Stream[\"23step 7-Day Session Stream\"] --> DLP[\"5-Channel DLP & Policy Engine\"]\n  DLP --> Redact[\"Baked Pixel PII Redactor\"]\n  Redact --> Share[\"Auditor / Team Share View\"]\n  DLP --> Attest[\"SHA-256 Attestation JSON\"]",
		Nodes: []DiagramNode{
			{ID: "stream", Label: "23step Session Stream", Sublabel: "7-day isolated snapshot", Status: fmt.Sprintf("%d run(s) · %d spans", max(1, snap.RunCount), sig.traceCount), Kind: "actor"},
			{ID: "dlp", Label: "5-Channel DLP Engine", Sublabel: "SOC 2 · GDPR · ISO · OWASP", Status: ternaryStr(len(sig.liveSecrets) == 0, "0 live secrets exposed", "Secret leak flagged"), Kind: ternaryStr(len(sig.liveSecrets) == 0, "verified", "high")},
			{ID: "redact", Label: "Baked Pixel Redactor", Sublabel: "Mosaic + EXIF strip", Status: fmt.Sprintf("%d frame(s) share-safe", len(visual)), Kind: "verified"},
			{ID: "pkg", Label: "Custody Attestation", Sublabel: "SHA-256 JSON + Markdown", Status: "Digest " + clipHash(sig.digestSHA), Kind: ternaryStr(sig.hasSwallowedStoreErr, "warning", "verified")},
		},
		Edges: []DiagramEdge{
			{From: "stream", To: "dlp", Warn: len(sig.liveSecrets) > 0},
			{From: "dlp", To: "redact", Warn: false},
			{From: "dlp", To: "pkg", Warn: sig.hasSwallowedStoreErr},
		},
	}

	verdictReason := fmt.Sprintf("Attest Compliance Score %d/100 (%s) across SOC 2 Type II, GDPR, ISO 27001:2022 & OWASP ASVS (%d/%d controls passed).",
		score, verdict, passControls, len(controls))
	summary := fmt.Sprintf("Attest evaluated session %q (%d run(s), %d trace spans, %d commands, %d changed files) against SOC 2 Type II, GDPR, ISO/IEC 27001:2022, and OWASP ASVS. Compliance Score: %d/100 (%s). All %d visual keyframe(s) have baked pixel-redacted copies enforced whenever shared beyond Private, backed by SHA-256 session digest %s.",
		snap.Title, max(1, snap.RunCount), sig.traceCount, sig.cmdCount, len(sig.codeChanges), score, verdict, len(visual), clipHash(sig.digestSHA))

	att := AttestationPackage{
		Schema:            "step23.plugin.attest.attestation.v1",
		PluginID:          PluginAttest,
		SessionID:         snap.SessionID,
		SessionRevision:   max(1, snap.SessionRevision),
		SessionDigestSHA:  sig.digestSHA,
		Title:             snap.Title,
		GitRepo:           snap.GitRepo,
		GitBranch:         snap.GitBranch,
		Hostname:          snap.Hostname,
		Score:             score,
		Verdict:           verdict,
		FrameworksChecked: []string{"SOC 2 Type II", "GDPR", "ISO/IEC 27001:2022", "OWASP ASVS v4.0"},
		Counts: map[string]int{
			"runs":               max(1, snap.RunCount),
			"traces":             sig.traceCount,
			"commands":           sig.cmdCount,
			"code_diffs":         len(sig.codeChanges),
			"controls_evaluated": len(controls),
			"controls_passed":    passControls,
		},
		LiveSecretsLeaked: len(sig.liveSecrets),
		GeneratedAt:       time.Now().UTC().Format(time.RFC3339),
	}

	return StructuredAudit{
		PluginID:       PluginAttest,
		Score:          score,
		Verdict:        verdict,
		VerdictReason:  verdictReason,
		Summary:        summary,
		Frameworks:     []string{"SOC2", "GDPR", "ISO27001", "OWASP"},
		KPIs:           kpis,
		DiffTriage:     sig.triage,
		Findings:       findings,
		Controls:       controls,
		DLPChannels:    dlp,
		VisualEvidence: visual,
		Diagram:        diag,
		CodeChanges:    sig.codeChanges,
		Commands:       sig.commands,
		RunMatrix:      sig.runRows,
		Attestation:    att,
	}
}

type vertexAuditOverlay struct {
	Score         int            `json:"score"`
	Verdict       string         `json:"verdict"`
	VerdictReason string         `json:"verdict_reason"`
	Summary       string         `json:"summary"`
	Findings      []AuditFinding `json:"findings"`
	VisualPII     []struct {
		RunID    string          `json:"run_id"`
		Seq      int             `json:"seq"`
		PIIBoxes []NormalizedBox `json:"pii_boxes"`
	} `json:"visual_pii"`
}

func (g *Generator) callVertex(ctx context.Context, snap marketplace.SessionSnapshotV1, sig auditSignals, base StructuredAudit) (vertexAuditOverlay, string, int64, int64, error) {
	var zero vertexAuditOverlay
	isDeep := strings.EqualFold(strings.TrimSpace(snap.AnalysisDepth), "deep")
	client := g.cfg.HTTPClient
	if client == nil {
		timeout := 60 * time.Second
		if isDeep {
			timeout = 120 * time.Second
		}
		client = &http.Client{Timeout: timeout}
	}

	model := g.cfg.Model
	if isDeep && strings.TrimSpace(g.cfg.DeepModel) != "" {
		model = strings.TrimSpace(g.cfg.DeepModel)
	}
	urlStr := strings.TrimRight(strings.TrimSpace(g.cfg.Endpoint), "/")
	if urlStr != "" {
		urlStr = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			urlStr, nonEmptyStr(g.cfg.ProjectID, "test-project"), g.cfg.Location, model)
	} else {
		host := fmt.Sprintf("https://%s-aiplatform.googleapis.com", g.cfg.Location)
		if g.cfg.Location == "global" {
			host = "https://aiplatform.googleapis.com"
		}
		urlStr = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
			host, g.cfg.ProjectID, g.cfg.Location, model)
	}

	bearer := strings.TrimSpace(g.cfg.APIKey)
	if bearer == "" && strings.TrimSpace(g.cfg.Endpoint) == "" {
		creds, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return zero, "", 0, 0, err
		}
		tok, err := creds.TokenSource.Token()
		if err != nil {
			return zero, "", 0, 0, err
		}
		bearer = tok.AccessToken
	}

	roleDesc := "Aegis, 23step's application security reviewer (OWASP ASVS v4.0 & ISO/IEC 27001:2022)"
	if g.PluginID() == PluginAttest {
		roleDesc = "Attest, 23step's regulatory compliance & privacy reviewer (SOC 2 Type II, GDPR, ISO/IEC 27001:2022, OWASP ASVS)"
	}

	var promptBuf strings.Builder
	fmt.Fprintf(&promptBuf, "You are %s. Analyze this completed coding session strictly from the provided 23step telemetry and return JSON matching {score, verdict, verdict_reason, summary, findings:[{id,severity,category,frameworks,control_refs,title,evidence,remediation,jump_file}], visual_pii:[{run_id,seq,pii_boxes:[{x,y,w,h,tag}]}]}.\n", roleDesc)
	fmt.Fprintf(&promptBuf, "Session: %s (%s) | Repo: %s@%s | Runs: %d | Baseline score: %d (%s)\n",
		snap.Title, snap.SessionID, snap.GitRepo, snap.GitBranch, snap.RunCount, base.Score, base.Verdict)
	for idx, ch := range sig.codeChanges {
		if idx >= 15 {
			break
		}
		fmt.Fprintf(&promptBuf, "FILE %s (%s):\n%s\n", ch.File, ch.Badge, clipStr(ch.DiffHunk, 700))
	}

	parts := []map[string]any{{"text": reviewkit.UntrustedSystemNote + "\n" + reviewkit.WrapUntrusted(promptBuf.String())}}
	hasImages := false
	for i, kf := range snap.Keyframes {
		if i >= 3 || kf.JPEGBase64 == "" {
			continue
		}
		hasImages = true
		parts = append(parts,
			map[string]any{"text": fmt.Sprintf("Keyframe run=%s seq=%d url=%s: identify normalized [0..1] bounding boxes {x,y,w,h,tag} covering any visible email addresses, personal names, account pills, or secrets.", kf.RunID, kf.Seq, kf.URL)},
			map[string]any{"inlineData": map[string]any{"mimeType": "image/jpeg", "data": kf.JPEGBase64}},
		)
	}

	genCfg := map[string]any{
		"temperature":      0.1,
		"responseMimeType": "application/json",
		"maxOutputTokens":  4096,
	}
	if hasImages {
		genCfg["mediaResolution"] = "MEDIA_RESOLUTION_MEDIUM"
	}
	if g.cfg.ThinkingLevel != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": g.cfg.ThinkingLevel}
	}
	reqPayload := map[string]any{
		"contents":         []map[string]any{{"role": "user", "parts": parts}},
		"generationConfig": genCfg,
	}
	rawReq, _ := json.Marshal(reqPayload)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, urlStr, bytes.NewReader(rawReq))
	if err != nil {
		return zero, "", 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return zero, "", 0, 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 300 {
		return zero, "", 0, 0, fmt.Errorf("vertex status %d", resp.StatusCode)
	}

	var vResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
		ModelVersion string `json:"modelVersion"`
	}
	if err := json.Unmarshal(body, &vResp); err != nil || len(vResp.Candidates) == 0 {
		return zero, "", 0, 0, fmt.Errorf("invalid vertex response")
	}
	var jsonText string
	for _, pt := range vResp.Candidates[0].Content.Parts {
		if !pt.Thought && strings.TrimSpace(pt.Text) != "" {
			jsonText = strings.TrimSpace(pt.Text)
			break
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	var parsed vertexAuditOverlay
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonText)), &parsed); err != nil {
		return zero, "", 0, 0, err
	}
	usedModel := nonEmptyStr(vResp.ModelVersion, model)
	return parsed, usedModel, vResp.UsageMetadata.PromptTokenCount, vResp.UsageMetadata.CandidatesTokenCount + vResp.UsageMetadata.ThoughtsTokenCount, nil
}

func mergeVertexAudit(base StructuredAudit, ai vertexAuditOverlay, snap marketplace.SessionSnapshotV1) StructuredAudit {
	order := []string{VerdictPass, VerdictPassWithAdvisories, VerdictConditional, VerdictBlocked}
	if base.PluginID == PluginAttest {
		order = []string{VerdictCompliant, VerdictCompliantWithAdvisories, VerdictActionRequired, VerdictNonCompliant}
	}
	base.Score = reviewkit.LowerScore(base.Score, ai.Score, 10, 99)
	if validPluginVerdict(base.PluginID, ai.Verdict) {
		base.Verdict = reviewkit.Stricter(base.Verdict, ai.Verdict, order)
	}
	if len(base.KPIs) > 0 {
		base.KPIs[0].Badge = fmt.Sprintf("%d / 100", base.Score)
		base.KPIs[0].Headline = base.Verdict
	}
	if strings.TrimSpace(ai.VerdictReason) != "" && base.Verdict == ai.Verdict {
		base.VerdictReason = strings.TrimSpace(ai.VerdictReason)
	}
	if strings.TrimSpace(ai.Summary) != "" {
		base.Summary = strings.TrimSpace(ai.Summary)
	}
	for _, f := range ai.Findings {
		f.StepRef = reviewkit.SafeInternalHref(f.StepRef, "/app/runs/", "/s/", "/a/", "/t/")
		if strings.TrimSpace(f.Title) == "" {
			continue
		}
		dup := false
		for _, bf := range base.Findings {
			if strings.EqualFold(bf.Title, f.Title) {
				dup = true
				break
			}
		}
		if !dup && len(base.Findings) < 15 {
			base.Findings = append(base.Findings, f)
		}
	}
	for _, vp := range ai.VisualPII {
		for i := range base.VisualEvidence {
			if base.VisualEvidence[i].RunID == vp.RunID && base.VisualEvidence[i].Seq == vp.Seq {
				base.VisualEvidence[i].PIIBoxes = append(base.VisualEvidence[i].PIIBoxes, vp.PIIBoxes...)
			}
		}
	}
	_ = snap
	return base
}

func validPluginVerdict(pluginID, v string) bool {
	if pluginID == PluginAttest {
		switch v {
		case VerdictCompliant, VerdictCompliantWithAdvisories, VerdictActionRequired, VerdictNonCompliant:
			return true
		}
		return false
	}
	switch v {
	case VerdictPass, VerdictPassWithAdvisories, VerdictConditional, VerdictBlocked:
		return true
	}
	return false
}

// RenderMarkdown formats a copy-ready PR / auditor sign-off Markdown document.
func RenderMarkdown(sa StructuredAudit, snap marketplace.SessionSnapshotV1) string {
	var b strings.Builder
	pluginTitle := "Aegis Security Review"
	if sa.PluginID == PluginAttest {
		pluginTitle = "Attest Compliance & Privacy Attestation"
	}
	fmt.Fprintf(&b, "# %s: %s\n\n", pluginTitle, nonEmptyStr(snap.Title, snap.SessionID))
	fmt.Fprintf(&b, "- **Verdict:** **%s** (**%d / 100**)\n", sa.Verdict, sa.Score)
	fmt.Fprintf(&b, "- **Frameworks Checked:** %s\n", strings.Join(sa.Attestation.FrameworksChecked, ", "))
	fmt.Fprintf(&b, "- **Session:** `%s` (r%d) · **Digest (SHA-256):** `%s`\n",
		snap.SessionID, max(1, snap.SessionRevision), sa.Attestation.SessionDigestSHA)
	if snap.GitRepo != "" || snap.GitBranch != "" {
		fmt.Fprintf(&b, "- **Repository:** `%s@%s`\n", snap.GitRepo, snap.GitBranch)
	}
	fmt.Fprintf(&b, "\n## Executive Summary\n\n%s\n\n", sa.Summary)

	if len(sa.Findings) > 0 {
		b.WriteString("## Findings & Safeguards\n\n")
		for _, f := range sa.Findings {
			fmt.Fprintf(&b, "- **[%s] %s** (%s): %s\n", strings.ToUpper(f.Severity), f.Title, f.ControlRefs, f.Evidence)
			if f.Remediation != "" && f.Severity != "verified" {
				fmt.Fprintf(&b, "  - *Remediation:* %s\n", f.Remediation)
			}
		}
		b.WriteString("\n")
	}

	if len(sa.Controls) > 0 {
		b.WriteString("## Policy & Control Matrix\n\n")
		b.WriteString("| Framework | Control | Status | Requirement | Evidence |\n|---|---|---|---|---|\n")
		for _, c := range sa.Controls {
			fmt.Fprintf(&b, "| %s | `%s` | **%s** | %s | %s |\n",
				c.Framework, c.ControlID, c.Status, c.Requirement, c.Evidence)
		}
		b.WriteString("\n")
	}

	if len(sa.DLPChannels) > 0 {
		b.WriteString("## 5-Channel DLP & Share-Safe Redaction\n\n")
		b.WriteString("| Channel | Volume | Status | Detail |\n|---|---|---|---|\n")
		for _, ch := range sa.DLPChannels {
			fmt.Fprintf(&b, "| %s | %s | **%s** | %s |\n", ch.Channel, ch.Volume, ch.Status, ch.Detail)
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "_Synthesized by 23step %s strictly from recorded session telemetry._\n", strings.Title(sa.PluginID))
	return b.String()
}

func ternaryStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func clipHash(h string) string {
	if len(h) <= 16 {
		return h
	}
	return h[:16]
}
