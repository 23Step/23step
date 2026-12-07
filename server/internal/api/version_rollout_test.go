package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestFooterVersionEnvBadge(t *testing.T) {
	for _, tc := range []struct {
		env     string
		pubURL  string
		serveMC string
		wantVer string
		wantEnv bool
	}{
		{
			env:     "dev",
			pubURL:  "https://dev.23step.com",
			serveMC: "1",
			wantVer: "v0.2.0+111aaaa",
			wantEnv: true,
		},
		{
			env:     "staging",
			pubURL:  "https://staging.23step.com",
			serveMC: "1",
			wantVer: "v0.2.0+222bbbb",
			wantEnv: true,
		},
		{
			env:     "prod",
			pubURL:  "https://app.23step.com",
			serveMC: "0",
			wantVer: "v0.2.0+333cccc",
			wantEnv: false,
		},
	} {
		t.Run(tc.env, func(t *testing.T) {
			parts := strings.SplitN(strings.TrimPrefix(tc.wantVer, "v"), "+", 2)
			commit := parts[1]
			ts := newStoppedServer(t, Config{
				Token:       testToken,
				MediaKey:    testMediaKey,
				Storage:     "local",
				LocalDir:    t.TempDir(),
				OwnerEmail:  "konradjanica@23step.com",
				PublicBase:  tc.pubURL,
				AppURL:      tc.pubURL,
				ServeApp:    "1",
				ServeMCP:    tc.serveMC,
				AppVersion:  strings.TrimPrefix(tc.wantVer, "v"),
				AppCommit:   commit,
				AppBuiltAt:  "2026-11-26T17:00:00Z",
				Environment: tc.env,
			})

			// 1. Check /health metadata.
			hRes, err := http.Get(ts.URL + "/health")
			if err != nil {
				t.Fatal(err)
			}
			var health map[string]any
			if err := decodeJSON(t, hRes, &health); err != nil {
				t.Fatal(err)
			}
			if health["ok"] != true || health["version"] != tc.wantVer || health["commit"] != commit || health["env"] != tc.env || health["built_at"] != "2026-11-26T17:00:00Z" {
				t.Fatalf("unexpected /health payload: %+v", health)
			}

			// 2. Create a shared step so we also test /s/<share>.
			createRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":800,"scale":1,"run_name":"footer-check"}`)
			var created contract.CreateRunResponse
			if err := decodeJSON(t, createRes, &created); err != nil {
				t.Fatal(err)
			}
			shareRes := authed(t, ts, http.MethodPost, "/runs/"+created.RunID+"/share", "{}")
			var shared contract.ShareResponse
			if err := decodeJSON(t, shareRes, &shared); err != nil {
				t.Fatal(err)
			}

			// 3. Every HTML page renders the footer with the exact version.
			for _, route := range []string{
				"/app/steps",
				"/app/dashboard",
				"/app/settings",
				"/app/account",
				"/app/billing",
				"/app/admin",
				"/s/" + shared.ShareID,
			} {
				res := sessionReq(t, http.MethodGet, ts.URL+route, "", "konradjanica@23step.com")
				body := readBody(t, res)
				if res.StatusCode != http.StatusOK {
					t.Fatalf("GET %s status = %d", route, res.StatusCode)
				}
				wantAttr := fmt.Sprintf(`data-app-version=%q`, tc.wantVer)
				if !strings.Contains(body, `class="site-footer"`) || !strings.Contains(body, wantAttr) || !strings.Contains(body, `<code class="site-footer-ver">`+tc.wantVer+`</code>`) || !strings.Contains(body, `href="mailto:support@23step.com">support@23step.com</a>`) {
					t.Fatalf("GET %s missing footer version %s or support email", route, tc.wantVer)
				}
				envBadge := `<span class="badge site-footer-env">` + tc.env + `</span>`
				if tc.wantEnv && !strings.Contains(body, envBadge) {
					t.Fatalf("GET %s missing preprod env badge %q", route, tc.env)
				}
				if !tc.wantEnv && strings.Contains(body, `class="badge site-footer-env"`) {
					t.Fatalf("GET %s should not show preprod badge on prod", route)
				}
			}
		})
	}
}

func TestGradualRolloutStickyVersionAndPerspectiveRouting(t *testing.T) {
	sharedDir := t.TempDir()
	distDir := t.TempDir()
	sharedSessionSecret := "shared-rollout-session-secret-0123456789"

	// Find two emails in different deterministic rollout cohorts for rev-bbbb222 at 50%.
	var baseUser, targetUser string
	for i := 0; i < 200 && (baseUser == "" || targetUser == ""); i++ {
		candidate := fmt.Sprintf("member%d@customer.example", i)
		got := cohortRevision(candidate, "rev-bbbb222", "rev-aaaa111", 50)
		if got == "rev-aaaa111" && baseUser == "" {
			baseUser = candidate
		} else if got == "rev-bbbb222" && targetUser == "" {
			targetUser = candidate
		}
	}
	if baseUser == "" || targetUser == "" {
		t.Fatalf("failed to find base/target cohort test users: base=%q target=%q", baseUser, targetUser)
	}

	adminEmail := "konradjanica@23step.com"
	teamCSV := baseUser + "," + targetUser

	srvV1, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		SessionSecret: sharedSessionSecret,
		Storage:       "local",
		LocalDir:      sharedDir,
		OwnerEmail:    adminEmail,
		Team:          teamCSV,
		AppURL:        "https://app.23step.com",
		ServeApp:      "1",
		AppVersion:    "0.2.0+aaaa111",
		AppCommit:     "aaaa111",
		RevisionTag:   "rev-aaaa111",
		Environment:   "prod",
		DistDir:       distDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srvV1.Close() })
	tsV1 := httptest.NewServer(srvV1.Handler())
	t.Cleanup(tsV1.Close)

	srvV2, err := New(Config{
		Token:         testToken,
		MediaKey:      testMediaKey,
		SessionSecret: sharedSessionSecret,
		Storage:       "local",
		LocalDir:      sharedDir,
		OwnerEmail:    adminEmail,
		Team:          teamCSV,
		AppURL:        "https://app.23step.com",
		ServeApp:      "1",
		AppVersion:    "0.2.0+bbbb222",
		AppCommit:     "bbbb222",
		RevisionTag:   "rev-bbbb222",
		Environment:   "prod",
		DistDir:       distDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srvV2.Close() })
	tsV2 := httptest.NewServer(srvV2.Handler())
	t.Cleanup(tsV2.Close)

	revMap := fmt.Sprintf("rev-aaaa111=%s,rev-bbbb222=%s", tsV1.URL, tsV2.URL)
	for _, s := range []*Server{srvV1, srvV2} {
		s.revisionURLs = parseRevisionURLs(revMap)
	}
	publishRollout(t, distDir, `{"base":"rev-aaaa111","target":"rev-bbbb222","pct":50}`, srvV1, srvV2)

	sendWithCookie := func(targetServerURL string, cookies []*http.Cookie, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, targetServerURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "app.23step.com"
		req.Header.Set("Accept", "text/html")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		client := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(t, resp)
	}

	cookieFor := func(srv *Server, email string) *http.Cookie {
		return &http.Cookie{
			Name:  sessionCookie,
			Value: signSession(srv.sessionKey(), email, time.Now().Add(time.Hour)),
		}
	}

	// 1. Sticky cohort during gradual rollout:
	// Even when baseUser hits tsV2 (v0.2.0+bbbb222), they consistently get v0.2.0+aaaa111!
	code, baseBody := sendWithCookie(tsV2.URL, []*http.Cookie{cookieFor(srvV2, baseUser)}, "/app/steps")
	if code != http.StatusOK || !strings.Contains(baseBody, `data-app-version="v0.2.0+aaaa111"`) {
		t.Fatalf("baseUser hitting tsV2 got code=%d, expected v0.2.0+aaaa111 footer:\n%s", code, baseBody)
	}

	// Even when targetUser hits tsV1 (v0.2.0+aaaa111), they consistently get v0.2.0+bbbb222!
	code, targetBody := sendWithCookie(tsV1.URL, []*http.Cookie{cookieFor(srvV1, targetUser)}, "/app/steps")
	if code != http.StatusOK || !strings.Contains(targetBody, `data-app-version="v0.2.0+bbbb222"`) {
		t.Fatalf("targetUser hitting tsV1 got code=%d, expected v0.2.0+bbbb222 footer:\n%s", code, targetBody)
	}

	// Verify both members' versions were recorded in DB.
	baseInfo, err := srvV2.accounts.MemberAppVersion(context.Background(), baseUser, tenant.SeedOrgID)
	if err != nil || baseInfo.Version != "v0.2.0+aaaa111" || baseInfo.Revision != "rev-aaaa111" {
		t.Fatalf("recorded baseUser version = %+v, err=%v", baseInfo, err)
	}
	targetInfo, err := srvV2.accounts.MemberAppVersion(context.Background(), targetUser, tenant.SeedOrgID)
	if err != nil || targetInfo.Version != "v0.2.0+bbbb222" || targetInfo.Revision != "rev-bbbb222" {
		t.Fatalf("recorded targetUser version = %+v, err=%v", targetInfo, err)
	}

	// 2. Simulate rollout completing (state cleared, 100% traffic on tsV2), while rev-aaaa111 remains reachable.
	// baseUser is still recorded on v0.2.0+aaaa111 because they haven't reloaded yet.
	// Admin opens Perspective view for baseUser on tsV2 -> MUST load baseUser's version (v0.2.0+aaaa111)!
	publishRollout(t, distDir, `{}`, srvV1, srvV2)

	adminCookie := cookieFor(srvV2, adminEmail)
	perspBaseCookie := &http.Cookie{
		Name:  perspectiveCookie,
		Value: signPerspective(srvV2.sessionKey(), adminEmail, baseUser, tenant.SeedOrgID, time.Now().Add(time.Hour)),
	}
	code, perspBaseHTML := sendWithCookie(tsV2.URL, []*http.Cookie{adminCookie, perspBaseCookie}, "/app/steps")
	if code != http.StatusOK {
		t.Fatalf("perspective baseUser status = %d", code)
	}
	if !strings.Contains(perspBaseHTML, `data-app-version="v0.2.0+aaaa111"`) {
		t.Fatalf("Perspective for baseUser on tsV2 did not load v0.2.0+aaaa111:\n%s", perspBaseHTML)
	}
	if !strings.Contains(perspBaseHTML, "Viewing as <strong>"+baseUser+"</strong>") {
		t.Fatalf("Perspective banner missing for baseUser")
	}

	// Admin opens Perspective view for targetUser on tsV1 -> MUST load targetUser's version (v0.2.0+bbbb222)!
	perspTargetCookie := &http.Cookie{
		Name:  perspectiveCookie,
		Value: signPerspective(srvV1.sessionKey(), adminEmail, targetUser, tenant.SeedOrgID, time.Now().Add(time.Hour)),
	}
	code, perspTargetHTML := sendWithCookie(tsV1.URL, []*http.Cookie{adminCookie, perspTargetCookie}, "/app/steps")
	if code != http.StatusOK || !strings.Contains(perspTargetHTML, `data-app-version="v0.2.0+bbbb222"`) {
		t.Fatalf("Perspective for targetUser on tsV1 did not load v0.2.0+bbbb222 (status=%d)", code)
	}

	// 3. /app/admin itself is NEVER proxied away and displays both members' recorded versions!
	code, adminHTML := sendWithCookie(tsV2.URL, []*http.Cookie{adminCookie, perspBaseCookie}, "/app/admin?tab=orgs&org="+tenant.SeedOrgID)
	if code != http.StatusOK {
		t.Fatalf("GET /app/admin status = %d", code)
	}
	if !strings.Contains(adminHTML, `data-app-version="v0.2.0+bbbb222"`) {
		t.Fatalf("/app/admin on tsV2 should render tsV2's own version")
	}
	if (!strings.Contains(adminHTML, "v0.2.0+aaaa111") && !strings.Contains(adminHTML, "v0.2.0&#43;aaaa111")) ||
		(!strings.Contains(adminHTML, "v0.2.0+bbbb222") && !strings.Contains(adminHTML, "v0.2.0&#43;bbbb222")) {
		idx := strings.Index(adminHTML, "Members (")
		snippet := adminHTML
		if idx >= 0 && idx+1500 < len(adminHTML) {
			snippet = adminHTML[idx : idx+1500]
		} else if idx >= 0 {
			snippet = adminHTML[idx:]
		}
		t.Fatalf("/app/admin members table missing recorded member versions:\n%s", snippet)
	}
	var unused json.RawMessage
	_ = unused
}
