package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/tenant"
)

// codeStampWaitJS polls a JS boolean expression on an open CDP session until it
// returns "true", gracefully tolerating brief navigation/context transitions.
func codeStampWaitJS(t *testing.T, cdp *cdpSession, timeout time.Duration, expr string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		raw := cdp.call("Runtime.evaluate", map[string]any{
			"expression":    expr,
			"returnByValue": true,
			"awaitPromise":  true,
		})
		var res struct {
			Result struct {
				Value json.RawMessage `json:"value"`
			} `json:"result"`
			ExceptionDetails json.RawMessage `json:"exceptionDetails"`
		}
		if json.Unmarshal(raw, &res) == nil && (len(res.ExceptionDetails) == 0 || string(res.ExceptionDetails) == "null") {
			var b bool
			if json.Unmarshal(res.Result.Value, &b) == nil && b {
				return
			}
			last = string(res.Result.Value)
		} else {
			last = string(raw)
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for JS condition %s (last=%s)", expr, last)
}

func codeStampSetSession(t *testing.T, cdp *cdpSession, baseURL, email string) {
	t.Helper()
	cdp.call("Network.clearBrowserCookies", map[string]any{})
	if email != "" {
		cdp.call("Network.setCookie", map[string]any{
			"name":  sessionCookie,
			"value": stepCookie(email).Value,
			"url":   baseURL,
		})
	}
}

func codeStampSetViewport(t *testing.T, cdp *cdpSession, width, height int) {
	t.Helper()
	cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             width,
		"height":            height,
		"deviceScaleFactor": 1,
		"mobile":            width < 640,
		"screenWidth":       width,
		"screenHeight":      height,
	})
}

func codeStampAssertNoOverflow(t *testing.T, cdp *cdpSession, label string, width int) {
	t.Helper()
	raw := cdp.eval(`(function(){
		var sw = document.documentElement.scrollWidth;
		var bw = document.body ? document.body.scrollWidth : 0;
		var iw = window.innerWidth;
		return JSON.stringify({sw: sw, bw: bw, iw: iw, overflow: Math.max(sw, bw, iw) - ` + strconv.Itoa(width) + `});
	})()`)
	var rep struct {
		SW       int `json:"sw"`
		BW       int `json:"bw"`
		IW       int `json:"iw"`
		Overflow int `json:"overflow"`
	}
	if err := json.Unmarshal([]byte(raw), &rep); err != nil {
		t.Fatalf("%s: unmarshal overflow check %q: %v", label, raw, err)
	}
	if rep.Overflow > 1 {
		t.Fatalf("%s (%dpx): horizontal overflow of %dpx (scrollW=%d bodyW=%d innerW=%d)", label, width, rep.Overflow, rep.SW, rep.BW, rep.IW)
	}
}

func fetchCodeStampSVG(t *testing.T, url, ifNoneMatch string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(raw)
}

func codeStampSessionJSONReq(t *testing.T, method, targetURL, body, email string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, targetURL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(sum[:], email, time.Now().Add(time.Hour))})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestSelfHostCodeStampPRHookToLiveSVGAndStepViewE2E exercises the complete
// real-server + real-hook + real-git PR creation pipeline with CodeStamp in
// BOTH pure AGPL-3.0 OSS (SQLite) and Cloud/EE builds:
//   - Enables CodeStamp + LastLook on the server.
//   - Runs the real `step23_otel.py` hook to start a session, verifies a single
//     `[23step CodeStamp]` instruction (no duplicate blocks) with commit trailer
//     and single `/s/<id>/codestamp.svg` PR footer.
//   - Creates a real git commit carrying the `23step: <step_url>` trailer.
//   - Exercises `gh pr create --fill` (bare commit trailer in body upgraded to
//     the live CodeStamp SVG card), agent-included CodeStamp (0 redundant edits),
//     idempotent replay, and GitLab `glab mr create`.
//   - Fetches the EXACT extracted `/s/<id>/codestamp.svg` unauthenticated through
//     Analyzing -> Ready with `ETag`/`304`, `sandbox` CSP, zero email leak, and
//     verifies the linked `/s/<id>` step page renders `#step-plugin-bar`.
func TestSelfHostCodeStampPRHookToLiveSVGAndStepViewE2E(t *testing.T) {
	hookPath, err := filepath.Abs(filepath.Join("..", "..", "..", ".agents", "hooks", "step23_otel.py"))
	if err != nil {
		t.Fatalf("resolve hookPath: %v", err)
	}
	if _, err := os.Stat(hookPath); err != nil {
		t.Skipf("hook script not found at %s", hookPath)
	}

	ctx := context.Background()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		Environment:          "dev",
		SessionCompleteQuiet: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatalf("PrincipalForEmail: %v", err)
	}
	rawKey, _, err := srv.accounts.CreateKey(ctx, tenant.Principal{
		OrgID:   ownerP.OrgID,
		Email:   testOwner,
		Session: true,
		Scopes:  map[string]bool{tenant.ScopeRead: true, tenant.ScopeWrite: true},
	}, "codestamp-pr-hook-e2e", []string{tenant.ScopeRead, tenant.ScopeWrite})
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	if srv.codeStampRequiresPaidPlan() {
		if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "pro", "active", "cus_pr_hook_pro", "sub_pr_hook_pro"); err != nil {
			t.Fatalf("SetPlan pro: %v", err)
		}
	}
	// Enable CodeStamp via the real Marketplace subscribe endpoint + LastLook.
	subResp := codeStampSessionJSONReq(t, http.MethodPost, ts.URL+"/app/marketplace/plugins/codestamp/subscribe", "", testOwner)
	subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subscribe codestamp status=%d", subResp.StatusCode)
	}
	if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
		OrgID:               ownerP.OrgID,
		PluginID:            tenant.PluginLastLook,
		Status:              "active",
		Enabled:             true,
		EnabledSet:          true,
		TriggerMode:         tenant.TriggerModeSmartAuto,
		IncludedMonthlyDocs: 150,
	}); err != nil {
		t.Fatalf("enable lastlook: %v", err)
	}

	tmpDir := t.TempDir()
	homeDir := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(tmpDir, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = repoDir
		c.Env = append(os.Environ(),
			"HOME="+homeDir,
			"GIT_AUTHOR_NAME=CodeStamp E2E",
			"GIT_AUTHOR_EMAIL="+testOwner,
			"GIT_COMMITTER_NAME=CodeStamp E2E",
			"GIT_COMMITTER_EMAIL="+testOwner,
		)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	runGit("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# CodeStamp PR E2E\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "initial commit")
	runGit("checkout", "-q", "-b", "feat/codestamp-pr-e2e")

	prBodyFile := filepath.Join(tmpDir, "pr_body.md")
	editCountFile := filepath.Join(tmpDir, "edit_count.txt")
	if err := os.WriteFile(editCountFile, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	mockGH := filepath.Join(tmpDir, "gh")
	ghScript := `#!/usr/bin/env python3
import os, sys
body_file = os.environ["MOCK_PR_BODY_FILE"]
cnt_file = os.environ["MOCK_EDIT_COUNT_FILE"]
args = sys.argv[1:]
if len(args) >= 2 and args[0] == "pr" and args[1] == "view":
    with open(body_file, "r", encoding="utf-8") as f:
        sys.stdout.write(f.read())
    sys.exit(0)
if len(args) >= 2 and args[0] == "pr" and args[1] == "edit":
    with open(body_file, "w", encoding="utf-8") as f:
        f.write(sys.stdin.read())
    with open(cnt_file, "r", encoding="utf-8") as f:
        c = int((f.read() or "0").strip())
    with open(cnt_file, "w", encoding="utf-8") as f:
        f.write(str(c + 1))
    sys.exit(0)
sys.exit(1)
`
	if err := os.WriteFile(mockGH, []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}

	mrDescFile := filepath.Join(tmpDir, "mr_desc.md")
	if err := os.WriteFile(mrDescFile, []byte("## GitLab MR\nRefactor session auth.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mockGLab := filepath.Join(tmpDir, "glab")
	glabScript := `#!/usr/bin/env python3
import json, os, sys
desc_file = os.environ["MOCK_MR_DESC_FILE"]
args = sys.argv[1:]
if len(args) >= 3 and args[0] == "mr" and args[1] == "view":
    with open(desc_file, "r", encoding="utf-8") as f:
        sys.stdout.write(json.dumps({"iid": int(args[2]), "description": f.read()}))
    sys.exit(0)
if len(args) >= 3 and args[0] == "mr" and args[1] == "update":
    idx = args.index("--description")
    with open(desc_file, "w", encoding="utf-8") as f:
        f.write(args[idx + 1])
    sys.exit(0)
sys.exit(1)
`
	if err := os.WriteFile(mockGLab, []byte(glabScript), 0o755); err != nil {
		t.Fatal(err)
	}

	stateRoot := filepath.Join(tmpDir, "state")
	convID := "conv-codestamp-pr-real-server-1"
	runHook := func(payload string, extraArgs ...string) string {
		t.Helper()
		args := append([]string{"-B", hookPath, "--step-link"}, extraArgs...)
		cmd := exec.Command("python3", args...)
		cmd.Dir = repoDir
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = append(os.Environ(),
			"HOME="+homeDir,
			"TMPDIR="+homeDir,
			"PYTHONDONTWRITEBYTECODE=1",
			"STEP23_API="+ts.URL,
			"STEP23_OTEL_ENDPOINT="+ts.URL,
			"STEP23_OTEL_KEY="+rawKey,
			"STEP23_STATE_ROOT="+stateRoot,
			"STEP23_NO_DAEMON=1",
			"STEP23_DISABLE_DAEMON=1",
			"STEP23_NO_WATCHER=1",
			"STEP23_SYNC_EXPORT=1",
			"STEP23_FEEDBACK_SEQ_FRESH_SEC=0",
			"STEP23_GH_BIN="+mockGH,
			"STEP23_GLAB_BIN="+mockGLab,
			"MOCK_PR_BODY_FILE="+prBodyFile,
			"MOCK_EDIT_COUNT_FILE="+editCountFile,
			"MOCK_MR_DESC_FILE="+mrDescFile,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hook failed: %v\n%s", err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	// 1. PreInvocation with PR intent -> injects [23step CodeStamp] ONCE (no duplicate CR Badges!).
	preOut := runHook(`{"hookEventName":"PreInvocation","conversationId":"` + convID + `","invocationNum":1,"lastUserInput":"<USER_REQUEST>\nImplement cookie fix, commit, and open a PR\n</USER_REQUEST>"}`)
	if !strings.Contains(preOut, "[23step CodeStamp]") || strings.Contains(preOut, "[23step CR Badges]") {
		t.Fatalf("expected single [23step CodeStamp] instruction without legacy duplicate:\n%s", preOut)
	}
	reStamp := regexp.MustCompile(`\[!\[23step CodeStamp\]\(([^)]+/s/([A-Za-z0-9_-]+)/codestamp\.svg)\)\]\(([^)]+/s/[A-Za-z0-9_-]+)\)`)
	preMatches := reStamp.FindStringSubmatch(preOut)
	if len(preMatches) != 4 {
		t.Fatalf("expected single CodeStamp markdown instruction in PreInvocation output:\n%s", preOut)
	}
	instructedStepURL := preMatches[3]

	// 2. Make a real git commit carrying the `23step: <step_url>` trailer, then simulate `gh pr create --fill`
	//    copying that commit message (bare trailer only, no SVG card yet) into the PR description.
	if err := os.WriteFile(filepath.Join(repoDir, "auth.go"), []byte("package auth\n// hardened\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "auth.go")
	commitMsg := "feat: harden session cookie rotation\n\nAdds strict rotation checks.\n\n23step: " + instructedStepURL
	runGit("commit", "-q", "-m", commitMsg)
	loggedCommit := runGit("log", "-1", "--pretty=%B")
	if !strings.Contains(loggedCommit, "23step: "+instructedStepURL) {
		t.Fatalf("expected git commit trailer %q, got:\n%s", instructedStepURL, loggedCommit)
	}

	// Seed PR #401 body from `git log -1 --pretty=%B` (exactly what `gh pr create --fill` writes).
	if err := os.WriteFile(prBodyFile, []byte(loggedCommit), 0o600); err != nil {
		t.Fatal(err)
	}
	postFill := `{"hookEventName":"PostToolUse","conversationId":"` + convID + `","stepIdx":4,"toolCall":{"id":"tc-fill","name":"run_command","args":{"CommandLine":"gh pr create --fill"}},"toolResponse":"https://github.com/23Step/23step/pull/401\n"}`
	runHook(postFill)

	prBytes, err := os.ReadFile(prBodyFile)
	if err != nil {
		t.Fatal(err)
	}
	prBody := string(prBytes)
	prMatches := reStamp.FindAllStringSubmatch(prBody, -1)
	if len(prMatches) != 1 {
		t.Fatalf("expected PostToolUse to stamp exactly 1 CodeStamp card onto `gh pr create --fill` body, got %d:\n%s", len(prMatches), prBody)
	}
	for _, legacy := range []string{"/badge.svg", "/preview.svg", "/badge/replay.svg", "23step replay"} {
		if strings.Contains(prBody, legacy) {
			t.Fatalf("auto-stamped PR body must not contain legacy %q:\n%s", legacy, prBody)
		}
	}
	if cnt, _ := os.ReadFile(editCountFile); strings.TrimSpace(string(cnt)) != "1" {
		t.Fatalf("expected 1 gh pr edit call after --fill, got %q", string(cnt))
	}

	// Replay same PostToolUse -> strictly idempotent (still 1 edit).
	runHook(postFill)
	if cnt, _ := os.ReadFile(editCountFile); strings.TrimSpace(string(cnt)) != "1" {
		t.Fatalf("expected idempotent PostToolUse replay (still 1 edit), got %q", string(cnt))
	}

	// 3. Agent already included CodeStamp card in PR #402 -> ZERO redundant `gh pr edit` calls!
	postAlready := `{"hookEventName":"PostToolUse","conversationId":"` + convID + `","stepIdx":5,"toolCall":{"id":"tc-already","name":"run_command","args":{"CommandLine":"gh pr create --title already --body stamped"}},"toolResponse":"https://github.com/23Step/23step/pull/402\n"}`
	runHook(postAlready)
	if cnt, _ := os.ReadFile(editCountFile); strings.TrimSpace(string(cnt)) != "1" {
		t.Fatalf("expected 0 edits when PR already carries CodeStamp card, got edit_count=%q", string(cnt))
	}

	// 4. GitLab `glab mr create` -> stamps the exact same single CodeStamp SVG via `glab mr update`!
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + convID + `","stepIdx":6,"toolCall":{"id":"tc-glab","name":"run_command","args":{"CommandLine":"glab mr create --title 'Fix auth' --description 'GitLab MR'"}},"toolResponse":"https://gitlab.example.com/platform/auth/-/merge_requests/88\n"}`)
	mrBytes, _ := os.ReadFile(mrDescFile)
	if mrMatches := reStamp.FindAllStringSubmatch(string(mrBytes), -1); len(mrMatches) != 1 {
		t.Fatalf("expected 1 CodeStamp card in GitLab MR description, got %d:\n%s", len(mrMatches), string(mrBytes))
	}

	svgURL := prMatches[0][1]
	shareID := prMatches[0][2]
	stepURL := prMatches[0][3]

	// 5. Fetch the EXACT stamped SVG URL unauthenticated -> Analyzing compact card + sandbox CSP + ETag/304!
	pResp, pSVG := fetchCodeStampSVG(t, svgURL, "")
	if pResp.StatusCode != http.StatusOK || !strings.Contains(pResp.Header.Get("Content-Type"), "image/svg+xml") || !strings.Contains(pResp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("unexpected pending codestamp.svg headers: status=%d ct=%q csp=%q", pResp.StatusCode, pResp.Header.Get("Content-Type"), pResp.Header.Get("Content-Security-Policy"))
	}
	if !strings.Contains(pSVG, "23step CodeStamp") || !strings.Contains(pSVG, "Analyzing LastLook") {
		t.Fatalf("expected Analyzing LastLook pending CodeStamp SVG, got:\n%s", pSVG)
	}
	if p304, _ := fetchCodeStampSVG(t, svgURL, pResp.Header.Get("ETag")); p304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified on matching ETag, got %d", p304.StatusCode)
	}

	// 6. Persist a ready LastLook report on the hook-created session -> re-fetch the EXACT SAME SVG URL!
	sh, err := srv.shareByID(ctx, shareID)
	if err != nil {
		t.Fatalf("shareByID(%s): %v", shareID, err)
	}
	rm, err := srv.accounts.GetRun(ctx, tenant.Principal{OrgID: ownerP.OrgID, Scopes: map[string]bool{tenant.ScopeRead: true}}, sh.RunID)
	if err != nil {
		t.Fatalf("GetRun(%s): %v", sh.RunID, err)
	}
	baseSID := effectiveLastLookSessionID(rm.SessionID, rm.ID)
	llSec, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:   95,
		Verdict: lastlook.VerdictSafeToMerge,
		DiffTriage: []lastlook.DiffTriageItem{
			{Tier: lastlook.TierMustRead, File: "auth.go"},
		},
		WhatLastLookCaught: []lastlook.FindingItem{
			{Severity: "verified", Title: "Cookie rotation verified"},
		},
	})
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID: ownerP.OrgID, SessionID: baseSID, Status: tenant.LastLookStatusReady,
		Title: "Harden session cookie rotation", OwnerEmail: testOwner,
		Verdict: lastlook.VerdictSafeToMerge, SectionsJSON: string(llSec),
	}); err != nil {
		t.Fatalf("UpsertLastLookDocument: %v", err)
	}

	rResp, rSVG := fetchCodeStampSVG(t, svgURL, "")
	if rResp.StatusCode != http.StatusOK || rResp.Header.Get("ETag") == pResp.Header.Get("ETag") {
		t.Fatalf("expected ready codestamp.svg with fresh ETag, status=%d", rResp.StatusCode)
	}
	for _, want := range []string{"95/100 · Safe to merge", "LastLook · 95/100 · Safe to merge", "Cookie rotation verified"} {
		if !strings.Contains(rSVG, want) {
			t.Fatalf("ready codestamp.svg missing %q:\n%s", want, rSVG)
		}
	}
	if strings.Contains(rSVG, testOwner) {
		t.Fatalf("ready codestamp.svg leaked owner email %q", testOwner)
	}

	// 7. Fetch the EXACT step URL linked by the PR CodeStamp -> 200 OK with #step-plugin-bar!
	stepResp := sessionReq(t, http.MethodGet, stepURL, "", testOwner)
	stepHTML := readBody(t, stepResp)
	if stepResp.StatusCode != http.StatusOK || !strings.Contains(stepHTML, `id="step-plugin-bar"`) || !strings.Contains(stepHTML, `id="step-plugins-bootstrap"`) {
		t.Fatalf("expected 200 step page with #step-plugin-bar at %s, got status=%d", stepURL, stepResp.StatusCode)
	}
}

// TestCodeStampPRCardToStepViewerAndPluginBarChromeE2E verifies the complete
// CodeStamp browser journey in BOTH OSS (default) and Cloud/EE (-tags ee) builds:
//   - Live single-SVG CodeStamp (`GET /s/{id}/codestamp.svg`) embedded in a
//     GitHub-style PR page transitions cleanly from Recording -> Replay Ready ->
//     Rich LastLook summary card with valid SVG geometry, XML safety, sandbox CSP,
//     ETag/304 revalidation, and zero private-sibling or PII leakage.
//   - Clicking the PR CodeStamp navigates directly to `/s/{id}`, where:
//     * signed-in external reviewers (separate org, 0 subscriptions) see public
//       reports, run their own private LastLook copy with their own credits right
//       from the step view, open the rendered report without leaking private
//       sibling runs, and deep-link via `?open_plugins=1&plugin=lastlook`.
//     * anonymous visitors clicking the CodeStamp SVG see the Sign-in CTA.
//   - Desktop (1380px) and mobile (390px) viewports maintain zero overflow.
func TestCodeStampPRCardToStepViewerAndPluginBarChromeE2E(t *testing.T) {
	t.Parallel()
	requireChrome(t)

	ctx := context.Background()
	srv, err := New(Config{
		Token:                testToken,
		MediaKey:             testMediaKey,
		Storage:              "local",
		LocalDir:             t.TempDir(),
		OwnerEmail:           testOwner,
		Team:                 testMember,
		SessionCompleteQuiet: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	// Mount the real 23step handler alongside a simulated GitHub PR page so
	// Chrome renders `<a href="/s/{id}"><img src="/s/{id}/codestamp.svg"></a>`
	// identically to a real PR description and navigates directly on click.
	appHandler := srv.Handler()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__mock_pr/{id}", func(w http.ResponseWriter, r *http.Request) {
		sid := r.PathValue("id")
		bust := r.URL.Query().Get("v")
		imgSrc := "/s/" + sid + "/codestamp.svg"
		if bust != "" {
			imgSrc += "?v=" + bust
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>PR #269 · CodeStamp</title>
<style>body{margin:0;padding:24px;background:#0d1117;color:#e6edf3;font-family:-apple-system,BlinkMacSystemFont,sans-serif}.pr-box{max-width:860px;margin:0 auto;padding:18px;border:1px solid #30363d;border-radius:10px;background:#161b22}img{max-width:100%%;height:auto;display:block}</style>
</head><body><div class="pr-box"><h1>feat: harden auth cookie rotation</h1><hr>
<a id="pr-codestamp-link" href="/s/%s"><img id="pr-codestamp-img" src="%s" alt="23step CodeStamp"></a>
</div></body></html>`, sid, imgSrc)
	})
	mux.Handle("/", appHandler)
	appTS := httptest.NewServer(mux)
	t.Cleanup(appTS.Close)

	ownerP, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatalf("PrincipalForEmail owner: %v", err)
	}
	if srv.codeStampRequiresPaidPlan() {
		if err := srv.accounts.SetPlan(ctx, ownerP.OrgID, "pro", "active", "cus_pr_card_pro", "sub_pr_card_pro"); err != nil {
			t.Fatalf("SetPlan pro: %v", err)
		}
	}
	reviewerEmail := "codestamp-reviewer@other-company.example"
	reviewerP, err := srv.accounts.EnsureUserOrg(ctx, reviewerEmail)
	if err != nil {
		t.Fatalf("EnsureUserOrg reviewer: %v", err)
	}
	if reviewerP.OrgID == ownerP.OrgID {
		t.Fatalf("expected distinct reviewer org, got same %q", reviewerP.OrgID)
	}

	// 1. Author creates a public step (initially unfinalized) + a private sibling run in the same session.
	const sessID = "sess-codestamp-e2e-lifecycle"
	r1Res := authed(t, appTS, http.MethodPost, "/runs", `{
		"screen_w": 960,
		"screen_h": 600,
		"scale": 1,
		"session_id": "`+sessID+`",
		"session_title": "Harden session cookie rotation",
		"git_repo": "acme/auth-core",
		"git_branch": "feat/cookie-rotation",
		"prompt": "Rotate session signing keys and add regression tests"
	}`)
	var run1 contract.CreateRunResponse
	if err := decodeJSON(t, r1Res, &run1); err != nil {
		t.Fatal(err)
	}
	up1 := postFrame(t, appTS, run1.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: "2026-12-03T01:00:00Z",
		X: 48, Y: 64, WindowTitle: "Cookie Rotation Diff", App: "Chrome", URL: "http://127.0.0.1/auth", Button: intPtr(1),
	}, false)
	putPNG(t, up1.UploadURL, tinyPNG(t))
	authed(t, appTS, http.MethodPost, "/runs/"+run1.RunID+"/commands", `{"command":"go test ./internal/auth -run TestCookieRotation","exit_code":0,"duration_ms":110,"ts":"2026-12-03T01:00:01Z"}`).Body.Close()

	s1Res := authed(t, appTS, http.MethodPost, "/runs/"+run1.RunID+"/share", `{}`)
	var share1 contract.ShareResponse
	if err := decodeJSON(t, s1Res, &share1); err != nil {
		t.Fatal(err)
	}
	pubReq, _ := http.NewRequest(http.MethodPatch, appTS.URL+"/s/"+share1.ShareID, strings.NewReader(`{"visibility":"public"}`))
	pubReq.Header.Set("Content-Type", "application/json")
	pubReq.Header.Set("Origin", appTS.URL)
	pubReq.AddCookie(stepCookie(testOwner))
	pubResp, err := appTS.Client().Do(pubReq)
	if err != nil || pubResp.StatusCode != http.StatusOK {
		t.Fatalf("publish share1 failed: err=%v resp=%v", err, pubResp)
	}
	pubResp.Body.Close()

	// Private sibling run in Org A — MUST NEVER leak into CodeStamp SVG or Org B's external LastLook!
	r2Res := authed(t, appTS, http.MethodPost, "/runs", `{
		"screen_w": 960,
		"screen_h": 600,
		"scale": 1,
		"session_id": "`+sessID+`",
		"previous_step": "`+run1.RunID+`",
		"prompt": "SECRET_CODESTAMP_PRIVATE_SIBLING_PROMPT"
	}`)
	var run2 contract.CreateRunResponse
	if err := decodeJSON(t, r2Res, &run2); err != nil {
		t.Fatal(err)
	}
	authed(t, appTS, http.MethodPost, "/runs/"+run2.RunID+"/commands", `{"command":"echo SECRET_CODESTAMP_PRIVATE_SIBLING_CMD","exit_code":0,"duration_ms":5,"ts":"2026-12-03T01:01:00Z"}`).Body.Close()

	_, wsURL, _ := launchChrome(t, "--force-device-scale-factor=1")
	cdp := dialCDP(t, wsURL)
	codeStampSetViewport(t, cdp, 1380, 900)

	// 2. Stage 1: Recording state (unfinalized, no plugins yet).
	svgURL := appTS.URL + "/s/" + share1.ShareID + "/codestamp.svg"
	recResp, recSVG := fetchCodeStampSVG(t, svgURL, "")
	if recResp.StatusCode != http.StatusOK {
		t.Fatalf("GET recording codestamp.svg status=%d", recResp.StatusCode)
	}
	if !strings.Contains(recResp.Header.Get("Content-Type"), "image/svg+xml") ||
		!strings.Contains(recResp.Header.Get("Cache-Control"), "no-cache") ||
		!strings.Contains(recResp.Header.Get("Content-Security-Policy"), "sandbox") ||
		recResp.Header.Get("ETag") == "" {
		t.Fatalf("unexpected codestamp.svg headers: ct=%q cc=%q csp=%q etag=%q",
			recResp.Header.Get("Content-Type"), recResp.Header.Get("Cache-Control"), recResp.Header.Get("Content-Security-Policy"), recResp.Header.Get("ETag"))
	}
	if !strings.Contains(recSVG, "23step CodeStamp") || !strings.Contains(recSVG, "Recording") {
		t.Fatalf("expected Recording CodeStamp SVG before finalization, got:\n%s", recSVG)
	}
	if rec304, _ := fetchCodeStampSVG(t, svgURL, recResp.Header.Get("ETag")); rec304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for matching ETag, got %d", rec304.StatusCode)
	}

	// Render the simulated PR page in real Chrome and verify SVG image geometry + XML/script safety.
	cdp.call("Page.navigate", map[string]any{"url": appTS.URL + "/__mock_pr/" + share1.ShareID + "?v=rec"})
	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		var img = document.getElementById('pr-codestamp-img');
		return !!img && img.complete && img.naturalWidth === 820 && img.naturalHeight > 40;
	})()`)
	compactHeight, _ := strconv.Atoi(cdp.eval(`String(document.getElementById('pr-codestamp-img').naturalHeight)`))
	xmlCheck := cdp.eval(`(async function(){
		var txt = await (await fetch('/s/` + share1.ShareID + `/codestamp.svg')).text();
		var doc = new DOMParser().parseFromString(txt, 'image/svg+xml');
		var hasParseErr = doc.querySelector('parsererror') !== null;
		var hasScript = doc.querySelector('script') !== null || /\son[a-z]+=/i.test(txt);
		return JSON.stringify({tag: doc.documentElement ? doc.documentElement.tagName : '', err: hasParseErr, script: hasScript});
	})()`)
	var xmlRes struct {
		Tag    string `json:"tag"`
		Err    bool   `json:"err"`
		Script bool   `json:"script"`
	}
	if err := json.Unmarshal([]byte(xmlCheck), &xmlRes); err != nil || xmlRes.Tag != "svg" || xmlRes.Err || xmlRes.Script {
		t.Fatalf("CodeStamp SVG failed browser XML/safety validation: %s", xmlCheck)
	}

	// While unfinalized, visiting /s/{id} as owner shows the running notice inside #step-plugin-bar.
	codeStampSetSession(t, cdp, appTS.URL, testOwner)
	cdp.call("Page.navigate", map[string]any{"url": appTS.URL + "/s/" + share1.ShareID})
	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		var bar = document.getElementById('step-plugin-bar');
		return !!bar && !bar.hidden && bar.textContent.indexOf('Step is still running') >= 0;
	})()`)

	// 3. Stage 2: Finalize Run 1 -> CodeStamp SVG updates live to "Replay Ready" with a new ETag!
	authed(t, appTS, http.MethodPost, "/runs/"+run1.RunID+"/finalize", `{"outcome":"completed"}`).Body.Close()
	readyCompactResp, readyCompactSVG := fetchCodeStampSVG(t, svgURL, "")
	if readyCompactResp.StatusCode != http.StatusOK || readyCompactResp.Header.Get("ETag") == recResp.Header.Get("ETag") {
		t.Fatalf("expected fresh ETag after finalize: status=%d old=%q new=%q", readyCompactResp.StatusCode, recResp.Header.Get("ETag"), readyCompactResp.Header.Get("ETag"))
	}
	if !strings.Contains(readyCompactSVG, "Replay Ready") {
		t.Fatalf("expected Replay Ready compact CodeStamp SVG after finalize, got:\n%s", readyCompactSVG)
	}

	// 4. Stage 3: Author enables CodeStamp + LastLook and completes a LastLook report ->
	//    the EXACT SAME /s/{id}/codestamp.svg URL expands into a taller rich summary card!
	for _, pid := range []string{tenant.PluginPRSync, tenant.PluginLastLook} {
		if _, err := srv.accounts.UpsertPluginSubscription(ctx, tenant.PluginSubscription{
			OrgID:               ownerP.OrgID,
			PluginID:            pid,
			Status:              "active",
			Enabled:             true,
			EnabledSet:          true,
			TriggerMode:         tenant.TriggerModeSmartAuto,
			IncludedMonthlyDocs: 150,
		}); err != nil {
			t.Fatalf("enable %s: %v", pid, err)
		}
	}
	llSections, _ := json.Marshal(lastlook.StructuredLastLook{
		Score:   92,
		Verdict: lastlook.VerdictSafeToMerge,
		DiffTriage: []lastlook.DiffTriageItem{
			{Tier: lastlook.TierMustRead, File: "internal/auth/session_cookie.go"},
		},
		WhatLastLookCaught: []lastlook.FindingItem{
			{Severity: "verified", Title: "Cookie rotation regression tests passed"},
		},
	})
	if err := srv.accounts.UpsertLastLookDocument(ctx, tenant.LastLookDocument{
		OrgID:           ownerP.OrgID,
		SessionID:       sessID,
		Status:          tenant.LastLookStatusReady,
		Title:           "Harden session cookie rotation",
		OwnerEmail:      testOwner,
		Visibility:      contract.VisPublic,
		Discoverability: contract.DiscOrg,
		GitRepo:         "acme/auth-core",
		Verdict:         lastlook.VerdictSafeToMerge,
		SectionsJSON:    string(llSections),
	}); err != nil {
		t.Fatalf("UpsertLastLookDocument: %v", err)
	}

	richResp, richSVG := fetchCodeStampSVG(t, svgURL, "")
	if richResp.StatusCode != http.StatusOK || richResp.Header.Get("ETag") == readyCompactResp.Header.Get("ETag") {
		t.Fatalf("expected fresh ETag for rich CodeStamp SVG, status=%d", richResp.StatusCode)
	}
	for _, want := range []string{
		"23step CodeStamp",
		"92/100 · Safe to merge",
		"LastLook · 92/100 · Safe to merge",
		"Cookie rotation regression tests passed",
		"+ Run any plugin in step view",
		"Sign in to open step replay &amp; select any plugin",
	} {
		if !strings.Contains(richSVG, want) {
			t.Fatalf("rich CodeStamp SVG missing %q:\n%s", want, richSVG)
		}
	}
	for _, forbidden := range []string{testOwner, "SECRET_CODESTAMP_PRIVATE_SIBLING"} {
		if strings.Contains(richSVG, forbidden) {
			t.Fatalf("rich CodeStamp SVG leaked %q!", forbidden)
		}
	}

	// Render updated rich CodeStamp on the PR page -> image expands taller and has zero overflow.
	cdp.call("Page.navigate", map[string]any{"url": appTS.URL + "/__mock_pr/" + share1.ShareID + "?v=rich"})
	codeStampWaitJS(t, cdp, 10*time.Second, fmt.Sprintf(`(function(){
		var img = document.getElementById('pr-codestamp-img');
		return !!img && img.complete && img.naturalWidth === 820 && img.naturalHeight > %d;
	})()`, compactHeight))
	codeStampAssertNoOverflow(t, cdp, "mock-pr-codestamp-desktop", 1380)

	// 5. Stage 4: External reviewer (Org B, 0 subscriptions) clicks the CodeStamp SVG on the PR ->
	//    lands on /s/{id}, sees Author's public LastLook pill, clicks "Run yours", and opens their own isolated report!
	codeStampSetSession(t, cdp, appTS.URL, reviewerEmail)
	cdp.call("Page.navigate", map[string]any{"url": appTS.URL + "/__mock_pr/" + share1.ShareID + "?v=rev"})
	codeStampWaitJS(t, cdp, 10*time.Second, `document.getElementById('pr-codestamp-img').complete && document.getElementById('pr-codestamp-img').naturalWidth === 820`)
	cdp.eval(`document.getElementById('pr-codestamp-link').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname === '/s/`+share1.ShareID+`'`)

	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		var pill = document.querySelector('[data-step-plugin-pill="lastlook"][data-plugin-status="ready"]');
		var src = pill && pill.querySelector('.step-plugin-pill-src');
		return !!pill && !!src && src.textContent === 'Public' && pill.getAttribute('href').indexOf('/c/') === 0;
	})()`)

	// Open selector popover -> sees "your credits" title, Author's "View →" AND "Run yours · ..." button!
	cdp.eval(`document.getElementById('step-plugins-btn').click()`)
	codeStampWaitJS(t, cdp, 8*time.Second, `(function(){
		var title = document.getElementById('step-plugins-title');
		var row = document.querySelector('[data-step-plugin="lastlook"]');
		var viewA = row && row.querySelector('a.step-plugin-action');
		var runBtn = row && row.querySelector('button[data-run-plugin="lastlook"]');
		return !!title && title.textContent.indexOf('your credits') >= 0 &&
			!!viewA && viewA.textContent.indexOf('View') >= 0 &&
			!!runBtn && runBtn.textContent.indexOf('Run yours') >= 0;
	})()`)

	// Click "Run yours" -> live transition to reviewer's own ready LastLook report at /app/marketplace/lastlook/ext:<shareID>!
	cdp.eval(`document.querySelector('button[data-run-plugin="lastlook"]').click()`)
	codeStampWaitJS(t, cdp, 15*time.Second, `(function(){
		var pill = document.querySelector('[data-step-plugin-pill="lastlook"][data-plugin-status="ready"]');
		var src = pill && pill.querySelector('.step-plugin-pill-src');
		return !!pill && !src && pill.getAttribute('href').indexOf('/app/marketplace/lastlook/ext:`+share1.ShareID+`') === 0;
	})()`)

	// Verify mobile (390x844) layout with ready pill + popover has zero horizontal overflow.
	codeStampSetViewport(t, cdp, 390, 844)
	time.Sleep(250 * time.Millisecond)
	codeStampAssertNoOverflow(t, cdp, "step-viewer-with-plugin-bar-mobile", 390)
	codeStampSetViewport(t, cdp, 1380, 900)

	// Verify deep-link `?open_plugins=1&plugin=lastlook` opens popover automatically and highlights LastLook row!
	cdp.call("Page.navigate", map[string]any{"url": appTS.URL + "/s/" + share1.ShareID + "?open_plugins=1&plugin=lastlook"})
	codeStampWaitJS(t, cdp, 10*time.Second, `(function(){
		var pop = document.getElementById('step-plugins-pop');
		var row = document.querySelector('[data-step-plugin="lastlook"].is-highlight');
		return !!pop && !pop.hidden && !!row;
	})()`)

	// Click reviewer's ready LastLook pill -> navigates to /app/marketplace/lastlook/ext:<shareID> with zero private sibling leak!
	cdp.eval(`document.querySelector('[data-step-plugin-pill="lastlook"]').click()`)
	codeStampWaitJS(t, cdp, 10*time.Second, `location.pathname.indexOf('/app/marketplace/lastlook/ext:`+share1.ShareID+`') === 0 && document.readyState === 'complete'`)
	extReportText := cdp.eval(`document.body.innerText`)
	if !strings.Contains(extReportText, "go test ./internal/auth") {
		t.Fatalf("external LastLook report missing public run command evidence:\n%s", extReportText)
	}
	if strings.Contains(extReportText, "SECRET_CODESTAMP_PRIVATE_SIBLING") {
		t.Fatalf("SECURITY BREACH: private sibling run leaked into external LastLook report page!")
	}

	// Confirm credit accounting: Author Org A charged 0; Reviewer Org B charged 1 credit on Cloud/EE (BYOK free on OSS).
	now := time.Now().UTC()
	authOrg, err := srv.accounts.Org(ctx, ownerP.OrgID)
	if err != nil || authOrg.EffectiveAICreditsUsed(now) != 0 {
		t.Fatalf("expected Author Org A credits used=0, got err=%v used=%d", err, authOrg.EffectiveAICreditsUsed(now))
	}
	revOrg, err := srv.accounts.Org(ctx, reviewerP.OrgID)
	if err != nil {
		t.Fatalf("load reviewer org: %v", err)
	}
	if srv.edition != "oss" && revOrg.EffectiveAICreditsUsed(now) != 1 {
		t.Fatalf("expected Reviewer Org B credits used=1 on Cloud/EE, got %d", revOrg.EffectiveAICreditsUsed(now))
	}

	// 6. Stage 5: Anonymous visitor still sees the PR CodeStamp SVG image rendered on GitHub/GitLab,
	//    but clicking the CodeStamp link requires signing in with a 23step account (redirects to /auth/start; JSON returns 401)!
	codeStampSetSession(t, cdp, appTS.URL, "")
	cdp.call("Page.navigate", map[string]any{"url": appTS.URL + "/__mock_pr/" + share1.ShareID + "?v=anon"})
	codeStampWaitJS(t, cdp, 10*time.Second, `document.getElementById('pr-codestamp-img').complete && document.getElementById('pr-codestamp-img').naturalWidth === 820`)
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	anonReq, _ := http.NewRequest(http.MethodGet, appTS.URL+"/s/"+share1.ShareID, nil)
	anonReq.Header.Set("Accept", "text/html")
	anonResp, err := noRedir.Do(anonReq)
	if err != nil {
		t.Fatalf("anonymous GET /s/%s: %v", share1.ShareID, err)
	}
	anonResp.Body.Close()
	if anonResp.StatusCode != http.StatusFound || !strings.Contains(anonResp.Header.Get("Location"), "/auth/start?next=%2Fs%2F"+share1.ShareID) {
		t.Fatalf("expected anonymous click on CodeStamp /s/%s to redirect to /auth/start, got %d loc=%q", share1.ShareID, anonResp.StatusCode, anonResp.Header.Get("Location"))
	}
	anonJSONResp, err := noRedir.Get(appTS.URL + "/s/" + share1.ShareID + ".json")
	if err != nil {
		t.Fatalf("anonymous GET /s/%s.json: %v", share1.ShareID, err)
	}
	anonJSONResp.Body.Close()
	if anonJSONResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for anonymous JSON on CodeStamp /s/%s.json, got %d", share1.ShareID, anonJSONResp.StatusCode)
	}
}
