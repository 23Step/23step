package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/23Step/23step/server/internal/tenant"
)

func parseOnboardingWizardUIPrefs(raw string) (pending, done bool) {
	if strings.TrimSpace(raw) == "" {
		return false, false
	}
	var src struct {
		OnboardingWizardPending *bool `json:"onboardingWizardPending"`
		OnboardingWizardDone    *bool `json:"onboardingWizardDone"`
	}
	if json.Unmarshal([]byte(raw), &src) != nil {
		return false, false
	}
	if src.OnboardingWizardDone != nil && *src.OnboardingWizardDone {
		return false, true
	}
	if src.OnboardingWizardPending != nil && *src.OnboardingWizardPending {
		return true, false
	}
	return false, false
}

func mergeOnboardingWizardInUIPrefs(existingRaw string, pending, done bool) (webUIPrefs, string) {
	m := make(map[string]any)
	if strings.TrimSpace(existingRaw) != "" {
		_ = json.Unmarshal([]byte(existingRaw), &m)
	}
	m["onboardingWizardPending"] = pending
	m["onboardingWizardDone"] = done
	merged, _ := json.Marshal(m)
	return sanitizeWebUIPrefs(merged)
}

// markFirstLoginWizardPending flags the first-time interactive onboarding tour
// for a newly signed-in member unless they have already completed or skipped it.
func (s *Server) markFirstLoginWizardPending(ctx context.Context, p tenant.Principal) {
	if s == nil || s.accounts == nil || p.OrgID == "" || strings.TrimSpace(p.Email) == "" {
		return
	}
	existing, _ := s.accounts.MemberUIPrefs(ctx, p.OrgID, p.Email)
	pending, done := parseOnboardingWizardUIPrefs(existing)
	if done || pending {
		return
	}
	_, cleanJSON := mergeOnboardingWizardInUIPrefs(existing, true, false)
	_ = s.accounts.SetMemberUIPrefs(ctx, p, cleanJSON)
}

// shouldAutoStartWizard reports whether the current signed-in user should see
// the first-login interactive tab wizard automatically.
func (s *Server) shouldAutoStartWizard(r *http.Request) bool {
	if s == nil || s.accounts == nil || r == nil {
		return false
	}
	// Never hijack an admin viewing another user via Perspective mode.
	if _, _, pOK := s.perspectiveStatus(r); pOK {
		return false
	}
	email, _, _, _, ok := s.uiSessionParts(r)
	if !ok || strings.TrimSpace(email) == "" {
		return false
	}
	p, err := s.accounts.PrincipalForEmailInOrg(r.Context(), email, s.activeOrgID(r, email))
	if err != nil || p.OrgID == "" {
		return false
	}
	raw, err := s.accounts.MemberUIPrefs(r.Context(), p.OrgID, p.Email)
	if err != nil {
		return false
	}
	pending, done := parseOnboardingWizardUIPrefs(raw)
	return pending && !done
}

// saveOnboardingWizardState handles POST /app/onboarding/wizard to persist
// completion, dismissal, or replay reset for the current user.
func (s *Server) saveOnboardingWizardState(w http.ResponseWriter, r *http.Request) {
	if !s.requireAny(w, r, tenant.ScopeWrite, tenant.ScopeRead, tenant.ScopeUI) {
		return
	}
	p := s.caller(r)
	if p.OrgID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if p.Session && !sameSiteLogout(r) {
		writeErr(w, http.StatusForbidden, "cross-site wizard update is not allowed")
		return
	}
	targetPrincipal := p
	if strings.TrimSpace(targetPrincipal.Email) == "" && s.accounts != nil {
		if org, err := s.accounts.Org(r.Context(), p.OrgID); err == nil {
			targetPrincipal.Email = org.OwnerEmail
		}
	}
	if strings.TrimSpace(targetPrincipal.Email) == "" {
		writeErr(w, http.StatusBadRequest, "member email not resolved")
		return
	}

	var body struct {
		Action string `json:"action"`
		Done   *bool  `json:"done"`
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<10))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(bytesTrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
	}

	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action == "" {
		if body.Done != nil && !*body.Done {
			action = "reset"
		} else {
			action = "complete"
		}
	}

	var pending, done bool
	switch action {
	case "complete", "skip", "dismiss":
		pending = false
		done = true
	case "reset", "restart":
		pending = true
		done = false
	default:
		writeErr(w, http.StatusBadRequest, "invalid action; expected complete, skip, or reset")
		return
	}

	existing, _ := s.accounts.MemberUIPrefs(r.Context(), p.OrgID, targetPrincipal.Email)
	_, cleanJSON := mergeOnboardingWizardInUIPrefs(existing, pending, done)
	if err := s.accounts.SetMemberUIPrefs(r.Context(), targetPrincipal, cleanJSON); err != nil {
		s.fail(w, err)
		return
	}
	if done {
		_ = s.accounts.SetOrgOnboardingCompleted(r.Context(), targetPrincipal, true)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"action":         action,
		"wizard_done":    done,
		"wizard_pending": pending,
	})
}

type demoWizardPluginLink struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Icon       string `json:"icon"`
	Tagline    string `json:"tagline"`
	URL        string `json:"url"`
	Featured   bool   `json:"featured,omitempty"`
	Current    bool   `json:"current,omitempty"`
	SameOrigin bool   `json:"sameOrigin,omitempty"`
}

type demoWizardPayload struct {
	Mode            string                 `json:"mode"`
	PageKind        string                 `json:"pageKind"`
	AutoStart       bool                   `json:"autoStart"`
	PRScreenshotURL string                 `json:"prScreenshotUrl"`
	StepURL         string                 `json:"stepUrl,omitempty"`
	SessionURL      string                 `json:"sessionUrl,omitempty"`
	Plugins         []demoWizardPluginLink `json:"plugins"`
}

type demoWizardPluginSpec struct {
	ID          string
	Name        string
	Icon        string
	Tagline     string
	ShortPrefix string
	FallbackURL string
	Featured    bool
}

var demoWizardPluginCatalog = []demoWizardPluginSpec{
	{
		ID:          tenant.PluginTechRadar,
		Name:        "TechRadar",
		Icon:        "📡",
		Tagline:     "Living stack sonar",
		ShortPrefix: "/n/",
		FallbackURL: "https://app.23step.com/n/21759acbeabb6410f5b375301a907a51",
		Featured:    true,
	},
	{
		ID:          tenant.PluginLastLook,
		Name:        "LastLook",
		Icon:        "✦",
		Tagline:     "Pre-merge review",
		ShortPrefix: "/c/",
		FallbackURL: "https://app.23step.com/c/b2f7dd99ee3e33513fa550974af66ff7",
	},
	{
		ID:          tenant.PluginDebtRadar,
		Name:        "DebtRadar",
		Icon:        "🎯",
		Tagline:     "Shortcuts & debt",
		ShortPrefix: "/d/",
		FallbackURL: "https://app.23step.com/d/22ea0cc6225a929a69e1cdbcad83fc73",
	},
	{
		ID:          tenant.PluginAegis,
		Name:        "Aegis",
		Icon:        "🛡",
		Tagline:     "Security audit",
		ShortPrefix: "/a/",
		FallbackURL: "https://app.23step.com/a/0946a569cafa642893c83f1844cb7097",
	},
	{
		ID:          tenant.PluginStride,
		Name:        "Stride",
		Icon:        "⚡",
		Tagline:     "Loop & speed audit",
		ShortPrefix: "/e/",
		FallbackURL: "https://app.23step.com/e/2c288d9a3d9d1f506f9592df7297b533",
	},
	{
		ID:          tenant.PluginGuideCraft,
		Name:        "GuideCraft",
		Icon:        "🧭",
		Tagline:     "Visual guides",
		ShortPrefix: "/g/",
		FallbackURL: "https://app.23step.com/g/b6c09fef7619c6b5bdf96cf6fd54c362",
	},
	{
		ID:          tenant.PluginLore,
		Name:        "Lore",
		Icon:        "📚",
		Tagline:     "Evergreen wiki",
		ShortPrefix: "/l/",
		FallbackURL: "https://app.23step.com/l/65bfd94ec205197847cb4a0dc6dc92cc",
	},
	{
		ID:          tenant.PluginShipLog,
		Name:        "ShipLog",
		Icon:        "🚀",
		Tagline:     "Release notes",
		ShortPrefix: "/r/",
		FallbackURL: "https://app.23step.com/r/0dc4fbfe7676083464069580af47a6ec",
	},
	{
		ID:          tenant.PluginSchemaWatch,
		Name:        "SchemaWatch",
		Icon:        "◇",
		Tagline:     "Breaking changes",
		ShortPrefix: "/w/",
		FallbackURL: "https://app.23step.com/w/b4ecfe6f045d09d6dcf99d3860581151",
	},
	{
		ID:          tenant.PluginTestForge,
		Name:        "TestForge",
		Icon:        "🧪",
		Tagline:     "Generated tests",
		ShortPrefix: "/f/",
		FallbackURL: "https://app.23step.com/f/d3a6c8230b02a6ec6090a3b741534b24",
	},
	{
		ID:          tenant.PluginAttest,
		Name:        "Attest",
		Icon:        "✓",
		Tagline:     "Compliance audit",
		ShortPrefix: "/t/",
	},
	{
		ID:          tenant.PluginPolygraph,
		Name:        "Polygraph",
		Icon:        "📈",
		Tagline:     "Anti-sabotage audit",
		ShortPrefix: "/p/",
	},
	{
		ID:          tenant.PluginSkilled,
		Name:        "Skilled",
		Icon:        "🛠",
		Tagline:     "Reusable SKILL.md",
		ShortPrefix: "/k/",
	},
}

// buildPublicDemoWizardScript serializes the live demo first-time-use wizard
// configuration for signed-out public replay, session, and plugin report pages.
func (s *Server) buildPublicDemoWizardScript(ctx context.Context, pageKind, orgID, sessionID, currentStepURL string) string {
	kind := strings.ToLower(strings.TrimSpace(pageKind))
	if kind == "" {
		kind = "step"
	}
	orgID = strings.TrimSpace(orgID)
	sessionID = strings.TrimSpace(sessionID)

	var liveLinks map[string]string
	stepURL := strings.TrimSpace(currentStepURL)
	sessionURL := ""
	if s != nil && s.accounts != nil && orgID != "" && sessionID != "" {
		if links, err := s.accounts.PublicSessionPluginLinks(ctx, orgID, sessionID); err == nil && len(links) > 0 {
			liveLinks = links
		}
		if stepURL == "" {
			if firstShare := s.accounts.PublicSessionFirstStepShareID(ctx, orgID, sessionID); firstShare != "" {
				stepURL = "/s/" + url.PathEscape(firstShare)
			}
		}
		if !strings.HasPrefix(sessionID, "run:") && (stepURL != "" || kind == "session") {
			sessionURL = "/app/sessions/" + url.PathEscape(sessionID)
		}
	}

	plugins := make([]demoWizardPluginLink, 0, len(demoWizardPluginCatalog))
	for _, spec := range demoWizardPluginCatalog {
		item := demoWizardPluginLink{
			ID:       spec.ID,
			Name:     spec.Name,
			Icon:     spec.Icon,
			Tagline:  spec.Tagline,
			Featured: spec.Featured,
			Current:  kind == spec.ID,
		}
		if shareID := liveLinks[spec.ID]; shareID != "" {
			item.URL = spec.ShortPrefix + url.PathEscape(shareID)
			item.SameOrigin = true
		} else if spec.FallbackURL != "" {
			item.URL = spec.FallbackURL
			item.SameOrigin = false
		} else {
			continue
		}
		plugins = append(plugins, item)
	}

	payload := demoWizardPayload{
		Mode:            "demo",
		PageKind:        kind,
		AutoStart:       true,
		PRScreenshotURL: "/app/pr-lastlook-preview.webp",
		StepURL:         stepURL,
		SessionURL:      sessionURL,
		Plugins:         plugins,
	}
	return `<script id="step23-demo-wizard-data" type="application/json" data-demo-wizard="1">` + string(marshalSafeScriptJSON(payload)) + `</script>`
}
