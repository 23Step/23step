package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/prpreview"
)

func TestPRLastLookPreviewShotAsset(t *testing.T) {
	if os.Getenv("STEP23_REGEN_PR_LASTLOOK_SHOT") == "1" {
		requireChrome(t)
		lastlookBadge := lastlook.RenderLastLookBadgeSVG("ready", lastlook.VerdictBlocked, 30, 2, 3)
		replayBadge := lastlook.RenderReplayBadgeSVG()
		lastlookPreview := prpreview.SamplePluginPreviewSVG("lastlook", prpreview.Options{})

		pageHTML := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: 0;
    background: #0d1117;
    color: #e6edf3;
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans", Helvetica, Arial, sans-serif;
    -webkit-font-smoothing: antialiased;
  }
  .canvas {
    width: 820px;
    padding: 18px 20px 20px;
    background: #0d1117;
  }
  .gh-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    margin-bottom: 8px;
    font-size: 13px;
    color: #8b949e;
  }
  .gh-repo {
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }
  .gh-repo strong {
    color: #e6edf3;
    font-weight: 600;
  }
  .gh-pill {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 11px;
    font-weight: 600;
    color: #6ee7b7;
    background: rgba(16, 185, 129, 0.14);
    border: 1px solid rgba(52, 211, 153, 0.42);
    border-radius: 999px;
    padding: 3px 10px;
  }
  .pr-title {
    margin: 0 0 8px;
    font-size: 19px;
    font-weight: 600;
    letter-spacing: -0.015em;
    color: #f0f6fc;
    line-height: 1.25;
  }
  .pr-num {
    font-weight: 400;
    color: #8b949e;
    margin-left: 4px;
  }
  .pr-meta {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    margin-bottom: 13px;
    font-size: 12.5px;
    color: #8b949e;
  }
  .gh-open {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 3px 10px;
    border-radius: 999px;
    background: #238636;
    color: #fff;
    font-weight: 600;
    font-size: 12px;
  }
  .gh-branch {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 11.5px;
    color: #79c0ff;
    background: rgba(56, 139, 253, 0.15);
    padding: 2px 7px;
    border-radius: 6px;
  }
  .pr-box {
    border: 1px solid #30363d;
    border-radius: 10px;
    background: #161b22;
    overflow: hidden;
  }
  .pr-box-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 8px 14px;
    background: #1c2128;
    border-bottom: 1px solid #30363d;
    font-size: 12.5px;
    color: #8b949e;
  }
  .pr-author {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }
  .pr-avatar {
    width: 22px;
    height: 22px;
    border-radius: 999px;
    background: #2563eb;
    color: #fff;
    font-size: 10px;
    font-weight: 700;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }
  .pr-author strong { color: #e6edf3; }
  .pr-tag {
    font-size: 11px;
    padding: 1px 7px;
    border-radius: 999px;
    border: 1px solid #30363d;
    color: #8b949e;
  }
  .pr-body {
    padding: 12px 15px 14px;
    font-size: 13px;
    line-height: 1.48;
    color: #c9d1d9;
  }
  .pr-body h3 {
    margin: 0 0 5px;
    font-size: 13.5px;
    font-weight: 600;
    color: #f0f6fc;
  }
  .pr-body ul {
    margin: 0 0 11px;
    padding-left: 18px;
  }
  .pr-body li { margin: 2px 0; }
  .pr-body code {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 11.5px;
    background: rgba(110, 118, 129, 0.25);
    padding: 1.5px 5px;
    border-radius: 5px;
    color: #e6edf3;
  }
  .pr-hr {
    height: 1px;
    background: #30363d;
    margin: 10px 0 11px;
  }
  .stamp-callout {
    padding: 11px 12px 12px;
    border-radius: 10px;
    background: rgba(16, 185, 129, 0.06);
    border: 1.5px solid rgba(52, 211, 153, 0.58);
    box-shadow: 0 0 0 3px rgba(52, 211, 153, 0.12);
  }
  .stamp-label {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 8px;
    font-size: 11px;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    color: #6ee7b7;
    font-weight: 600;
    letter-spacing: 0.03em;
    text-transform: uppercase;
  }
  .stamp-label span.sub {
    color: #8b949e;
    text-transform: none;
    letter-spacing: 0;
    font-weight: 500;
  }
  .badge-row {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    margin-bottom: 9px;
    line-height: 0;
  }
  .preview-wrap {
    line-height: 0;
  }
  .preview-wrap svg {
    width: 100%%;
    height: auto;
    display: block;
    border-radius: 8px;
  }
</style>
</head>
<body>
<div class="canvas" id="shot">
  <div class="gh-head">
    <div class="gh-repo">
      <svg width="15" height="15" viewBox="0 0 16 16" fill="#8b949e"><path d="M2 2.5A2.5 2.5 0 0 1 4.5 0h8.75a.75.75 0 0 1 .75.75v12.5a.75.75 0 0 1-.75.75h-2.5a.75.75 0 0 1 0-1.5h1.75v-2h-8a1 1 0 0 0-.714 1.7.75.75 0 1 1-1.072 1.05A2.495 2.495 0 0 1 2 11.5Zm10.5-1h-8a1 1 0 0 0-1 1v6.708A2.486 2.486 0 0 1 4.5 9h8Z"/></svg>
      <span>23Step / <strong>23Step.com</strong></span>
    </div>
    <span class="gh-pill">CR Badges · Auto-stamped</span>
  </div>
  <h1 class="pr-title">fix(ui): fix sessions list and detail layout on mobile <span class="pr-num">#106</span></h1>
  <div class="pr-meta">
    <span class="gh-open">Open</span>
    <span><strong>agent-run</strong> wants to merge 2 commits into <span class="gh-branch">main</span> from <span class="gh-branch">fix/sessions-mobile-view</span></span>
  </div>
  <div class="pr-box">
    <div class="pr-box-head">
      <div class="pr-author">
        <span class="pr-avatar">PR</span>
        <span><strong>PR Description</strong> · opened by coding agent</span>
        <span class="pr-tag">CR Badges</span>
      </div>
      <span style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:11px">app.23step.com/c/b2f7dd99</span>
    </div>
    <div class="pr-body">
      <h3>Summary</h3>
      <ul>
        <li>Fix horizontal overflow (~397px at 360px viewport) on <code>/app/sessions</code> using <code>minmax(0, 1fr)</code> and <code>min-width: 0</code>.</li>
        <li>Add headless Chrome regression test <code>TestSessionsMobileLayout</code> covering 360px, 390px, and 1280px viewports.</li>
      </ul>
      <div class="pr-hr"></div>
      <div class="stamp-callout">
        <div class="stamp-label">
          <span>✦ Stamped automatically on every PR</span>
          <span class="sub">Updates live as LastLook finishes · Click to open full report</span>
        </div>
        <div class="badge-row">%s %s</div>
        <div class="preview-wrap">%s</div>
      </div>
    </div>
  </div>
</div>
</body>
</html>`, lastlookBadge, replayBadge, lastlookPreview)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(pageHTML))
		}))
		defer ts.Close()

		port, ws, logBuf := launchChrome(t)
		setChromeWindow(t, port, ws, 900, 1000)
		cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": 900, "height": 1000, "deviceScaleFactor": 2, "mobile": false,
		})
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL})
		time.Sleep(500 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!document.getElementById("shot")`)

		rectJSON := evalJS(t, ws, `(function(){
			var r = document.getElementById("shot").getBoundingClientRect();
			return JSON.stringify({x: r.left, y: r.top, w: Math.ceil(r.width), h: Math.ceil(r.height)});
		})()`)
		var box struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
			W float64 `json:"w"`
			H float64 `json:"h"`
		}
		if err := json.Unmarshal([]byte(rectJSON), &box); err != nil {
			t.Fatalf("parse rect %q: %v", rectJSON, err)
		}
		raw := cdpResult(t, ws, "Page.captureScreenshot", map[string]any{
			"format":  "webp",
			"quality": 90,
			"clip": map[string]any{
				"x": box.X, "y": box.Y, "width": box.W, "height": box.H, "scale": 2,
			},
		})
		var shotRes struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &shotRes); err != nil || shotRes.Data == "" {
			t.Fatalf("captureScreenshot failed: %v", err)
		}
		webpBytes, err := base64.StdEncoding.DecodeString(shotRes.Data)
		if err != nil {
			t.Fatal(err)
		}
		outWebP := filepath.Join("assets", "pr_lastlook_preview.webp")
		if err := os.WriteFile(outWebP, webpBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("generated %s (%d bytes, box=%.0fx%.0f)", outWebP, len(webpBytes), box.W, box.H)
	}

	b, err := os.ReadFile(filepath.Join("assets", "pr_lastlook_preview.webp"))
	if err != nil {
		t.Fatalf("read pr_lastlook_preview.webp: %v", err)
	}
	if len(b) < 4096 || !bytes.HasPrefix(b, []byte("RIFF")) || !strings.Contains(string(b[:16]), "WEBP") {
		t.Fatalf("invalid pr_lastlook_preview.webp header/size (%d bytes)", len(b))
	}
}
