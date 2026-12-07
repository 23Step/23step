//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/server/ee/support"
)

const (
	supportChatMaxBodyBytes  = 24 << 10 // 24 KiB
	supportChatPerIPBurst    = 6
	supportChatPerIPRefill   = 8 * time.Second
	supportChatGlobalBurst   = 60
	supportChatGlobalRefill  = time.Second
	supportChatReplyTimeout  = 35 * time.Second
	supportChatCORSMaxAgeSec = "86400"
)

func (s *Server) initSupportChat(cfg Config) {
	dailyBudget := support.DefaultDailyBudget
	if n, err := strconv.Atoi(strings.TrimSpace(cfg.SupportDailyLimit)); err == nil && n > 0 {
		dailyBudget = n
	}
	staticBase := strings.TrimSpace(cfg.SupportStaticBaseURL)
	disableStatic := false
	if staticBase == "" {
		if s.envName() != "" {
			staticBase = support.DefaultStaticSiteBaseURL
		} else {
			// Offline local unit tests stay self-contained unless SupportStaticBaseURL is explicitly set.
			disableStatic = true
		}
	}

	// Pin the customer support bot strictly to Hydrogen (MEDIUM) with read-only static-site access.
	// It intentionally ignores VertexDeepModel and never receives database or account handles.
	s.supportBot = support.NewBot(support.Config{
		ProjectID:          cfg.VertexProject,
		Location:           cfg.VertexLocation,
		Model:              support.DefaultModel,
		ThinkingLevel:      support.DefaultThinkingLevel,
		Endpoint:           cfg.VertexEndpoint,
		APIKey:             cfg.VertexAPIKey,
		StaticSiteBaseURL:  staticBase,
		DisableStaticFetch: disableStatic,
		DailyBudget:        dailyBudget,
	})
	s.supportLimit = newAnnLimiter(supportChatPerIPBurst, supportChatPerIPRefill)
	s.supportGlobalLimit = newAnnLimiter(supportChatGlobalBurst, supportChatGlobalRefill)
	s.supportAllowedOrigins = parseAllowedOrigins(cfg.SupportAllowedOrigins)
	s.demoLimit = newAnnLimiter(demoPerIPBurst, demoPerIPRefill)
	s.demoGlobalLimit = newAnnLimiter(demoGlobalBurst, demoGlobalRefill)
}

func parseAllowedOrigins(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		norm := normalizeOrigin(part)
		if norm != "" && !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out
}

func normalizeOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	return scheme + "://" + host
}

// supportOriginCheck validates Origin for /api/support/chat.
// Public static site requests from https://23step.com are allowed via strict
// CORS (no credentials); random third-party websites are rejected with 403.
func (s *Server) supportOriginCheck(r *http.Request) (origin string, sameOrigin bool, allowed bool) {
	rawOrigin := strings.TrimSpace(r.Header.Get("Origin"))
	if rawOrigin == "" {
		return "", true, true
	}
	norm := normalizeOrigin(rawOrigin)
	if norm == "" {
		return "", false, false
	}
	ou, err := url.Parse(norm)
	if err != nil {
		return "", false, false
	}
	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	if reqHost != "" && strings.EqualFold(ou.Host, reqHost) {
		return norm, true, true
	}

	// Standard 23step marketing & app origins.
	switch norm {
	case "https://23step.com",
		"https://www.23step.com",
		"https://app.23step.com",
		"https://staging.23step.com",
		"https://dev.23step.com":
		return norm, false, true
	}
	for _, configured := range []string{s.appURL, s.publicBase, s.statusSiteURL} {
		if c := normalizeOrigin(configured); c != "" && c == norm {
			return norm, false, true
		}
	}
	for _, extra := range s.supportAllowedOrigins {
		if extra == norm {
			return norm, false, true
		}
	}
	// Allow local dev previews (Astro dev / preview) outside production.
	if s.envName() != "prod" {
		h := strings.ToLower(ou.Hostname())
		if ou.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1") {
			return norm, false, true
		}
	}
	return norm, false, false
}

func writeSupportCORSHeaders(w http.ResponseWriter, origin string) {
	if origin == "" {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
}

func (s *Server) supportChatPreflight(w http.ResponseWriter, r *http.Request) {
	origin, _, ok := s.supportOriginCheck(r)
	if !ok {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return
	}
	writeSupportCORSHeaders(w, origin)
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept")
	w.Header().Set("Access-Control-Max-Age", supportChatCORSMaxAgeSec)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) postSupportChat(w http.ResponseWriter, r *http.Request) {
	origin, sameOrigin, ok := s.supportOriginCheck(r)
	if !ok {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return
	}
	writeSupportCORSHeaders(w, origin)
	w.Header().Set("Cache-Control", "no-store")

	if s.supportBot == nil {
		writeErr(w, http.StatusServiceUnavailable, "support chat unavailable")
		return
	}

	// Strictly read-only public support: never read session cookies, accounts,
	// Postgres tenant data, GCS storage, Stripe billing, or MCP state.
	pctx := support.PageContext{Site: "static"}
	if sameOrigin {
		pctx.Site = "app"
	}

	rateKey := "ip:" + supportClientIP(r)
	now := time.Now()
	if (s.supportGlobalLimit != nil && !s.supportGlobalLimit.allow("global", now)) ||
		(s.supportLimit != nil && !s.supportLimit.allow(rateKey, now)) {
		w.Header().Set("Retry-After", "10")
		writeErr(w, http.StatusTooManyRequests, "Too many support messages right now. Please wait a few seconds or email "+supportEmail+".")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, supportChatMaxBodyBytes)
	var req support.ChatRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request too large")
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	// Reject bot spam that fills the hidden honeypot field without spending AI tokens.
	if strings.TrimSpace(req.Website) != "" {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), supportChatReplyTimeout)
	defer cancel()

	resp, err := s.supportBot.Reply(ctx, req, pctx)
	if err != nil {
		switch {
		case errors.Is(err, support.ErrEmptyMessage), errors.Is(err, support.ErrMessageTooLong):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, context.Canceled):
			writeErr(w, http.StatusRequestTimeout, "request canceled")
		default:
			writeErr(w, http.StatusServiceUnavailable, "Support assistant is temporarily unavailable. Please email "+supportEmail+".")
		}
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// supportClientIP extracts a stable client IP for rate limiting.
// On Cloud Run / GFE, taking the rightmost valid entry in X-Forwarded-For avoids
// spoofed leftmost XFF headers bypassing per-IP limits.
func supportClientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			if ip := net.ParseIP(cand); ip != nil {
				return ip.String()
			}
		}
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
