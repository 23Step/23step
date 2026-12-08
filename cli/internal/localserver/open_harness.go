package localserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

const macActivateHandlerJXA = `ObjC.import("AppKit");
function run(argv) {
  var raw = argv && argv[0] ? String(argv[0]) : "";
  if (!raw) return "";
  var ws = $.NSWorkspace.sharedWorkspace;
  var nsUrl = $.NSURL.URLWithString(raw);
  if (!nsUrl || nsUrl.isNil()) return "";
  var appUrl = ws.URLForApplicationToOpenURL(nsUrl);
  if (!appUrl || appUrl.isNil()) return "";
  var bundle = $.NSBundle.bundleWithURL(appUrl);
  var bid = bundle && !bundle.isNil() ? ObjC.unwrap(bundle.bundleIdentifier) : "";
  var appPath = ObjC.unwrap(appUrl.path) || "";
  if (bid) {
    var running = $.NSRunningApplication.runningApplicationsWithBundleIdentifier(bid);
    var count = running ? Number(running.count) : 0;
    for (var i = 0; i < count; i++) {
      var ra = running.objectAtIndex(i);
      if (ra && !ra.isNil()) {
        ra.unhide;
        ra.activateWithOptions($.NSApplicationActivateIgnoringOtherApps);
      }
    }
  }
  return JSON.stringify({ bundleId: bid || "", appPath: appPath || "" });
}`

func isLoopbackRemoteAddr(remoteAddr string) bool {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return false
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isLoopbackHostHeader(rawHost string) bool {
	raw := strings.TrimSpace(rawHost)
	if raw == "" {
		return false
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isSameOriginLocalRequest(r *http.Request) bool {
	if !isLoopbackHostHeader(r.Host) {
		return false
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}
	if orig := strings.TrimSpace(r.Header.Get("Origin")); orig != "" {
		u, err := url.Parse(orig)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return false
		}
		if !strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) || !isLoopbackHostHeader(u.Host) {
			return false
		}
	}
	return true
}

func (s *Server) handlePostOpenHarness(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSONErr(w, http.StatusForbidden, "open-harness is only available from loopback")
		return
	}
	if !isSameOriginLocalRequest(r) {
		writeJSONErr(w, http.StatusForbidden, "cross-origin open-harness request rejected")
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&body); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	safeURL := contract.IsAllowedHarnessURL(body.URL)
	if safeURL == "" {
		writeJSONErr(w, http.StatusBadRequest, "unsupported or unsafe harness URL")
		return
	}
	opener := s.openHarnessURL
	if opener == nil {
		opener = openLocalHarnessURL
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := opener(ctx, safeURL); err != nil {
		writeJSONErr(w, http.StatusBadGateway, "failed to launch harness")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": safeURL})
}

func isSafeMacAppPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 512 || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || !strings.HasSuffix(strings.ToLower(s), ".app") {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return s
}

func isSafeMacBundleID(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) < 2 || len(s) > 200 {
		return ""
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
		default:
			return ""
		}
	}
	return s
}

func openLocalHarnessURL(ctx context.Context, safeURL string) error {
	switch runtime.GOOS {
	case "darwin":
		if err := exec.CommandContext(ctx, "/usr/bin/open", safeURL).Run(); err != nil {
			return err
		}
		// Give the harness a brief moment to select the target workspace/thread window,
		// then explicitly activate the LaunchServices handler app so macOS Mission Control
		// switches Desktops / Full-Screen Spaces to that window.
		select {
		case <-time.After(120 * time.Millisecond):
		case <-ctx.Done():
			return nil
		}
		out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", macActivateHandlerJXA, safeURL).Output()
		if err == nil && len(out) > 0 {
			var info struct {
				BundleID string `json:"bundleId"`
				AppPath  string `json:"appPath"`
			}
			if json.Unmarshal(out, &info) == nil {
				appPath := isSafeMacAppPath(info.AppPath)
				bundleID := isSafeMacBundleID(info.BundleID)
				if appPath != "" {
					if err := exec.CommandContext(ctx, "/usr/bin/open", "-a", appPath).Run(); err != nil && bundleID != "" {
						_ = exec.CommandContext(ctx, "/usr/bin/open", "-b", bundleID).Run()
					}
				} else if bundleID != "" {
					_ = exec.CommandContext(ctx, "/usr/bin/open", "-b", bundleID).Run()
				}
			}
		}
		return nil
	case "linux":
		return exec.CommandContext(ctx, "xdg-open", safeURL).Start()
	case "windows":
		return exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", safeURL).Start()
	default:
		return errors.New("unsupported platform")
	}
}

// refineLocalHarnessLink inspects local Antigravity conversation stores
// (~/.gemini/antigravity, ~/.gemini/antigravity-ide, ~/.gemini/antigravity-cli)
// when serving from the user's own machine so App, IDE, and CLI sessions route
// to the exact store where the conversation lives — and only CLI conversations
// expose `agy --conversation <id>`.
func refineLocalHarnessLink(link contract.LiveHarnessLink, convID, workspace string) contract.LiveHarnessLink {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return link
	}
	return refineLocalHarnessLinkInHome(link, convID, workspace, home)
}

func refineLocalHarnessLinkInHome(link contract.LiveHarnessLink, convID, workspace, home string) contract.LiveHarnessLink {
	if link.ID != "antigravity" || link.Scope != "local" || home == "" {
		return link
	}
	cid := strings.TrimSpace(convID)
	if len(cid) < 3 || len(cid) > 128 || strings.Contains(cid, "..") || strings.ContainsAny(cid, `/\`) {
		return link
	}
	inApp := antigravityConvExists(home, "antigravity", cid)
	inIDE := antigravityConvExists(home, "antigravity-ide", cid)
	inCLI := antigravityConvExists(home, "antigravity-cli", cid)
	if inApp && !inIDE {
		app := contract.ResolveLiveHarnessLink("antigravity-app", "", cid, workspace, true)
		link.Label = app.Label
		if app.URL != "" {
			link.URL = app.URL
		}
		link.CLI = ""
	} else if inIDE && !inApp {
		ide := contract.ResolveLiveHarnessLink("antigravity-ide", "", cid, workspace, true)
		link.Label = ide.Label
		if ide.URL != "" {
			link.URL = ide.URL
		}
		link.CLI = ""
	} else if inCLI && !inApp && !inIDE {
		cli := contract.ResolveLiveHarnessLink("antigravity-cli", "", cid, workspace, true)
		link.Label = cli.Label
		link.URL = ""
		link.CLI = cli.CLI
	}
	return link
}

func antigravityConvExists(home, root, cid string) bool {
	base := filepath.Join(home, ".gemini", root)
	return dirExists(filepath.Join(base, "brain", cid)) ||
		fileExists(filepath.Join(base, "conversations", cid+".db"))
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}
