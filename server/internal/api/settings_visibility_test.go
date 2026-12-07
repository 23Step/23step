package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestDefaultVisibilitySetting(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	ownerPage := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testOwner)
	ownerHTML := readBody(t, ownerPage)
	if ownerPage.StatusCode != http.StatusOK || !strings.Contains(ownerHTML, `name="default_visibility"`) || !strings.Contains(ownerHTML, `<option value="private" selected>`) {
		t.Fatalf("owner settings page unexpected: %d", ownerPage.StatusCode)
	}

	memberPage := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testMember)
	memberHTML := readBody(t, memberPage)
	if memberPage.StatusCode != http.StatusOK || strings.Contains(memberHTML, `name="default_visibility"`) || !strings.Contains(memberHTML, "Only an org owner can change this") {
		t.Fatalf("member settings page unexpected: %d", memberPage.StatusCode)
	}

	memberSave := postSettings(t, ts, srv, testMember, map[string]any{"default_visibility": contract.VisTeam})
	if memberSave.StatusCode != http.StatusForbidden {
		t.Fatalf("member save %d", memberSave.StatusCode)
	}

	badSave := postSettings(t, ts, srv, testOwner, map[string]any{"default_visibility": contract.VisPublic})
	if badSave.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad default visibility %d", badSave.StatusCode)
	}

	teamSave := postSettings(t, ts, srv, testOwner, map[string]any{"default_visibility": contract.VisTeam})
	teamBody := readBody(t, teamSave)
	if teamSave.StatusCode != http.StatusOK || !strings.Contains(teamBody, `"default_visibility":"team"`) {
		t.Fatalf("team save %d %s", teamSave.StatusCode, teamBody)
	}

	updatedPage := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testOwner)
	updatedHTML := readBody(t, updatedPage)
	if !strings.Contains(updatedHTML, `<option value="team" selected>`) {
		t.Fatal("settings page did not show team selected")
	}

	runRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Team default run"}`)
	if runRes.StatusCode != http.StatusCreated {
		t.Fatalf("create run %d %s", runRes.StatusCode, readBody(t, runRes))
	}
	var created contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, runRes)), &created); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := srv.accounts.GetRun(ctx, owner, created.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Visibility != contract.VisTeam {
		t.Fatalf("new run visibility = %q, want %q", meta.Visibility, contract.VisTeam)
	}

	// Org-only member cannot open a team-scoped run until designated into a team,
	// whereas setting default visibility to org shares with everyone on the subscription.
	orgOnlyStep := sessionReq(t, http.MethodGet, ts.URL+"/s/"+meta.ShareID, "", testMember)
	orgOnlyStep.Body.Close()
	if orgOnlyStep.StatusCode != http.StatusForbidden {
		t.Fatalf("org-only member on team step %d", orgOnlyStep.StatusCode)
	}
	tm, err := srv.accounts.CreateTeam(ctx, owner, "Platform")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, owner, tm.ID, testOwner); err != nil {
		t.Fatal(err)
	}
	if err := srv.accounts.AddTeamMember(ctx, owner, tm.ID, testMember); err != nil {
		t.Fatal(err)
	}
	memberStep := sessionReq(t, http.MethodGet, ts.URL+"/s/"+meta.ShareID, "", testMember)
	memberStep.Body.Close()
	if memberStep.StatusCode != http.StatusOK {
		t.Fatalf("team member open step %d", memberStep.StatusCode)
	}

	// Switch back to private via HTML form submission.
	form := url.Values{
		"csrf":               {srv.csrfToken(testOwner)},
		"default_visibility": {contract.VisPrivate},
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/app/settings", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(stepCookie(testOwner))
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	formRes, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if formRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("form save %d", formRes.StatusCode)
	}

	privRunRes := authed(t, ts, http.MethodPost, "/runs", `{"screen_w":1280,"screen_h":720,"scale":1,"run_name":"Private default run"}`)
	if privRunRes.StatusCode != http.StatusCreated {
		t.Fatalf("create private run %d", privRunRes.StatusCode)
	}
	var privCreated contract.CreateRunResponse
	if err := json.Unmarshal([]byte(readBody(t, privRunRes)), &privCreated); err != nil {
		t.Fatal(err)
	}
	privMeta, err := srv.accounts.GetRun(ctx, owner, privCreated.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if privMeta.Visibility != contract.VisPrivate {
		t.Fatalf("new run visibility after reset = %q, want %q", privMeta.Visibility, contract.VisPrivate)
	}
}

func TestRedactPIISettingAndConsistency(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	// Default: redact_pii is enabled on /app/settings.
	ownerPage := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testOwner)
	ownerHTML := readBody(t, ownerPage)
	if ownerPage.StatusCode != http.StatusOK || !strings.Contains(ownerHTML, `name="redact_pii"`) || !strings.Contains(ownerHTML, `id="pref-redact-pii" type="checkbox" name="redact_pii" value="1" checked`) {
		t.Fatalf("owner settings page missing checked redact_pii toggle: %d", ownerPage.StatusCode)
	}

	memberPage := sessionReq(t, http.MethodGet, ts.URL+"/app/settings", "", testMember)
	memberHTML := readBody(t, memberPage)
	if memberPage.StatusCode != http.StatusOK || strings.Contains(memberHTML, `name="redact_pii"`) || !strings.Contains(memberHTML, "PII redaction is currently enabled") {
		t.Fatalf("member settings page unexpected: %d", memberPage.StatusCode)
	}

	// Non-owner cannot change redact_pii.
	memberSave := postSettings(t, ts, srv, testMember, map[string]any{"redact_pii": false})
	if memberSave.StatusCode != http.StatusForbidden {
		t.Fatalf("member save %d", memberSave.StatusCode)
	}

	ctx := context.Background()
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}

	// With default ON: both Step Context (runs.prompt) and user_prompt trace event redact the email.
	otelOn := `{"resourceSpans":[{"resource":{"attributes":[{"key":"gen_ai.conversation.id","value":{"stringValue":"sess-pii-on"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"UserPromptSubmit","startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000000100000000","attributes":[{"key":"gen_ai.client.hook.event","value":{"stringValue":"UserPromptSubmit"}},{"key":"gen_ai.input.messages","value":{"stringValue":"check my ada@example.com email"}}]}]}]}]}`
	resOn := authed(t, ts, http.MethodPost, "/v1/traces", otelOn)
	if resOn.StatusCode != http.StatusOK {
		t.Fatalf("otel on %d %s", resOn.StatusCode, readBody(t, resOn))
	}
	runIDOn := resOn.Header.Get("X-Step23-Run-Id")
	resOn.Body.Close()
	metaOn, err := srv.accounts.GetRun(ctx, owner, runIDOn)
	if err != nil {
		t.Fatal(err)
	}
	if metaOn.Prompt != "check my [redacted] email" || !metaOn.PromptRedacted {
		t.Fatalf("default redact_pii=true prompt = %q (redacted=%v)", metaOn.Prompt, metaOn.PromptRedacted)
	}
	tracesOn, err := srv.accounts.ListTraceEvents(ctx, owner.OrgID, runIDOn)
	if err != nil || len(tracesOn) != 1 || tracesOn[0].Text != "check my [redacted] email" || !tracesOn[0].Redacted {
		t.Fatalf("default redact_pii=true trace = %+v %v", tracesOn, err)
	}

	// Owner opts out via JSON.
	offSave := postSettings(t, ts, srv, testOwner, map[string]any{"redact_pii": false})
	offBody := readBody(t, offSave)
	if offSave.StatusCode != http.StatusOK || !strings.Contains(offBody, `"redact_pii":false`) {
		t.Fatalf("off save %d %s", offSave.StatusCode, offBody)
	}

	// With opt-out: email is preserved in both Step Context and trace events, while secrets are still redacted.
	otelOff := `{"resourceSpans":[{"resource":{"attributes":[{"key":"gen_ai.conversation.id","value":{"stringValue":"sess-pii-off"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"1112131415161718","name":"UserPromptSubmit","startTimeUnixNano":"1700000001000000000","endTimeUnixNano":"1700000001100000000","attributes":[{"key":"gen_ai.client.hook.event","value":{"stringValue":"UserPromptSubmit"}},{"key":"gen_ai.input.messages","value":{"stringValue":"check my ada@example.com email with sk_live_7f3a91c0example"}}]}]}]}]}`
	resOff := authed(t, ts, http.MethodPost, "/v1/traces", otelOff)
	if resOff.StatusCode != http.StatusOK {
		t.Fatalf("otel off %d %s", resOff.StatusCode, readBody(t, resOff))
	}
	runIDOff := resOff.Header.Get("X-Step23-Run-Id")
	resOff.Body.Close()
	metaOff, err := srv.accounts.GetRun(ctx, owner, runIDOff)
	if err != nil {
		t.Fatal(err)
	}
	if metaOff.Prompt != "check my ada@example.com email with [redacted]" || !metaOff.PromptRedacted {
		t.Fatalf("opt-out prompt = %q (redacted=%v)", metaOff.Prompt, metaOff.PromptRedacted)
	}
	tracesOff, err := srv.accounts.ListTraceEvents(ctx, owner.OrgID, runIDOff)
	if err != nil || len(tracesOff) != 1 || tracesOff[0].Text != "check my ada@example.com email with [redacted]" || !tracesOff[0].Redacted {
		t.Fatalf("opt-out trace = %+v %v", tracesOff, err)
	}

	// Owner turns it back on via HTML form submission.
	form := url.Values{
		"csrf":       {srv.csrfToken(testOwner)},
		"action":     {"privacy"},
		"redact_pii": {"1"},
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/app/settings", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(stepCookie(testOwner))
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	formRes, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	formRes.Body.Close()
	if formRes.StatusCode != http.StatusSeeOther {
		t.Fatalf("form save %d", formRes.StatusCode)
	}
	if !srv.accounts.OrgRedactPII(ctx, owner.OrgID) {
		t.Fatal("expected redact_pii=true after form re-enable")
	}
}
