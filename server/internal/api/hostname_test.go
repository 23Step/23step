package api

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestHostnameAcrossAPIEndpointsSearchViewerAndLive(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})

	// 1. Run created WITHOUT client hostname must NEVER inherit server container os.Hostname().
	emptyHostRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1280,
		"screen_h": 800,
		"scale": 1,
		"run_name": "no-client-host",
		"prompt": "Run without client hostname",
		"session_id": "sess-backfill-host"
	}`)
	var emptyHostRun contract.CreateRunResponse
	if err := decodeJSON(t, emptyHostRes, &emptyHostRun); err != nil {
		t.Fatal(err)
	}
	manBeforeRes := authed(t, ts, http.MethodGet, "/runs/"+emptyHostRun.RunID, "")
	var manBefore contract.Manifest
	if err := decodeJSON(t, manBeforeRes, &manBefore); err != nil {
		t.Fatal(err)
	}
	if manBefore.Hostname != "" {
		t.Fatalf("server stamped its own hostname onto client run without hostname: %q", manBefore.Hostname)
	}

	// 2. Joining the same session WITH a client hostname backfills the run's empty hostname,
	// and a subsequent join with a different hostname does not overwrite it.
	joinRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1280,
		"screen_h": 800,
		"scale": 1,
		"session_id": "sess-backfill-host",
		"join_session": true,
		"hostname": "  joined-laptop.local. "
	}`)
	var joined contract.CreateRunResponse
	if err := decodeJSON(t, joinRes, &joined); err != nil {
		t.Fatal(err)
	}
	if joined.RunID != emptyHostRun.RunID {
		t.Fatalf("join_session returned %s, want %s", joined.RunID, emptyHostRun.RunID)
	}

	joinRes2 := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1280,
		"screen_h": 800,
		"scale": 1,
		"session_id": "sess-backfill-host",
		"join_session": true,
		"hostname": "different-laptop.local"
	}`)
	joinRes2.Body.Close()

	// 3. Upload a screenshot frame, shell command, and markdown artifact carrying hostnames.
	frameRes := postFrame(t, ts, emptyHostRun.RunID, contract.Frame{
		Seq:         1,
		Trigger:     contract.TriggerClick,
		Ts:          "2026-06-15T12:00:01Z",
		X:           40,
		Y:           60,
		WindowTitle: "Preview App",
		App:         "Chrome",
		URL:         "https://preview.example.com/ok",
		Hostname:    "joined-laptop.local.",
		Button:      intPtr(1),
	}, false)
	putPNG(t, frameRes.UploadURL, tinyPNG(t))

	cmdRes := authed(t, ts, http.MethodPost, "/runs/"+emptyHostRun.RunID+"/commands", `{
		"command": "go test ./...",
		"cwd": "/workspace",
		"shell": "zsh",
		"hostname": "cmd-builder-node.internal.",
		"exit_code": 0
	}`)
	if cmdRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /commands status = %d: %s", cmdRes.StatusCode, readBody(t, cmdRes))
	}
	cmdRes.Body.Close()

	artPayload, _ := json.Marshal(map[string]any{
		"name":     "plan.md",
		"kind":     "markdown",
		"text":     "# Plan\nHostname verified.",
		"hostname": "artifact-host.internal.",
	})
	artRes := authed(t, ts, http.MethodPost, "/runs/"+emptyHostRun.RunID+"/artifacts", string(artPayload))
	if artRes.StatusCode != http.StatusOK && artRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /artifacts status = %d: %s", artRes.StatusCode, readBody(t, artRes))
	}
	artRes.Body.Close()

	// 4. Live snapshot exposes `hostname` on active agents.
	snapRes := authed(t, ts, http.MethodGet, "/app/live/snapshot", "")
	var snap livePayload
	if err := decodeJSON(t, snapRes, &snap); err != nil {
		t.Fatal(err)
	}
	foundLive := false
	for _, ag := range snap.Agents {
		if ag.RunID == emptyHostRun.RunID {
			foundLive = true
			if ag.Hostname != "joined-laptop.local" {
				t.Fatalf("live agent hostname = %q, want joined-laptop.local", ag.Hostname)
			}
		}
	}
	if !foundLive {
		t.Fatalf("run %s not found in /app/live/snapshot: %+v", emptyHostRun.RunID, snap.Agents)
	}

	// 5. Manifest, share JSON, Markdown, HTML viewer, and /app/steps?q=<hostname>.
	manAfterRes := authed(t, ts, http.MethodGet, "/runs/"+emptyHostRun.RunID, "")
	var manAfter contract.Manifest
	if err := decodeJSON(t, manAfterRes, &manAfter); err != nil {
		t.Fatal(err)
	}
	if manAfter.Hostname != "joined-laptop.local" {
		t.Fatalf("manifest hostname = %q, want joined-laptop.local", manAfter.Hostname)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+emptyHostRun.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decodeJSON(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Hostname != "joined-laptop.local" {
		t.Fatalf("StepDocument.Hostname = %q, want joined-laptop.local", doc.Hostname)
	}
	if len(doc.Frames) < 2 || doc.Frames[0].Hostname != "joined-laptop.local" {
		t.Fatalf("StepDocument.Frames[0].Hostname = %+v", doc.Frames)
	}
	if len(doc.Commands) != 1 || doc.Commands[0].Hostname != "cmd-builder-node.internal" {
		t.Fatalf("StepDocument.Commands = %+v", doc.Commands)
	}

	mdRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".md", "", testOwner)
	mdBody := readBody(t, mdRes)
	for _, needle := range []string{
		"- hostname: joined-laptop.local",
		"- hostname: cmd-builder-node.internal",
		"- hostname: artifact-host.internal",
	} {
		if !strings.Contains(mdBody, needle) {
			t.Fatalf("step markdown missing %q:\n%s", needle, mdBody)
		}
	}

	htmlRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID, "", testOwner)
	htmlBody := readBody(t, htmlRes)
	for _, needle := range []string{"joined-laptop.local", "cmd-builder-node.internal", "artifact-host.internal"} {
		if !strings.Contains(htmlBody, needle) {
			t.Fatalf("step HTML missing %q", needle)
		}
	}

	stepsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/steps?q=cmd-builder-node.internal", "", testOwner)
	stepsBody := readBody(t, stepsRes)
	if !strings.Contains(stepsBody, `data-hostname="joined-laptop.local"`) || !strings.Contains(stepsBody, "cmd-builder-node") {
		t.Fatalf("/app/steps?q=cmd-builder-node.internal missing run or search hit:\n%s", stepsBody)
	}
}

func TestHooksCaptureMachineHostname(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	agentsScript := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	cursorScript := filepath.Clean("../../../.cursor/hooks/step23_otel.py")
	if _, err := os.Stat(agentsScript); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cursorScript); err != nil {
		t.Fatal(err)
	}

	// 1. Unit-check .cursor/hooks/step23_otel.py hostname resolution & OTEL_RESOURCE_ATTRIBUTES formatting.
	pyCheck := `
import importlib.util, os
spec_a = importlib.util.spec_from_file_location("agents_otel", ` + strconv.Quote(agentsScript) + `)
agents = importlib.util.module_from_spec(spec_a)
spec_a.loader.exec_module(agents)
spec_c = importlib.util.spec_from_file_location("cursor_otel", ` + strconv.Quote(cursorScript) + `)
cursor = importlib.util.module_from_spec(spec_c)
spec_c.loader.exec_module(cursor)

os.environ["STEP23_HOSTNAME"] = "  cursor-box,01=dev.local. "
got_override = cursor.resolve_otel_hostname(agents, {})
assert got_override == "cursor-box01dev.local", f"unexpected override: {got_override!r}"
os.environ.pop("STEP23_HOSTNAME", None)
got_auto = cursor.resolve_otel_hostname(agents, {})
assert isinstance(got_auto, str) and len(got_auto) > 0, f"expected auto hostname, got {got_auto!r}"
print("OK:" + got_auto)
`
	out, err := exec.Command("python3", "-c", pyCheck).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK:") {
		t.Fatalf("cursor hook hostname check failed: %v\n%s", err, out)
	}

	// 2. End-to-end check of .agents/hooks/step23_otel.py with STEP23_HOSTNAME override AND auto-detected socket.gethostname().
	ts := newStoppedServer(t, Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})

	stamp := strconv.FormatInt(time.Now().UnixNano(), 36)
	convOverride := "host-override-" + stamp
	convAuto := "host-auto-" + stamp
	for _, cid := range []string{convOverride, convAuto} {
		sd := hookStateDirForTest(t, "gemini-agent-"+cid)
		t.Cleanup(func() { _ = os.RemoveAll(sd) })
	}

	runHook := func(extraEnv []string, payload string) {
		t.Helper()
		cmd := exec.Command("python3", agentsScript)
		cmd.Stdin = strings.NewReader(payload)
		baseEnv := []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"STEP23_OTEL_KEY=" + testToken,
			"STEP23_OTEL_ENDPOINT=" + ts.URL,
			"STEP23_OTEL_TIMEOUT=10",
			"STEP23_DAEMON=0",
			"STEP23_DISABLE_BG_WATCHER=1",
		}
		cmd.Env = append(baseEnv, extraEnv...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v\n%s", err, out)
		}
	}

	runHook(
		[]string{"STEP23_HOSTNAME=custom-hook-host.corp.internal."},
		`{"hookEventName":"PreInvocation","conversationId":"`+convOverride+`","invocationNum":1,"lastUserInput":"Check custom hook hostname"}`,
	)
	runHook(
		[]string{"STEP23_HOSTNAME=custom-hook-host.corp.internal."},
		`{"hookEventName":"Stop","conversationId":"`+convOverride+`","response":"Verified custom host."}`,
	)

	runHook(
		nil,
		`{"hookEventName":"PreInvocation","conversationId":"`+convAuto+`","invocationNum":1,"lastUserInput":"Check auto hook hostname"}`,
	)
	runHook(
		nil,
		`{"hookEventName":"Stop","conversationId":"`+convAuto+`","response":"Verified auto host."}`,
	)

	readDocForConv := func(cid string) contract.StepDocument {
		t.Helper()
		ridBytes, err := os.ReadFile(filepath.Join(hookStateDirForTest(t, "gemini-agent-"+cid), "last_run_id"))
		if err != nil {
			t.Fatalf("read last_run_id for %s: %v", cid, err)
		}
		rid := strings.TrimSpace(string(ridBytes))
		shareRes := authed(t, ts, http.MethodPost, "/runs/"+rid+"/share", "{}")
		var shared contract.ShareResponse
		if err := decodeJSON(t, shareRes, &shared); err != nil {
			t.Fatal(err)
		}
		res := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
		var doc contract.StepDocument
		if err := decodeJSON(t, res, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	overrideDoc := readDocForConv(convOverride)
	if overrideDoc.Hostname != "custom-hook-host.corp.internal" {
		t.Fatalf("overrideDoc.Hostname = %q, want custom-hook-host.corp.internal", overrideDoc.Hostname)
	}
	if len(overrideDoc.Events) == 0 || overrideDoc.Events[0].Hostname != "custom-hook-host.corp.internal" {
		t.Fatalf("overrideDoc.Events = %+v", overrideDoc.Events)
	}

	autoDoc := readDocForConv(convAuto)
	if autoDoc.Hostname == "" {
		t.Fatalf("expected non-empty auto-detected hostname on autoDoc, got empty")
	}
	if len(autoDoc.Events) == 0 || autoDoc.Events[0].Hostname != autoDoc.Hostname {
		t.Fatalf("autoDoc.Events hostname mismatch: run=%q events=%+v", autoDoc.Hostname, autoDoc.Events)
	}
}
