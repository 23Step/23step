//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/server/ee/licensing"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/tenant"
)

const defaultBadgeRelayURL = "https://api.23step.com"

type badgeRelayFields struct {
	badgeRelayURL   string
	badgeRelayKey   string
	badgeRelayHTTP  *http.Client
	badgeRelayCache sync.Map // map[string]string ("kind:share_id" -> cloud relay badge id)
}

func (s *Server) initBadgeRelay(cfg Config) {
	s.badgeRelayURL = strings.TrimRight(strings.TrimSpace(cfg.BadgeRelayURL), "/")
	s.badgeRelayKey = strings.TrimSpace(cfg.BadgeRelayKey)
}

func (s *Server) showBadgeRelayCard() bool {
	return s != nil && s.edition == "cloud"
}

func (s *Server) canMintBadgeRelay(ctx context.Context, p tenant.Principal) bool {
	return s != nil && s.edition == "cloud" && s.eeHas(licensing.FeatureBadgeRelay) &&
		s.accounts != nil && s.accounts.IsEnterpriseOrg(ctx, p.OrgID)
}

func (s *Server) requireEnterpriseRelayOrg(w http.ResponseWriter, r *http.Request, orgID string) bool {
	if !s.eeHas(licensing.FeatureBadgeRelay) {
		s.eeLicenseRequired(w, r, "Cloud Badge Relay")
		return false
	}
	if s.edition != "cloud" {
		writeErr(w, http.StatusForbidden, "relay keys can only be minted on 23step Cloud (Enterprise plan)")
		return false
	}
	if s.accounts == nil || !s.accounts.IsEnterpriseOrg(r.Context(), orgID) {
		if wantsJSON(r) || strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") || r.Header.Get("Authorization") != "" {
			writeErr(w, http.StatusPaymentRequired, "Cloud Badge Relay requires an active 23step Enterprise plan (see https://23step.com/pricing)")
			return false
		}
		s.eeLicenseRequired(w, r, "Cloud Badge Relay")
		return false
	}
	return true
}

type relayBadgePushRequest struct {
	Kind            string `json:"kind"`
	ExternalShareID string `json:"external_share_id"`
	TargetPath      string `json:"target_path"`
	Status          string `json:"status"`
	Verdict         string `json:"verdict,omitempty"`
	Score           int    `json:"score,omitempty"`
	ScoreSet        bool   `json:"score_set,omitempty"`
	PrimaryCount    int    `json:"primary_count,omitempty"`
	SecondaryCount  int    `json:"secondary_count,omitempty"`
	TertiaryCount   int    `json:"tertiary_count,omitempty"`
}

type relayBadgePushResponse struct {
	ID          string `json:"id"`
	BadgeURL    string `json:"badge_url"`
	RedirectURL string `json:"redirect_url"`
	TargetURL   string `json:"target_url"`
}

// ---------- Cloud-side Account UI & API for minting Enterprise sr_ relay keys ----------

func (s *Server) listRelayKeys(w http.ResponseWriter, r *http.Request) {
	if !s.eeHas(licensing.FeatureBadgeRelay) {
		s.eeLicenseRequired(w, r, "Cloud Badge Relay")
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	items, err := s.accounts.ListRelayInstances(r.Context(), p)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"relay_keys": items})
}

func (s *Server) postRelayKey(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !p.CanMintTokens() {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to create badge relay keys")
		return
	}
	if !sameSiteLogout(r) && !wantsJSON(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if !s.requireEnterpriseRelayOrg(w, r, p.OrgID) {
		return
	}

	var name, baseURL string
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	isJSON := strings.Contains(ct, "json") || wantsJSON(r)
	if strings.Contains(ct, "json") {
		var body struct {
			Name    string `json:"name"`
			BaseURL string `json:"base_url"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		name = body.Name
		baseURL = body.BaseURL
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid form")
			return
		}
		name = r.PostFormValue("name")
		baseURL = r.PostFormValue("base_url")
	}

	inst, plain, err := s.accounts.CreateRelayInstance(r.Context(), p, name, baseURL)
	if err != nil {
		if errors.Is(err, tenant.ErrInvalidRelayURL) || errors.Is(err, tenant.ErrRelayLimitExceeded) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	relayBase := strings.TrimRight(s.base(r), "/")
	if isJSON {
		writeJSON(w, http.StatusCreated, map[string]any{
			"id":         inst.ID,
			"name":       inst.Name,
			"base_url":   inst.BaseURL,
			"key":        plain,
			"prefix":     inst.KeyPrefix,
			"last4":      inst.Last4,
			"relay_url":  relayBase,
			"created_at": inst.CreatedAt,
		})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", accountPageCSP())
	_ = createdRelayKeyTmpl.Execute(w, map[string]any{
		"Instance": inst,
		"Key":      plain,
		"RelayURL": relayBase,
		"Header":   s.pageHeader(r, "account"),
	})
}

func (s *Server) updateRelayKeyBaseURL(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !p.CanMintTokens() {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to update relay keys")
		return
	}
	if !sameSiteLogout(r) && !wantsJSON(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	if !s.requireEnterpriseRelayOrg(w, r, p.OrgID) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var baseURL string
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(ct, "json") {
		var body struct {
			BaseURL string `json:"base_url"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		baseURL = body.BaseURL
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		_ = r.ParseForm()
		baseURL = r.PostFormValue("base_url")
	}
	updated, err := s.accounts.UpdateRelayInstanceBaseURL(r.Context(), p, id, baseURL)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay key not found")
			return
		}
		if errors.Is(err, tenant.ErrInvalidRelayURL) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	if wantsJSON(r) || strings.Contains(ct, "json") {
		writeJSON(w, http.StatusOK, updated)
		return
	}
	http.Redirect(w, r, "/app/account#badge-relay", http.StatusSeeOther)
}

func (s *Server) revokeRelayKey(w http.ResponseWriter, r *http.Request) {
	if !s.eeHas(licensing.FeatureBadgeRelay) {
		s.eeLicenseRequired(w, r, "Cloud Badge Relay")
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !p.CanMintTokens() {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to revoke relay keys")
		return
	}
	if !sameSiteLogout(r) && !wantsJSON(r) {
		writeErr(w, http.StatusForbidden, "cross-site request blocked")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.accounts.RevokeRelayInstance(r.Context(), p, id); err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "relay key not found")
			return
		}
		s.fail(w, err)
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "revoked": true})
		return
	}
	http.Redirect(w, r, "/app/account#badge-relay", http.StatusSeeOther)
}

// ---------- Cloud-side Relay Ingest + Public SVG + Enterprise Redirect ----------

func (s *Server) upsertRelayBadge(w http.ResponseWriter, r *http.Request) {
	if !s.eeHas(licensing.FeatureBadgeRelay) {
		s.eeLicenseRequired(w, r, "Cloud Badge Relay")
		return
	}
	auth := r.Header.Get("Authorization")
	if len(auth) <= 7 || !strings.EqualFold(auth[:7], "bearer ") {
		writeErr(w, http.StatusUnauthorized, "bearer relay key required")
		return
	}
	inst, err := s.accounts.ResolveRelayKey(r.Context(), strings.TrimSpace(auth[7:]))
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			writeErr(w, http.StatusUnauthorized, "invalid or revoked relay key")
			return
		}
		s.fail(w, err)
		return
	}
	if s.accounts == nil || !s.accounts.IsEnterpriseOrg(r.Context(), inst.OrgID) {
		writeErr(w, http.StatusPaymentRequired, "Cloud Badge Relay requires an active 23step Enterprise plan (see https://23step.com/pricing)")
		return
	}
	if s.otelLimit != nil && !s.otelLimit.allow("relay:"+inst.ID, time.Now()) {
		writeErr(w, http.StatusTooManyRequests, "relay rate limit exceeded")
		return
	}
	var req relayBadgePushRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	badge, err := s.accounts.UpsertRelayBadge(r.Context(), inst, tenant.RelayBadgeUpsert{
		Kind:            req.Kind,
		ExternalShareID: req.ExternalShareID,
		TargetPath:      req.TargetPath,
		Status:          req.Status,
		Verdict:         req.Verdict,
		Score:           req.Score,
		ScoreSet:        req.ScoreSet,
		PrimaryCount:    req.PrimaryCount,
		SecondaryCount:  req.SecondaryCount,
		TertiaryCount:   req.TertiaryCount,
	})
	if err != nil {
		if errors.Is(err, tenant.ErrInvalidRelayPath) || strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "unsupported") {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	base := strings.TrimRight(s.base(r), "/")
	writeJSON(w, http.StatusOK, relayBadgePushResponse{
		ID:          badge.ID,
		BadgeURL:    base + "/x/" + badge.ID + "/badge.svg",
		RedirectURL: base + "/x/" + badge.ID,
		TargetURL:   inst.BaseURL + badge.TargetPath,
	})
}

// serveRelayedBadgeSVG serves GET /x/{id}/badge.svg for public PR proxies (GitHub Camo, GitLab).
// Always renders canonical server-side SVG from structured zero-PII fields—never raw uploaded XML.
func (s *Server) serveRelayedBadgeSVG(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 64 || s.accounts == nil {
		http.NotFound(w, r)
		return
	}
	row, err := s.accounts.GetRelayBadge(r.Context(), id)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")

	if row.Badge.Kind == tenant.RelayKindReplay {
		w.Header().Set("ETag", replayBadgeSVGETag)
		if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == replayBadgeSVGETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(replayBadgeSVGBytes)
		return
	}

	in := lastlook.PluginBadgeInput{
		PluginID:       tenant.PluginLastLook,
		Status:         row.Badge.Status,
		Verdict:        row.Badge.Verdict,
		Score:          row.Badge.Score,
		ScoreSet:       row.Badge.ScoreSet,
		PrimaryCount:   row.Badge.PrimaryCount,
		SecondaryCount: row.Badge.SecondaryCount,
		TertiaryCount:  row.Badge.TertiaryCount,
	}
	etag := fmt.Sprintf(`"r:%s:%s:%d:%t:%d:%d:%d:%d"`,
		in.Status, in.Verdict, in.Score, in.ScoreSet,
		in.PrimaryCount, in.SecondaryCount, in.TertiaryCount, row.Badge.UpdatedUnix,
	)
	w.Header().Set("ETag", etag)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	svg := lastlook.RenderPluginBadgeSVG(in)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

// redirectRelayedBadge serves GET /x/{id} and redirects the reviewer's browser
// straight to the customer's pinned self-hosted / enterprise 23step URL.
func (s *Server) redirectRelayedBadge(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 64 || s.accounts == nil {
		http.NotFound(w, r)
		return
	}
	row, err := s.accounts.GetRelayBadge(r.Context(), id)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	baseURL, err := tenant.NormalizeRelayBaseURL(row.BaseURL)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	targetPath, err := tenant.NormalizeRelayTargetPath(row.Badge.TargetPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, baseURL+targetPath, http.StatusFound)
}

// ---------- Self-Hosted Relay Client (outbound push to api.23step.com) ----------

func (s *Server) hasBadgeRelay() bool {
	return s != nil && s.eeHas(licensing.FeatureBadgeRelay) && strings.TrimSpace(s.badgeRelayKey) != ""
}

func (s *Server) effectiveBadgeRelayURL() string {
	if u := strings.TrimRight(strings.TrimSpace(s.badgeRelayURL), "/"); u != "" {
		return u
	}
	return defaultBadgeRelayURL
}

func (s *Server) badgeRelayHTTPClient() *http.Client {
	if s.badgeRelayHTTP != nil {
		return s.badgeRelayHTTP
	}
	return &http.Client{Timeout: 4 * time.Second}
}

func (s *Server) pushRelayBadge(ctx context.Context, payload relayBadgePushRequest) (relayBadgePushResponse, bool) {
	if !s.hasBadgeRelay() {
		return relayBadgePushResponse{}, false
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return relayBadgePushResponse{}, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPut, s.effectiveBadgeRelayURL()+"/v1/relay/badges", bytes.NewReader(body))
	if err != nil {
		return relayBadgePushResponse{}, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.badgeRelayKey)
	resp, err := s.badgeRelayHTTPClient().Do(req)
	if err != nil {
		log.Printf("badge relay push (%s/%s): %v", payload.Kind, payload.ExternalShareID, err)
		return relayBadgePushResponse{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		log.Printf("badge relay push http %d (%s/%s): %s", resp.StatusCode, payload.Kind, payload.ExternalShareID, strings.TrimSpace(string(msg)))
		return relayBadgePushResponse{}, false
	}
	var out relayBadgePushResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&out); err != nil || out.ID == "" {
		return relayBadgePushResponse{}, false
	}
	s.badgeRelayCache.Store(payload.Kind+":"+payload.ExternalShareID, out)
	return out, true
}

func (s *Server) buildLastLookRelayPayload(ctx context.Context, orgID, sessionID, shareID string) (relayBadgePushRequest, bool) {
	if s == nil || s.accounts == nil {
		return relayBadgePushRequest{}, false
	}
	lookupID := strings.TrimSpace(shareID)
	if lookupID == "" {
		lookupID = strings.TrimSpace(sessionID)
	}
	if lookupID == "" {
		return relayBadgePushRequest{}, false
	}
	meta, err := s.accounts.GetPluginBadgeMeta(ctx, tenant.PluginLastLook, lookupID)
	if err != nil {
		if shareID == "" {
			return relayBadgePushRequest{}, false
		}
		return relayBadgePushRequest{
			Kind:            tenant.RelayKindLastLook,
			ExternalShareID: shareID,
			TargetPath:      "/c/" + shareID,
			Status:          tenant.LastLookStatusQueued,
		}, true
	}
	extShare := strings.TrimSpace(meta.ShareID)
	if extShare == "" {
		extShare = strings.TrimSpace(shareID)
	}
	if extShare == "" && orgID != "" && sessionID != "" {
		if ensured, eerr := s.accounts.EnsurePluginLink(ctx, orgID, tenant.PluginLastLook, sessionID); eerr == nil {
			extShare = ensured
		}
	}
	if extShare == "" {
		return relayBadgePushRequest{}, false
	}
	status := meta.Status
	if !meta.FoundDoc {
		status = tenant.LastLookStatusQueued
	}
	score := meta.Score
	scoreSet := meta.ScoreSet
	primary := meta.PrimaryCount
	secondary := meta.SecondaryCount
	if meta.FoundDoc && meta.Status == tenant.LastLookStatusReady && strings.TrimSpace(meta.SectionsJSON) != "" {
		var sc lastlook.StructuredLastLook
		if json.Unmarshal([]byte(meta.SectionsJSON), &sc) == nil {
			if sc.Score > 0 {
				score = sc.Score
				scoreSet = true
			}
			mustRead := 0
			for _, item := range sc.DiffTriage {
				if item.Tier == lastlook.TierMustRead {
					mustRead++
				}
			}
			risks := 0
			findings := sc.WhatLastLookCaught
			if len(findings) == 0 {
				findings = sc.WhatsTheLastLook
			}
			for _, f := range findings {
				if !strings.EqualFold(strings.TrimSpace(f.Severity), "verified") {
					risks++
				}
			}
			primary = mustRead
			secondary = risks
		}
	}
	return relayBadgePushRequest{
		Kind:            tenant.RelayKindLastLook,
		ExternalShareID: extShare,
		TargetPath:      "/c/" + extShare,
		Status:          status,
		Verdict:         meta.Verdict,
		Score:           score,
		ScoreSet:        scoreSet,
		PrimaryCount:    primary,
		SecondaryCount:  secondary,
		TertiaryCount:   meta.TertiaryCount,
	}, true
}

func (s *Server) ensureRelayedLastLookBadge(ctx context.Context, orgID, sessionID, shareID string) (relayBadgePushResponse, bool) {
	if !s.hasBadgeRelay() || strings.TrimSpace(shareID) == "" {
		return relayBadgePushResponse{}, false
	}
	if cached, ok := s.badgeRelayCache.Load(tenant.RelayKindLastLook + ":" + shareID); ok {
		if res, ok := cached.(relayBadgePushResponse); ok && res.BadgeURL != "" && res.RedirectURL != "" {
			return res, true
		}
	}
	payload, ok := s.buildLastLookRelayPayload(ctx, orgID, sessionID, shareID)
	if !ok {
		return relayBadgePushResponse{}, false
	}
	return s.pushRelayBadge(ctx, payload)
}

func (s *Server) ensureRelayedReplayBadge(ctx context.Context, shareID string) (relayBadgePushResponse, bool) {
	if !s.hasBadgeRelay() || strings.TrimSpace(shareID) == "" {
		return relayBadgePushResponse{}, false
	}
	if cached, ok := s.badgeRelayCache.Load(tenant.RelayKindReplay + ":" + shareID); ok {
		if res, ok := cached.(relayBadgePushResponse); ok && res.BadgeURL != "" && res.RedirectURL != "" {
			return res, true
		}
	}
	return s.pushRelayBadge(ctx, relayBadgePushRequest{
		Kind:            tenant.RelayKindReplay,
		ExternalShareID: shareID,
		TargetPath:      "/s/" + shareID,
		Status:          "ready",
	})
}

func (s *Server) relayLastLookBadgeAsync(orgID, sessionID string) {
	if !s.hasBadgeRelay() || strings.TrimSpace(sessionID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		payload, ok := s.buildLastLookRelayPayload(ctx, orgID, sessionID, "")
		if !ok {
			return
		}
		_, _ = s.pushRelayBadge(ctx, payload)
	}()
}

var createdRelayKeyTmpl = template.Must(template.New("createdRelayKey").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Badge Relay Key · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap stack account-page">
  <section class="card">
    <span class="kicker">Self-hosted badge relay</span>
    <h1>Relay key created</h1>
    <p class="muted">Copy this key now—it is shown only once. Add these environment variables to your self-hosted 23step server so GitHub/GitLab PR badges render through firewalls and redirect straight to <code>{{.Instance.BaseURL}}</code>.</p>
    <pre style="padding:14px;border-radius:8px;overflow:auto;background:var(--bg-subtle);border:1px solid var(--border)"><code>STEP23_BADGE_RELAY_URL={{.RelayURL}}
STEP23_BADGE_RELAY_KEY={{.Key}}</code></pre>
    <p style="margin-top:16px"><a class="btn" href="/app/account#badge-relay">Back to Account</a></p>
  </section>
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
