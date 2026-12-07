package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

func TestPromptChainRedactionCapAndOrgBoundary(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()

	firstBody := `{"screen_w":40,"screen_h":20,"scale":1,"session_id":"conv-1","prompt":"email ada@example.com about st_live_7f3a91c0example\nkeep this line"}`
	first := postJSON(t, ts, http.MethodPost, "/runs", firstBody, testToken)
	firstRaw := readBody(t, first)
	if first.StatusCode != http.StatusCreated {
		t.Fatalf("first %d %s", first.StatusCode, firstRaw)
	}
	var created contract.CreateRunResponse
	if err := json.Unmarshal([]byte(firstRaw), &created); err != nil {
		t.Fatal(err)
	}
	owner, err := srv.accounts.PrincipalForEmail(ctx, testOwner)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := srv.accounts.GetRun(ctx, owner, created.RunID)
	if err != nil || !stored.PromptRedacted || strings.Contains(stored.Prompt, "ada@") || strings.Contains(stored.Prompt, "st_live") || !strings.Contains(stored.Prompt, "\n") {
		t.Fatalf("stored prompt %+v %v", stored, err)
	}

	long := strings.Repeat("c", contract.MaxPromptBytes+40)
	secondBody, _ := json.Marshal(map[string]any{
		"screen_w": 40, "screen_h": 20, "scale": 1, "session_id": "conv-1", "prompt": long,
	})
	second := postJSON(t, ts, http.MethodPost, "/runs", string(secondBody), testToken)
	secondRaw := readBody(t, second)
	if second.StatusCode != http.StatusCreated {
		t.Fatalf("second %d %s", second.StatusCode, secondRaw)
	}
	var mid contract.CreateRunResponse
	if err := json.Unmarshal([]byte(secondRaw), &mid); err != nil {
		t.Fatal(err)
	}
	midRun, err := srv.accounts.GetRun(ctx, owner, mid.RunID)
	if err != nil || !midRun.PromptTruncated || len(midRun.Prompt) > contract.MaxPromptBytes || midRun.PreviousRunID != created.RunID {
		t.Fatalf("middle %+v %v", midRun, err)
	}

	third := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":40,"screen_h":20,"scale":1,"session_id":"conv-1","prompt":"third prompt"}`, testToken)
	thirdRaw := readBody(t, third)
	if third.StatusCode != http.StatusCreated {
		t.Fatalf("third %d %s", third.StatusCode, thirdRaw)
	}
	var last contract.CreateRunResponse
	if err := json.Unmarshal([]byte(thirdRaw), &last); err != nil {
		t.Fatal(err)
	}
	shareRes := postJSON(t, ts, http.MethodPost, "/runs/"+mid.RunID+"/share", `{}`, testToken)
	shareRaw := readBody(t, shareRes)
	var share contract.ShareResponse
	if err := json.Unmarshal([]byte(shareRaw), &share); err != nil || (shareRes.StatusCode != http.StatusOK && shareRes.StatusCode != http.StatusCreated) {
		t.Fatalf("share %d %s %v", shareRes.StatusCode, shareRaw, err)
	}
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".json", "", testOwner)
	docBody := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK || !strings.Contains(docBody, `"previous_step_id":"`+created.RunID+`"`) || !strings.Contains(docBody, `"next_step_id":"`+last.RunID+`"`) || !strings.Contains(docBody, `"session_id":"conv-1"`) {
		t.Fatalf("chain doc %d %s", docRes.StatusCode, docBody)
	}
	md := sessionReq(t, http.MethodGet, ts.URL+"/s/"+share.ShareID+".md", "", testOwner)
	mdBody := readBody(t, md)
	if !strings.Contains(mdBody, "## Prompt") || !strings.Contains(mdBody, "## Session") || !strings.Contains(mdBody, created.RunID) {
		t.Fatalf("markdown %s", mdBody)
	}
	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	pageBody := readBody(t, page)
	if !strings.Contains(pageBody, "third prompt") || !strings.Contains(pageBody, "email [redacted] about [redacted]") {
		t.Fatalf("list titles missing prompts %s", pageBody)
	}

	member, err := srv.accounts.PrincipalForEmail(ctx, testMember)
	if err != nil {
		t.Fatal(err)
	}
	memberKey, _, err := srv.accounts.CreateKey(ctx, member, "member", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	sameOrg := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":40,"screen_h":20,"scale":1,"session_id":"conv-1","previous_step":"`+created.RunID+`","prompt":"nope"}`, memberKey)
	sameOrgRaw := readBody(t, sameOrg)
	if sameOrg.StatusCode != http.StatusBadRequest || !strings.Contains(sameOrgRaw, "another owner") {
		t.Fatalf("same org %d %s", sameOrg.StatusCode, sameOrgRaw)
	}

	outsider, err := srv.accounts.EnsureUserOrg(ctx, "prompt-outsider@example.com")
	if err != nil {
		t.Fatal(err)
	}
	outKey, _, err := srv.accounts.CreateKey(ctx, outsider, "writer", []string{tenant.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	other := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":40,"screen_h":20,"scale":1,"previous_step":"`+created.RunID+`","prompt":"cross"}`, outKey)
	otherRaw := readBody(t, other)
	if other.StatusCode != http.StatusBadRequest || !strings.Contains(otherRaw, "not in this org") {
		t.Fatalf("cross org %d %s", other.StatusCode, otherRaw)
	}
}

func TestOrgKeySeesPromptChain(t *testing.T) {
	dir := t.TempDir()
	srv, err := New(Config{Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: dir, OwnerEmail: testOwner, Team: testMember})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })
	ctx := context.Background()
	key, err := srv.accounts.ResolveKey(ctx, testToken)
	if err != nil || key.Email != "" || key.KeyID == "" || key.Session {
		t.Fatalf("imported key principal %+v %v", key, err)
	}

	var ids []string
	for _, prompt := range []string{"first prompt", "second prompt", "third prompt"} {
		res := postJSON(t, ts, http.MethodPost, "/runs", `{"screen_w":20,"screen_h":20,"scale":1,"session_id":"agent-session","prompt":"`+prompt+`"}`, testToken)
		raw := readBody(t, res)
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("create %d %s", res.StatusCode, raw)
		}
		var created contract.CreateRunResponse
		if err := json.Unmarshal([]byte(raw), &created); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, created.RunID)
	}
	shareRes := postJSON(t, ts, http.MethodPost, "/runs/"+ids[1]+"/share", `{}`, testToken)
	shareRaw := readBody(t, shareRes)
	var share contract.ShareResponse
	if err := json.Unmarshal([]byte(shareRaw), &share); err != nil || share.ShareID == "" {
		t.Fatalf("share %d %s", shareRes.StatusCode, shareRaw)
	}

	privateKey := authed(t, ts, http.MethodGet, "/s/"+share.ShareID+".json", "")
	privateBody := readBody(t, privateKey)
	if privateKey.StatusCode == http.StatusOK {
		t.Fatalf("bearer key opened a private step %s", privateBody)
	}

	pub := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+share.ShareID, `{"visibility":"`+contract.VisPublic+`"}`, testOwner)
	pub.Body.Close()
	if pub.StatusCode != http.StatusOK {
		t.Fatalf("publish %d", pub.StatusCode)
	}
	docRes := authed(t, ts, http.MethodGet, "/s/"+share.ShareID+".json", "")
	docBody := readBody(t, docRes)
	if docRes.StatusCode != http.StatusOK || !strings.Contains(docBody, `"prompt":"second prompt"`) || !strings.Contains(docBody, `"previous_step_id":"`+ids[0]+`"`) || !strings.Contains(docBody, `"next_step_id":"`+ids[2]+`"`) || !strings.Contains(docBody, "first prompt") || !strings.Contains(docBody, "third prompt") {
		t.Fatalf("same-org key %d %s", docRes.StatusCode, docBody)
	}

	anon, err := http.Get(ts.URL + "/s/" + share.ShareID + ".json")
	if err != nil {
		t.Fatal(err)
	}
	anonBody := readBody(t, anon)
	if anon.StatusCode != http.StatusOK || strings.Contains(anonBody, ids[0]) || strings.Contains(anonBody, "first prompt") || strings.Contains(anonBody, `"previous_step_id"`) {
		t.Fatalf("anonymous chain %d %s", anon.StatusCode, anonBody)
	}

	outsider, err := srv.accounts.EnsureUserOrg(ctx, "chain-outsider@example.com")
	if err != nil {
		t.Fatal(err)
	}
	outKey, _, err := srv.accounts.CreateKey(ctx, outsider, "reader", []string{tenant.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	cross := bearerGet(t, ts, "/s/"+share.ShareID+".json", outKey)
	crossBody := readBody(t, cross)
	if cross.StatusCode != http.StatusOK || strings.Contains(crossBody, ids[0]) || strings.Contains(crossBody, "first prompt") || strings.Contains(crossBody, `"previous_step_id":"`+ids[0]+`"`) || !strings.Contains(crossBody, `"prompt":"second prompt"`) {
		t.Fatalf("cross-org key %d %s", cross.StatusCode, crossBody)
	}
}

func bearerGet(t *testing.T, ts *httptest.Server, path, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}
