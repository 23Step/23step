package api

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) executeOrgAccessAction(ctx context.Context, p tenant.Principal, req settingsRequest) (map[string]any, bool, error) {
	switch req.action {
	case "org_rename":
		err := s.accounts.RenameOrg(ctx, p, req.orgName)
		return map[string]any{"ok": true, "org_name": strings.TrimSpace(req.orgName)}, true, err
	case "org_add_member":
		added, err := s.accounts.AddOrgMembers(ctx, p, req.email, true)
		first := ""
		if len(added) > 0 {
			first = added[0]
		}
		return map[string]any{"ok": true, "email": first, "added": added}, true, err
	case "org_remove_member":
		err := s.accounts.RemoveOrgMember(ctx, p, req.email)
		return map[string]any{"ok": true}, true, err
	case "org_set_member_enabled":
		en := true
		if req.enabled != nil {
			en = *req.enabled
		}
		err := s.accounts.SetOrgMemberEnabled(ctx, p, req.email, en)
		return map[string]any{"ok": true, "email": strings.ToLower(strings.TrimSpace(req.email)), "enabled": en}, true, err
	case "org_set_member_role":
		err := s.accounts.SetOrgMemberRole(ctx, p, req.email, req.role)
		return map[string]any{"ok": true, "email": strings.ToLower(strings.TrimSpace(req.email)), "role": strings.ToLower(strings.TrimSpace(req.role))}, true, err
	case "org_transfer_owner":
		err := s.accounts.TransferOrgOwnership(ctx, p, req.email)
		return map[string]any{"ok": true, "owner_email": strings.ToLower(strings.TrimSpace(req.email))}, true, err
	case "org_enable_all":
		err := s.accounts.SetAllOrgMembersEnabled(ctx, p, true)
		return map[string]any{"ok": true, "enabled_all": true, "auto_enable_domain": true}, true, err
	case "org_disable_others":
		err := s.accounts.SetAllOrgMembersEnabled(ctx, p, false)
		return map[string]any{"ok": true, "enabled_all": false, "auto_enable_domain": false}, true, err
	case "org_set_auto_enable":
		ae := false
		if req.autoEnableDomain != nil {
			ae = *req.autoEnableDomain
		}
		err := s.accounts.SetOrgAutoEnableDomain(ctx, p, ae, req.enableExisting)
		return map[string]any{"ok": true, "auto_enable_domain": ae}, true, err
	default:
		return nil, false, nil
	}
}

type orgMemberItemView struct {
	Email       string
	Initial     string
	Role        string
	Enabled     bool
	NextEnabled string
	IsOwner     bool
	IsAdmin     bool
	IsSelf      bool
}

type orgInviteItemView struct {
	ID             string
	Label          string
	Role           string
	URL            string
	TokenPrefix    string
	UsesLabel      string
	ExpiresLabel   string
	CreatedByEmail string
	Active         bool
	StatusLabel    string
	Highlighted    bool
}

type orgAccessView struct {
	Org             tenant.Org
	PlanName        string
	ActionURL       string
	CSRF            string
	ViewerEmail     string
	ViewerIsOwner   bool
	Members         []orgMemberItemView
	TotalCount      int
	EnabledCount    int
	SeatLimit       int
	SeatFull        bool
	HasNonOwners    bool
	AllEnabled      bool
	AllButtonActive bool
	NextAutoEnable  string
	IdentitySummary template.HTML
	ActiveInvites   []orgInviteItemView
	InactiveInvites []orgInviteItemView
}

func formatOrgIdentitySummary(identities []tenant.OrgIdentity) template.HTML {
	var hasGoogle, hasMicrosoft, hasOkta bool
	for _, id := range identities {
		switch id.Provider {
		case tenant.ProviderGoogleHD:
			hasGoogle = true
		case tenant.ProviderMicrosoftTID:
			hasMicrosoft = true
		case tenant.ProviderOktaOrg:
			hasOkta = true
		}
	}
	var verified []string
	if hasGoogle {
		verified = append(verified, `Google Workspace (<code>hd</code>)`)
	}
	if hasMicrosoft {
		verified = append(verified, `Microsoft Entra ID (<code>tid</code>)`)
	}
	if hasOkta {
		verified = append(verified, `Okta SSO`)
	}
	if len(verified) == 0 {
		return template.HTML(`Verified via Google Workspace (<code>hd</code>) &amp; Microsoft Entra ID (<code>tid</code>) · Ready for Okta SSO`)
	}
	out := "Verified via " + strings.Join(verified, " &amp; ")
	if !hasOkta {
		out += " · Ready for Okta SSO"
	}
	return template.HTML(out)
}

func buildOrgInviteViews(invites []tenant.OrgInvite, urlForToken func(string) string, highlightID string, now time.Time) (active, inactive []orgInviteItemView) {
	for _, inv := range invites {
		lbl := strings.TrimSpace(inv.Label)
		if lbl == "" {
			lbl = "Invite link"
		}
		usesLbl := fmt.Sprintf("%d %s", inv.UsesCount, pluralWord(inv.UsesCount, "use", "uses"))
		if inv.MaxUses > 0 {
			usesLbl = fmt.Sprintf("%d / %d uses", inv.UsesCount, inv.MaxUses)
		}
		expLbl := "Never expires"
		if inv.ExpiresAt != "" {
			if formatted, ok := formatAccountKeyTime(inv.ExpiresAt); ok {
				expLbl = "Expires " + formatted
			}
		}
		isAct := inv.Active(now)
		statusLbl := "Active"
		if inv.Revoked {
			statusLbl = "Revoked"
		} else if inv.Expired(now) {
			statusLbl = "Expired"
		} else if inv.Exhausted() {
			statusLbl = "Limit reached"
		}
		fullURL := ""
		if isAct && inv.Token != "" && urlForToken != nil {
			fullURL = urlForToken(inv.Token)
		}
		item := orgInviteItemView{
			ID:             inv.ID,
			Label:          lbl,
			Role:           inv.Role,
			URL:            fullURL,
			TokenPrefix:    inv.TokenPrefix,
			UsesLabel:      usesLbl,
			ExpiresLabel:   expLbl,
			CreatedByEmail: inv.CreatedByEmail,
			Active:         isAct,
			StatusLabel:    statusLbl,
			Highlighted:    highlightID != "" && inv.ID == highlightID,
		}
		if isAct {
			active = append(active, item)
		} else {
			inactive = append(inactive, item)
		}
	}
	return active, inactive
}

func buildOrgAccessData(
	org tenant.Org,
	members []tenant.OrgMember,
	viewerEmail string,
	actionURL, csrf string,
	invites []tenant.OrgInvite,
	urlForToken func(string) string,
	highlightInviteID string,
	identities ...tenant.OrgIdentity,
) orgAccessView {
	viewerLow := strings.ToLower(strings.TrimSpace(viewerEmail))
	viewerIsOwner := false
	items := make([]orgMemberItemView, 0, len(members))
	enabledCount := 0
	hasNonOwners := false
	for _, m := range members {
		isOwner := m.Role == "owner"
		isSelf := viewerLow != "" && strings.EqualFold(m.Email, viewerLow)
		if isOwner && isSelf {
			viewerIsOwner = true
		}
		if !isOwner {
			hasNonOwners = true
		}
		en := m.Enabled || isOwner
		if en {
			enabledCount++
		}
		nextEn := "1"
		if en {
			nextEn = "0"
		}
		items = append(items, orgMemberItemView{
			Email:       m.Email,
			Initial:     avatarInitials("", m.Email),
			Role:        m.Role,
			Enabled:     en,
			NextEnabled: nextEn,
			IsOwner:     isOwner,
			IsAdmin:     m.Role == "admin",
			IsSelf:      isSelf,
		})
	}
	seatLimit := org.PlanSeatLimit()
	allEnabled := len(items) > 0 && enabledCount == len(items)
	allButtonActive := allEnabled && (org.PrimaryDomain == "" || org.AutoEnableDomain)
	nextAuto := "1"
	if org.AutoEnableDomain {
		nextAuto = "0"
	}
	activeInv, inactiveInv := buildOrgInviteViews(invites, urlForToken, highlightInviteID, time.Now().UTC())
	return orgAccessView{
		Org:             org,
		PlanName:        org.PlanDisplayName(),
		ActionURL:       actionURL,
		CSRF:            csrf,
		ViewerEmail:     viewerLow,
		ViewerIsOwner:   viewerIsOwner,
		Members:         items,
		TotalCount:      len(items),
		EnabledCount:    enabledCount,
		SeatLimit:       seatLimit,
		SeatFull:        seatLimit > 0 && enabledCount >= seatLimit,
		HasNonOwners:    hasNonOwners,
		AllEnabled:      allEnabled,
		AllButtonActive: allButtonActive,
		NextAutoEnable:  nextAuto,
		IdentitySummary: formatOrgIdentitySummary(identities),
		ActiveInvites:   activeInv,
		InactiveInvites: inactiveInv,
	}
}

var orgAccessTmpl = template.Must(template.New("org-access").Parse(`
<div class="org-access-panel" data-org-access data-action-url="{{.ActionURL}}" data-csrf="{{.CSRF}}" data-has-domain="{{if .Org.PrimaryDomain}}1{{else}}0{{end}}">
  <div class="subgroup-head">
    <h3>Organization members (<span data-member-total>{{.TotalCount}}</span>)</h3>
    <div class="row">
      <span class="badge" data-enabled-summary>{{.EnabledCount}} of {{.TotalCount}} enabled</span>
      <span class="badge" data-seat-limit>{{if eq .SeatLimit 0}}{{if .Org.SelfHost}}unlimited seats{{else}}custom seats{{end}}{{else}}max {{.SeatLimit}} {{if eq .SeatLimit 1}}seat{{else}}seats{{end}}{{end}}</span>
    </div>
  </div>

  <form class="row" method="POST" action="{{.ActionURL}}">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <input type="hidden" name="action" value="org_rename">
    <label class="row">Organization name
      <input name="org_name" value="{{.Org.Name}}" maxlength="80" required aria-label="Organization name">
    </label>
    <button type="submit" class="ghost btn-sm">Save name</button>
  </form>

  {{if .Org.PrimaryDomain}}
  <div class="org-domain-banner">
    <div class="org-domain-meta">
      <strong>@{{.Org.PrimaryDomain}} automatic organization</strong>
      <span>{{.IdentitySummary}}</span>
    </div>
    <form method="POST" action="{{.ActionURL}}" data-auto-domain-form>
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="action" value="org_set_auto_enable">
      <input type="hidden" name="auto_enable_domain" value="{{.NextAutoEnable}}">
      <button type="submit" role="switch" aria-checked="{{if .Org.AutoEnableDomain}}true{{else}}false{{end}}" aria-label="Auto-enable new @{{.Org.PrimaryDomain}} sign-ins" class="switch-btn {{if .Org.AutoEnableDomain}}is-on{{end}}" data-auto-domain-switch>
        <span class="switch-track"><span class="switch-thumb"></span></span>
        <span class="switch-label">{{if .Org.AutoEnableDomain}}Auto-enable @{{.Org.PrimaryDomain}}: On{{else}}Auto-enable @{{.Org.PrimaryDomain}}: Off{{end}}</span>
      </button>
    </form>
  </div>
  {{end}}

  <div class="org-invites-box" id="org-invites">
    <div class="subgroup-head">
      <div>
        <h4>Shareable invite links ({{len .ActiveInvites}})</h4>
        <p class="muted" style="margin:3px 0 0;font-size:0.8rem">Share a revocable join link with contributors or teammates so they can join <strong>{{.Org.Name}}</strong> and switch organizations anytime.</p>
      </div>
    </div>
    {{if .SeatFull}}
    <p class="org-invite-seat-note">
      <strong>{{.PlanName}} plan</strong> currently uses {{.EnabledCount}} of {{.SeatLimit}} enabled {{if eq .SeatLimit 1}}seat{{else}}seats{{end}}. Contributors can only join while a seat is available — <a href="/app/billing">upgrade in Billing</a> or free a seat to add more members.
    </p>
    {{end}}
    <form class="org-invite-create-form" method="POST" action="/app/orgs/invites">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input name="label" type="text" maxlength="80" placeholder="Label (e.g. OSS contributors, Core team)" aria-label="Invite link label">
      <select name="role" aria-label="Invited role">
        <option value="member" selected>Member</option>
        <option value="admin">Admin</option>
      </select>
      <select name="expires_in" aria-label="Invite expiration">
        <option value="7d" selected>Expires in 7 days</option>
        <option value="1d">Expires in 24 hours</option>
        <option value="30d">Expires in 30 days</option>
        <option value="never">Never expires</option>
      </select>
      <input name="max_uses" type="number" min="0" max="100000" placeholder="Max uses (optional)" aria-label="Maximum invite uses">
      <button type="submit" class="btn-sm">Create invite link</button>
    </form>

    {{if .ActiveInvites}}
    <ul class="org-invite-list">
      {{range .ActiveInvites}}
      <li class="org-invite-row{{if .Highlighted}} is-new{{end}}">
        <div class="org-invite-meta">
          <div class="org-invite-title-row">
            <strong>{{.Label}}</strong>
            <span class="badge">{{.Role}}</span>
            <span class="badge">{{.UsesLabel}}</span>
            <span class="muted" style="font-size:0.76rem">{{.ExpiresLabel}}</span>
          </div>
          {{if .URL}}
          <div class="org-invite-url-row">
            <code class="org-invite-url" data-invite-url>{{.URL}}</code>
          </div>
          {{end}}
        </div>
        <div class="org-invite-actions">
          {{if .URL}}
          <button type="button" class="ghost btn-xs" data-copy-invite-url="{{.URL}}">Copy link</button>
          {{end}}
          <form method="POST" action="/app/orgs/invites/{{.ID}}/revoke" data-confirm-remove data-confirm-title="Revoke invite link?" data-confirm-message="Are you sure you want to revoke '{{.Label}}'? Anyone who opens this link will no longer be able to join {{$.Org.Name}}. Existing members are not affected." data-confirm-target="{{.Label}}" data-confirm-scope="{{.UsesLabel}}" data-confirm-cta="Revoke link">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <button type="submit" class="ghost btn-xs danger-ghost">Revoke</button>
          </form>
        </div>
      </li>
      {{end}}
    </ul>
    {{else}}
    <p class="muted" style="font-size:0.8rem;margin:0">No active invite links yet. Create one above to share in GitHub, Discord, or Slack.</p>
    {{end}}

    {{if .InactiveInvites}}
    <details class="org-invite-inactive">
      <summary class="muted" style="cursor:pointer;font-size:0.78rem">Revoked &amp; expired links ({{len .InactiveInvites}})</summary>
      <ul class="org-invite-list" style="margin-top:8px">
        {{range .InactiveInvites}}
        <li class="org-invite-row is-inactive">
          <div class="org-invite-meta">
            <div class="org-invite-title-row">
              <strong>{{.Label}}</strong>
              <span class="badge">{{.StatusLabel}}</span>
              <span class="badge">{{.UsesLabel}}</span>
              <span class="muted" style="font-size:0.75rem">{{.TokenPrefix}}…</span>
            </div>
          </div>
        </li>
        {{end}}
      </ul>
    </details>
    {{end}}
  </div>

  <div class="org-access-toolbar">
    <div class="row">
      <form method="POST" action="{{.ActionURL}}" data-bulk-enable-form>
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="org_enable_all">
        <button type="submit" class="btn-sm {{if .AllButtonActive}}btn-all-active{{end}}" data-org-enable-all aria-label="Enable all users in organization">
          {{if .Org.PrimaryDomain}}Enable all (@{{.Org.PrimaryDomain}}){{else}}Enable all{{end}}
        </button>
      </form>
      {{if .HasNonOwners}}
      <form method="POST" action="{{.ActionURL}}" data-bulk-disable-form>
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="action" value="org_disable_others">
        <button type="submit" class="ghost btn-sm" data-org-disable-others>Turn off all others</button>
      </form>
      {{end}}
    </div>
    <span class="muted" style="font-size:0.78rem;">Turn individual users on or off anytime.</span>
  </div>

  <form class="row" method="POST" action="{{.ActionURL}}">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <input type="hidden" name="action" value="org_add_member">
    <input name="email" type="text" placeholder="{{if .Org.PrimaryDomain}}teammate@{{.Org.PrimaryDomain}} (comma-separated allowed){{else}}member@company.com (comma-separated allowed){{end}}" required aria-label="Organization member email" style="flex:1 1 240px;">
    <button type="submit">Add to org</button>
  </form>

  <ul class="org-roster" data-org-roster>
    {{range .Members}}
    <li class="org-member-row {{if not .Enabled}}is-disabled{{end}}" data-member-row="{{.Email}}" data-is-owner="{{if .IsOwner}}1{{else}}0{{end}}">
      <div class="org-member-id">
        <span class="org-member-avatar" aria-hidden="true">{{.Initial}}</span>
        <span class="org-member-email">{{.Email}}</span>
        <span class="badge">{{.Role}}</span>
        <span class="member-state {{if .Enabled}}is-on{{else}}is-off{{end}}" data-member-state>{{if .Enabled}}Enabled{{else}}Off{{end}}</span>
      </div>
      <div class="org-member-actions">
        {{if .IsOwner}}
        <span class="muted" style="font-size:0.78rem;">Always on</span>
        {{else}}
        {{if $.ViewerIsOwner}}
        <form method="POST" action="{{$.ActionURL}}">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="org_set_member_role">
          <input type="hidden" name="email" value="{{.Email}}">
          <input type="hidden" name="role" value="{{if .IsAdmin}}member{{else}}admin{{end}}">
          <button type="submit" class="ghost btn-xs">{{if .IsAdmin}}Revoke admin{{else}}Make admin{{end}}</button>
        </form>
        {{if .Enabled}}
        <form method="POST" action="{{$.ActionURL}}" data-confirm-remove data-confirm-title="Transfer organization ownership?" data-confirm-message="Transfer ownership of {{$.Org.Name}} to {{.Email}}? You will become an org admin and can then leave the organization anytime." data-confirm-target="{{.Email}}" data-confirm-scope="New owner · {{$.Org.Name}}" data-confirm-cta="Transfer ownership">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="org_transfer_owner">
          <input type="hidden" name="email" value="{{.Email}}">
          <button type="submit" class="ghost btn-xs">Make owner</button>
        </form>
        {{end}}
        {{end}}
        <form method="POST" action="{{$.ActionURL}}" data-member-toggle-form>
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="org_set_member_enabled">
          <input type="hidden" name="email" value="{{.Email}}">
          <input type="hidden" name="enabled" value="{{.NextEnabled}}">
          <button type="submit" role="switch" aria-checked="{{if .Enabled}}true{{else}}false{{end}}" aria-label="Toggle {{.Email}} access" class="switch-btn {{if .Enabled}}is-on{{end}}" data-member-switch data-email="{{.Email}}">
            <span class="switch-track"><span class="switch-thumb"></span></span>
            <span class="switch-label">{{if .Enabled}}On{{else}}Off{{end}}</span>
          </button>
        </form>
        {{if not .IsSelf}}
        <form method="POST" action="{{$.ActionURL}}" data-confirm-remove data-confirm-title="Remove user from organization?" data-confirm-message="Are you sure you want to remove {{.Email}} from {{$.Org.Name}}? They will lose access to this organization and be removed from all its teams and squads." data-confirm-target="{{.Email}}" data-confirm-scope="{{$.Org.Name}}" data-confirm-cta="Remove user">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <input type="hidden" name="action" value="org_remove_member">
          <input type="hidden" name="email" value="{{.Email}}">
          <button type="submit" class="ghost btn-xs danger-ghost" aria-label="Remove {{.Email}} from org">Remove</button>
        </form>
        {{end}}
        {{end}}
      </div>
    </li>
    {{end}}
  </ul>

  {{if not .ViewerIsOwner}}
  <div class="org-leave-bar">
    <span class="muted" style="font-size:0.8125rem">You are an admin of <strong>{{.Org.Name}}</strong>.</span>
    <form method="POST" action="/app/orgs/leave" data-confirm-leave="{{.Org.Name}}">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="hidden" name="org_id" value="{{.Org.ID}}">
      <button type="submit" class="ghost btn-xs danger-ghost">Leave organization</button>
    </form>
  </div>
  {{end}}
</div>` + orgAccessScript))

const orgAccessScript = `<script>
(function () {
  var panels = document.querySelectorAll("[data-org-access]");
  for (var p = 0; p < panels.length; p++) bindOrgAccess(panels[p]);
  function fallbackCopy(txt) {
    try {
      var ta = document.createElement("textarea");
      ta.value = txt;
      ta.setAttribute("readonly", "");
      ta.style.position = "fixed";
      ta.style.left = "-9999px";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
    } catch (e) {}
  }
  function copyText(txt) {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      return navigator.clipboard.writeText(txt).catch(function () { fallbackCopy(txt); });
    }
    fallbackCopy(txt);
    return Promise.resolve();
  }
  function bindOrgAccess(panel) {
    if (panel.getAttribute("data-bound") === "1") return;
    panel.setAttribute("data-bound", "1");
    var url = panel.getAttribute("data-action-url") || "/app/organization";
    var csrf = panel.getAttribute("data-csrf") || "";
    var hasDomain = panel.getAttribute("data-has-domain") === "1";

    var copyBtns = panel.querySelectorAll("[data-copy-invite-url]");
    for (var c = 0; c < copyBtns.length; c++) {
      (function (btn) {
        btn.addEventListener("click", function () {
          var targetURL = btn.getAttribute("data-copy-invite-url") || "";
          if (!targetURL) return;
          var orig = btn.textContent;
          copyText(targetURL).then(function () {
            btn.textContent = "Copied!";
            setTimeout(function () { btn.textContent = orig; }, 1800);
          });
        });
      })(copyBtns[c]);
    }

    function postJSON(payload) {
      payload.csrf = csrf;
      return fetch(url, {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify(payload)
      }).then(function (r) {
        if (!r.ok) return Promise.reject(r.status);
        if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
          window.__step23SoftNav.clearCache();
        }
        return r.json();
      });
    }

    function setRowState(row, on) {
      row.classList.toggle("is-disabled", !on);
      var state = row.querySelector("[data-member-state]");
      if (state) {
        state.textContent = on ? "Enabled" : "Off";
        state.classList.toggle("is-on", on);
        state.classList.toggle("is-off", !on);
      }
      var sw = row.querySelector("[data-member-switch]");
      if (sw) {
        sw.classList.toggle("is-on", on);
        sw.setAttribute("aria-checked", on ? "true" : "false");
        var lbl = sw.querySelector(".switch-label");
        if (lbl) lbl.textContent = on ? "On" : "Off";
      }
      var hid = row.querySelector('input[name="enabled"]');
      if (hid) hid.value = on ? "0" : "1";
    }

    function setDomainSwitch(on) {
      var sw = panel.querySelector("[data-auto-domain-switch]");
      if (!sw) return;
      sw.classList.toggle("is-on", on);
      sw.setAttribute("aria-checked", on ? "true" : "false");
      var lbl = sw.querySelector(".switch-label");
      if (lbl) {
        lbl.textContent = lbl.textContent.replace(/:\s*(On|Off)$/, ": " + (on ? "On" : "Off"));
      }
      var hid = panel.querySelector('[data-auto-domain-form] input[name="auto_enable_domain"]');
      if (hid) hid.value = on ? "0" : "1";
    }

    function refreshSummary() {
      var rows = panel.querySelectorAll("[data-member-row]");
      var total = rows.length;
      var enabled = 0;
      for (var i = 0; i < rows.length; i++) {
        if (!rows[i].classList.contains("is-disabled")) enabled++;
      }
      var sum = panel.querySelector("[data-enabled-summary]");
      if (sum) sum.textContent = enabled + " of " + total + " enabled";
      var autoSw = panel.querySelector("[data-auto-domain-switch]");
      var autoOn = !hasDomain || (autoSw && autoSw.getAttribute("aria-checked") === "true");
      var allBtn = panel.querySelector("[data-org-enable-all]");
      if (allBtn) allBtn.classList.toggle("btn-all-active", total > 0 && enabled === total && autoOn);
    }

    var toggleForms = panel.querySelectorAll("[data-member-toggle-form]");
    for (var i = 0; i < toggleForms.length; i++) {
      (function (form) {
        form.addEventListener("submit", function (e) {
          if (!window.fetch) return;
          e.preventDefault();
          var row = form.closest ? form.closest("[data-member-row]") : null;
          var sw = form.querySelector("[data-member-switch]");
          if (!row || !sw) return;
          var nextOn = sw.getAttribute("aria-checked") !== "true";
          var email = sw.getAttribute("data-email");
          postJSON({action: "org_set_member_enabled", email: email, enabled: nextOn}).then(function () {
            setRowState(row, nextOn);
            refreshSummary();
          }).catch(function () { form.submit(); });
        });
      })(toggleForms[i]);
    }

    var autoForm = panel.querySelector("[data-auto-domain-form]");
    if (autoForm) {
      autoForm.addEventListener("submit", function (e) {
        if (!window.fetch) return;
        e.preventDefault();
        var sw = autoForm.querySelector("[data-auto-domain-switch]");
        var nextOn = sw && sw.getAttribute("aria-checked") !== "true";
        postJSON({action: "org_set_auto_enable", auto_enable_domain: nextOn}).then(function () {
          setDomainSwitch(nextOn);
          refreshSummary();
        }).catch(function () { autoForm.submit(); });
      });
    }

    var allForm = panel.querySelector("[data-bulk-enable-form]");
    if (allForm) {
      allForm.addEventListener("submit", function (e) {
        if (!window.fetch) return;
        e.preventDefault();
        postJSON({action: "org_enable_all"}).then(function () {
          var rows = panel.querySelectorAll("[data-member-row]");
          for (var r = 0; r < rows.length; r++) setRowState(rows[r], true);
          setDomainSwitch(true);
          refreshSummary();
        }).catch(function () { allForm.submit(); });
      });
    }

    var offForm = panel.querySelector("[data-bulk-disable-form]");
    if (offForm) {
      offForm.addEventListener("submit", function (e) {
        if (!window.fetch) return;
        e.preventDefault();
        postJSON({action: "org_disable_others"}).then(function () {
          var rows = panel.querySelectorAll("[data-member-row]");
          for (var r = 0; r < rows.length; r++) {
            if (rows[r].getAttribute("data-is-owner") !== "1") setRowState(rows[r], false);
          }
          setDomainSwitch(false);
          refreshSummary();
        }).catch(function () { offForm.submit(); });
      });
    }
  }
})();
</script>`

func renderOrgAccessHTML(v orgAccessView) template.HTML {
	var buf bytes.Buffer
	_ = orgAccessTmpl.Execute(&buf, v)
	return template.HTML(buf.String())
}
