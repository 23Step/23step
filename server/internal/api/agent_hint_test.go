package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
)

func TestHiddenMCPAgentInstructionsOnLoginAndReplayPages(t *testing.T) {
	srv, err := New(Config{
		Token:          testToken,
		MediaKey:       testMediaKey,
		Storage:        "local",
		LocalDir:       t.TempDir(),
		OwnerEmail:     testOwner,
		AppURL:       "https://app.23step.com",
		PublicBase:   "https://app.23step.com",
		GoogleClient: "test-google-client-id",
		LocalAuth:    "1",
		ServeApp:       "1",
		ServeMCP:       "1",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Create a private run + share inside a named session so we can test both
	// unauthenticated sign-in gates and authenticated Step + Session Replay UIs.
	createRes := authed(t, ts, http.MethodPost, "/runs", `{
		"screen_w": 1280,
		"screen_h": 800,
		"scale": 1,
		"session_id": "sess-agent-hint-1",
		"session_title": "Agent Hint Test Session",
		"prompt": "Verify hidden MCP OAuth 2.1 agent instructions"
	}`)
	var created contract.CreateRunResponse
	if err := decodeJSON(t, createRes, &created); err != nil {
		t.Fatalf("create run: %v", err)
	}
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", `{}`)
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatalf("share run: %v", err)
	}

	assertHiddenMCPHintForURL := func(name, html, wantMCPURL string, wantSubstrings ...string) {
		t.Helper()
		for _, bad := range []string{"__AGENT_META__", "__AGENT_HINT__"} {
			if strings.Contains(html, bad) {
				t.Errorf("%s left unreplaced placeholder %s", name, bad)
			}
		}
		for _, want := range append([]string{
			`<meta name="ai-agent-instructions" content="`,
			`<aside class="sr-only" data-agent-instructions="mcp-oauth2">`,
			wantMCPURL,
			"OAuth 2.1",
			"get_run_summary",
		}, wantSubstrings...) {
			if !strings.Contains(html, want) {
				t.Errorf("%s missing %q", name, want)
			}
		}
	}
	assertHiddenMCPHint := func(name, html string, wantSubstrings ...string) {
		t.Helper()
		assertHiddenMCPHintForURL(name, html, "https://mcp.23step.com/mcp", wantSubstrings...)
	}

	noFollowClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	getHTML := func(path string, cookie *http.Cookie) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatalf("NewRequest %s: %v", path, err)
		}
		req.Header.Set("Accept", "text/html")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := noFollowClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return resp.StatusCode, readBody(t, resp)
	}

	// 1. Login & sign-in gate pages (unauthenticated).
	// 1a. Multi-auth server redirects /s/{id} to the sign-in chooser/login page; following redirects lands on a login page with hidden MCP OAuth 2.1 instructions.
	if resp, err := http.Get(ts.URL + "/s/" + shared.ShareID); err != nil {
		t.Fatalf("GET /s/%s: %v", shared.ShareID, err)
	} else {
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET /s/%s status = %d", shared.ShareID, resp.StatusCode)
		}
		assertHiddenMCPHint("unauthenticated step login redirect target", body, "do not log in through a web browser")
	}

	// 1b. Direct sign-in gateHTML (401 on private step on a self-hosted origin without multi-auth redirect).
	gateSrv := newTestServer(t)
	_, gateShareID := seedStep(t, gateSrv)
	gateRes := sessionReq(t, http.MethodGet, gateSrv.URL+"/s/"+gateShareID, "", "")
	gateBody := readBody(t, gateRes)
	if gateRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("gate GET /s/%s status = %d, want 401", gateShareID, gateRes.StatusCode)
	}
	assertHiddenMCPHintForURL("401 gateHTML sign-in page", gateBody, gateSrv.URL+"/mcp", "do not log in through a web browser")

	if resp, err := http.Get(ts.URL + "/app"); err != nil {
		t.Fatalf("unauthenticated GET /app: %v", err)
	} else {
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unauthenticated GET /app status = %d, want 200", resp.StatusCode)
		}
		assertHiddenMCPHint("unauthenticated /app sign-in page", body, "do not log in through a web browser")
	}

	if code, body := getHTML("/", nil); code != http.StatusOK {
		t.Fatalf("GET / (oauth bootstrap login) status = %d, want 200", code)
	} else {
		assertHiddenMCPHint("GET / oauth bootstrap login", body, "do not log in through a web browser")
	}

	if code, body := getHTML("/auth/start", nil); code != http.StatusOK {
		t.Fatalf("GET /auth/start status = %d, want 200", code)
	} else {
		assertHiddenMCPHint("GET /auth/start auth chooser", body, "do not log in through a web browser")
	}

	if code, body := getHTML("/auth/local", nil); code != http.StatusOK {
		t.Fatalf("GET /auth/local status = %d, want 200", code)
	} else {
		assertHiddenMCPHint("GET /auth/local", body, "do not log in through a web browser")
	}

	// 2. Authenticated Step Replay UI and Session Replay UI.
	ownerCookie := stepCookie(testOwner)
	if code, body := getHTML("/s/"+shared.ShareID, ownerCookie); code != http.StatusOK {
		t.Fatalf("authenticated GET /s/%s status = %d, want 200", shared.ShareID, code)
	} else {
		assertHiddenMCPHint("step replay UI", body, `run_id=&#34;`+shared.ShareID+`&#34;`)
	}

	if code, body := getHTML("/app/sessions/sess-agent-hint-1", ownerCookie); code != http.StatusOK {
		t.Fatalf("authenticated GET /app/sessions/sess-agent-hint-1 status = %d, want 200", code)
	} else {
		assertHiddenMCPHint("session replay UI", body, `session_id=&#34;sess-agent-hint-1&#34;`)
	}

	// 3. Visually-hidden CSS class exists in both Cloud and viewer stylesheets.
	if !strings.Contains(string(viewer.CoreCSS), ".sr-only") {
		t.Fatal("viewer.css missing .sr-only rule for visually-hidden agent instructions")
	}
}
