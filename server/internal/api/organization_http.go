package api

import (
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/23Step/23step/server/internal/tenant"
)

func (s *Server) organizationPage(w http.ResponseWriter, r *http.Request) {
	if s.checkDisabledSession(w, r) {
		return
	}
	p, ok := s.optionalPrincipal(r)
	if !ok {
		if s.beginBrowserLogin(w, r, accountReturnPath(r, "/app/organization")) {
			return
		}
		if wantsJSON(r) {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		s.writeGate(w, r, http.StatusUnauthorized, "Sign in to open organization")
		return
	}
	if !p.Session {
		if wantsJSON(r) {
			writeErr(w, http.StatusForbidden, "a signed-in session is required to open organization")
			return
		}
		s.writeGate(w, r, http.StatusForbidden, s.humanSignInRequired("manage organization"))
		return
	}
	s.renderOrganization(w, r, p, strings.TrimSpace(r.URL.Query().Get("err")))
}

func (s *Server) saveOrganization(w http.ResponseWriter, r *http.Request) {
	p, ok := s.optionalPrincipal(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if !p.Session {
		writeErr(w, http.StatusForbidden, "a signed-in session is required to update organization")
		return
	}
	req, err := readSettingsRequest(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	if !s.csrfOK(p.Email, req.csrf) {
		writeErr(w, http.StatusForbidden, "invalid csrf")
		return
	}
	jsonClient := strings.Contains(r.Header.Get("Content-Type"), "json")
	if !s.accounts.CanManageOrg(r.Context(), p.OrgID, p.Email) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if req.action == "" {
		if jsonClient {
			writeErr(w, http.StatusBadRequest, "action is required")
			return
		}
		http.Redirect(w, r, "/app/organization?err="+url.QueryEscape("action is required"), http.StatusSeeOther)
		return
	}
	s.handleGroupSettingsAction(w, r, p, req, jsonClient, "/app/organization")
}

func (s *Server) renderOrganization(w http.ResponseWriter, r *http.Request, p tenant.Principal, errMsg string) {
	ctx := r.Context()
	org, err := s.accounts.Org(ctx, p.OrgID)
	if err != nil {
		s.fail(w, err)
		return
	}
	canManageOrg := s.accounts.CanManageOrg(ctx, p.OrgID, p.Email)
	planName := org.PlanDisplayName()
	planStatus := strings.TrimSpace(org.PlanStatus)
	if planStatus == "" {
		planStatus = "active"
	}

	var userOrgs []tenant.UserOrg
	if strings.TrimSpace(p.Email) != "" {
		if allOrgs, oerr := s.accounts.ListUserOrgs(ctx, p.Email); oerr == nil {
			for _, uo := range allOrgs {
				if uo.Enabled {
					userOrgs = append(userOrgs, uo)
				}
			}
		}
	}

	members, _ := s.accounts.ListOrgMembers(ctx, p.OrgID)
	teams, _ := s.accounts.ListTeams(ctx, p.OrgID)
	squads, _ := s.accounts.ListSquads(ctx, p.OrgID)

	orgEmails := make([]string, 0, len(members))
	enabledMemberCount := 0
	for _, m := range members {
		orgEmails = append(orgEmails, m.Email)
		if m.Enabled || m.Role == "owner" {
			enabledMemberCount++
		}
	}

	teamMembersByID := make(map[string][]string, len(teams))
	teamViews := make([]teamSettingsView, 0, len(teams))
	var myTeams []string
	meLow := strings.ToLower(strings.TrimSpace(p.Email))
	for _, t := range teams {
		inTeam := make(map[string]bool, len(t.Members))
		for _, em := range t.Members {
			low := strings.ToLower(em)
			inTeam[low] = true
			if low == meLow {
				myTeams = append(myTeams, t.Name)
			}
		}
		var avail []string
		for _, em := range orgEmails {
			if !inTeam[strings.ToLower(em)] {
				avail = append(avail, em)
			}
		}
		teamMembersByID[t.ID] = t.Members
		teamViews = append(teamViews, teamSettingsView{Team: t, AvailableMembers: avail})
	}

	squadViews := make([]squadSettingsView, 0, len(squads))
	var mySquads []string
	for _, sq := range squads {
		inSquad := make(map[string]bool, len(sq.Members))
		for _, em := range sq.Members {
			low := strings.ToLower(em)
			inSquad[low] = true
			if low == meLow {
				label := sq.Name
				if sq.TeamName != "" {
					label += " (" + sq.TeamName + ")"
				}
				mySquads = append(mySquads, label)
			}
		}
		var avail []string
		for _, em := range teamMembersByID[sq.TeamID] {
			if !inSquad[strings.ToLower(em)] {
				avail = append(avail, em)
			}
		}
		squadViews = append(squadViews, squadSettingsView{Squad: sq, AvailableMembers: avail})
	}

	orgIdentities, _ := s.accounts.ListOrgIdentities(ctx, p.OrgID)
	var orgInvites []tenant.OrgInvite
	if canManageOrg {
		orgInvites, _ = s.accounts.ListOrgInvites(ctx, p.OrgID)
	}
	inviteHighlight := ""
	if r != nil && r.URL != nil {
		inviteHighlight = strings.TrimSpace(r.URL.Query().Get("invite_created"))
	}
	viewerRole, _ := s.accounts.MemberRole(ctx, p.OrgID, p.Email)
	viewerIsOwner := viewerRole == "owner"
	_, _, inPerspective := s.perspectiveStatus(r)
	csrfTok := s.csrfToken(p.Email)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", appPageCSP())
	if err := organizationPageTmpl.Execute(w, map[string]any{
		"Org":                org,
		"PlanName":           planName,
		"PlanStatus":         planStatus,
		"UserOrgs":           userOrgs,
		"TotalOrgCount":      len(userOrgs),
		"CanSwitchOrgs":      !inPerspective,
		"CanManageOrg":       canManageOrg,
		"Members":            members,
		"EnabledMemberCount": enabledMemberCount,
		"Teams":              teamViews,
		"Squads":             squadViews,
		"ViewerEmail":        p.Email,
		"ViewerIsOwner":      viewerIsOwner,
		"OrgAccessHTML":      renderOrgAccessHTML(buildOrgAccessData(org, members, p.Email, "/app/organization", csrfTok, orgInvites, func(tok string) string { return s.inviteShareURL(r, tok) }, inviteHighlight, orgIdentities...)),
		"MyTeams":            myTeams,
		"MySquads":           mySquads,
		"HasLocalAuth":       s.hasLocalAuth(),
		"Error":              errMsg,
		"CSRF":               csrfTok,
		"Header":             s.pageHeader(r, "organization"),
	}); err != nil {
		log.Printf("organization page: %v", err)
	}
}

var organizationPageTmpl = template.Must(template.New("organization").Parse(insertSmartlook(strings.Replace(`<!DOCTYPE html><html lang="en"><head>__SMARTLOOK__<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="/favicon.ico" sizes="32x32" type="image/png"><title>Organization · 23step</title>
__APP_HEAD__</head><body>
{{.Header}}
<main class="wrap stack account-page">
  {{if .Error}}<div class="card settings-alert" role="alert">{{.Error}}</div>{{end}}

  <section class="card account-hero">
    <div class="account-hero-head">
      <div class="account-hero-title">
        <span class="kicker">Workspaces &amp; access</span>
        <h1>Organization</h1>
        <p class="account-hero-meta">{{.Org.Name}}{{if .Org.OwnerEmail}} · {{.Org.OwnerEmail}}{{end}} · plan {{.PlanName}} <span class="account-plan-pill">{{.PlanStatus}}</span></p>
      </div>
      <div class="row account-hero-actions">
        <a class="btn ghost btn-sm" href="/app/settings">Settings</a>
        <a class="btn ghost btn-sm" href="/app/billing">Billing &amp; plans →</a>
      </div>
    </div>
    <div class="account-stats" aria-label="Organization summary">
      <div class="account-stat">
        <span class="account-stat-label">Organizations</span>
        <strong class="account-stat-val">{{.TotalOrgCount}}</strong>
      </div>
      <div class="account-stat">
        <span class="account-stat-label">Enabled members</span>
        <strong class="account-stat-val"><span class="account-dot{{if gt .EnabledMemberCount 0}} is-on{{end}}" aria-hidden="true"></span>{{.EnabledMemberCount}} / {{len .Members}}</strong>
      </div>
      <div class="account-stat">
        <span class="account-stat-label">Teams</span>
        <strong class="account-stat-val">{{len .Teams}}</strong>
      </div>
      <div class="account-stat">
        <span class="account-stat-label">Squads</span>
        <strong class="account-stat-val">{{len .Squads}}</strong>
      </div>
    </div>
  </section>

  <section class="card account-keys-card" id="your-organizations">
    <div class="account-section-head">
      <div>
        <div class="account-section-title">
          <h2>Organizations</h2>
          <span class="count-pill">{{.TotalOrgCount}}</span>
        </div>
        <p class="muted account-section-sub">Switch between workspaces, create a new organization for your team or open-source project, or leave organizations you no longer contribute to.</p>
      </div>
      {{if .CanSwitchOrgs}}
      <div class="row">
        <button type="button" class="btn btn-sm" data-org-create-open>+ Create organization</button>
      </div>
      {{end}}
    </div>
    <ul class="org-roster">
      {{range .UserOrgs}}
      <li class="org-member-row">
        <div class="org-member-id">
          <span class="org-member-avatar" aria-hidden="true">{{if eq .OrgID $.Org.ID}}✓{{else}}●{{end}}</span>
          <span class="org-member-email">{{.Name}}</span>
          <span class="badge">{{.Role}}</span>
          <span class="badge">{{.EffectivePlanDisplayName}}</span>
          {{if eq .OrgID $.Org.ID}}<span class="member-state is-on">Active</span>{{end}}
        </div>
        <div class="org-member-actions">
          {{if ne .OrgID $.Org.ID}}
          {{if $.CanSwitchOrgs}}
          <form method="POST" action="/app/orgs/switch" data-org-switch-form>
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="org_id" value="{{.OrgID}}">
            <input type="hidden" name="next" value="/app/organization">
            <button type="submit" class="ghost btn-xs">Switch</button>
          </form>
          {{end}}
          {{else if $.CanManageOrg}}
          <a class="ghost btn btn-xs" href="#org-invites">Manage &amp; invites</a>
          {{end}}
          {{if and $.CanSwitchOrgs (ne .Role "owner")}}
          <form method="POST" action="/app/orgs/leave" data-confirm-leave="{{.Name}}">
            <input type="hidden" name="csrf" value="{{$.CSRF}}">
            <input type="hidden" name="org_id" value="{{.OrgID}}">
            <button type="submit" class="ghost btn-xs danger-ghost">Leave</button>
          </form>
          {{end}}
        </div>
      </li>
      {{end}}
    </ul>
  </section>

  <section class="card" id="org-section">
    <div class="subgroup-head">
      <h2>Organization, Teams &amp; Squads</h2>
      <a class="ghost btn btn-sm" href="https://23step.com/getting-started" target="_blank" rel="noopener">Setup guide</a>
    </div>
    <p class="muted">Your organization includes everyone on the subscription. Control who is enabled across your domain or individually, then optionally designate teams and squads.</p>
    {{if .CanManageOrg}}
    <div class="group-grid">
      <div class="group-block">
        {{.OrgAccessHTML}}
        {{if .HasLocalAuth}}
        <div class="org-invites-box" id="local-users" style="margin-top:16px">
          <div class="subgroup-head">
            <div>
              <h4>Local password accounts</h4>
              <p class="muted" style="margin:3px 0 0;font-size:0.8rem">Create a local email/password user directly or reset a teammate's password. Teammates can also register themselves via any shareable invite link above.</p>
            </div>
          </div>
          <form class="row" method="POST" action="/app/organization/local-users" style="flex-wrap:wrap;gap:8px">
            <input type="hidden" name="csrf" value="{{.CSRF}}">
            <input name="display_name" type="text" placeholder="Name" aria-label="Local user display name">
            <input name="email" type="email" placeholder="teammate@company.com" required aria-label="Local user email">
            <input name="password" type="password" minlength="8" placeholder="Password (min 8 chars)" required aria-label="Local user password">
            <select name="role" aria-label="Local user role">
              <option value="member" selected>Member</option>
              <option value="admin">Admin</option>
            </select>
            <button type="submit" class="btn-sm">Save local user</button>
          </form>
        </div>
        {{end}}
      </div>

      <div class="group-block">
        <h3>Teams ({{len .Teams}})</h3>
        <form class="row" method="POST" action="/app/organization">
          <input type="hidden" name="csrf" value="{{.CSRF}}">
          <input type="hidden" name="action" value="team_create">
          <input name="team_name" placeholder="e.g. Platform, Product" required aria-label="New team name">
          <button type="submit">Create team</button>
        </form>
        {{if not .Teams}}<p class="muted">No teams designated yet.</p>{{end}}
        <div class="subgroups">
          {{range $team := .Teams}}
          <div class="subgroup-card">
            <div class="subgroup-head">
              <strong>{{$team.Name}} <span class="muted">({{len $team.Members}})</span></strong>
              <form method="POST" action="/app/organization">
                <input type="hidden" name="csrf" value="{{$.CSRF}}">
                <input type="hidden" name="action" value="team_delete">
                <input type="hidden" name="team_id" value="{{$team.ID}}">
                <button type="submit" class="ghost btn-xs danger-ghost">Delete team</button>
              </form>
            </div>
            {{if $team.Members}}
            <ul class="member-chips">
              {{range $em := $team.Members}}
              {{$isTeamAdmin := $team.IsAdmin $em}}
              <li class="member-chip">
                <span>{{$em}}</span>
                {{if $isTeamAdmin}}<span class="badge">Team Admin</span>{{end}}
                <form method="POST" action="/app/organization">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="team_set_member_role">
                  <input type="hidden" name="team_id" value="{{$team.ID}}">
                  <input type="hidden" name="email" value="{{$em}}">
                  <input type="hidden" name="role" value="{{if $isTeamAdmin}}member{{else}}admin{{end}}">
                  <button type="submit" class="ghost btn-xs">{{if $isTeamAdmin}}Revoke admin{{else}}Make admin{{end}}</button>
                </form>
                <form method="POST" action="/app/organization" data-confirm-remove data-confirm-title="Remove user from team?" data-confirm-message="Are you sure you want to remove {{$em}} from {{$team.Name}}? They will also be removed from any squads in this team." data-confirm-target="{{$em}}" data-confirm-scope="Team: {{$team.Name}}" data-confirm-cta="Remove from team">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="team_remove_member">
                  <input type="hidden" name="team_id" value="{{$team.ID}}">
                  <input type="hidden" name="email" value="{{$em}}">
                  <button type="submit" class="ghost btn-xs danger-ghost" aria-label="Remove {{$em}} from {{$team.Name}}">Remove</button>
                </form>
              </li>
              {{end}}
            </ul>
            {{else}}
            <p class="muted">No members designated in this team yet.</p>
            {{end}}
            {{if $team.AvailableMembers}}
            <form class="row" method="POST" action="/app/organization">
              <input type="hidden" name="csrf" value="{{$.CSRF}}">
              <input type="hidden" name="action" value="team_add_member">
              <input type="hidden" name="team_id" value="{{$team.ID}}">
              <select name="email" aria-label="Add org member to {{$team.Name}}">
                {{range $team.AvailableMembers}}<option value="{{.}}">{{.}}</option>{{end}}
              </select>
              <button type="submit" class="ghost btn-sm">Add to team</button>
            </form>
            {{end}}
          </div>
          {{end}}
        </div>
      </div>

      <div class="group-block">
        <h3>Squads ({{len .Squads}})</h3>
        {{if .Teams}}
        <form class="row" method="POST" action="/app/organization">
          <input type="hidden" name="csrf" value="{{.CSRF}}">
          <input type="hidden" name="action" value="squad_create">
          <select name="team_id" aria-label="Parent team for new squad">
            {{range .Teams}}<option value="{{.ID}}">{{.Name}}</option>{{end}}
          </select>
          <input name="squad_name" placeholder="e.g. Checkout, Infra" required aria-label="New squad name">
          <button type="submit">Create squad</button>
        </form>
        {{else}}
        <p class="muted">Create a team above to designate squads from its members.</p>
        {{end}}
        {{if and .Teams (not .Squads)}}<p class="muted">No squads designated yet.</p>{{end}}
        <div class="subgroups">
          {{range $squad := .Squads}}
          <div class="subgroup-card">
            <div class="subgroup-head">
              <strong>{{$squad.Name}} <span class="badge">Team: {{$squad.TeamName}}</span> <span class="muted">({{len $squad.Members}})</span></strong>
              <form method="POST" action="/app/organization">
                <input type="hidden" name="csrf" value="{{$.CSRF}}">
                <input type="hidden" name="action" value="squad_delete">
                <input type="hidden" name="squad_id" value="{{$squad.ID}}">
                <button type="submit" class="ghost btn-xs danger-ghost">Delete squad</button>
              </form>
            </div>
            {{if $squad.Members}}
            <ul class="member-chips">
              {{range $em := $squad.Members}}
              <li class="member-chip">
                <span>{{$em}}</span>
                <form method="POST" action="/app/organization" data-confirm-remove data-confirm-title="Remove user from squad?" data-confirm-message="Are you sure you want to remove {{$em}} from {{$squad.Name}}?" data-confirm-target="{{$em}}" data-confirm-scope="Squad: {{$squad.Name}}" data-confirm-cta="Remove from squad">
                  <input type="hidden" name="csrf" value="{{$.CSRF}}">
                  <input type="hidden" name="action" value="squad_remove_member">
                  <input type="hidden" name="squad_id" value="{{$squad.ID}}">
                  <input type="hidden" name="email" value="{{$em}}">
                  <button type="submit" class="ghost btn-xs danger-ghost" aria-label="Remove {{$em}} from {{$squad.Name}}">Remove</button>
                </form>
              </li>
              {{end}}
            </ul>
            {{else}}
            <p class="muted">No team members designated in this squad yet.</p>
            {{end}}
            {{if $squad.AvailableMembers}}
            <form class="row" method="POST" action="/app/organization">
              <input type="hidden" name="csrf" value="{{$.CSRF}}">
              <input type="hidden" name="action" value="squad_add_member">
              <input type="hidden" name="squad_id" value="{{$squad.ID}}">
              <select name="email" aria-label="Add team member to {{$squad.Name}}">
                {{range $squad.AvailableMembers}}<option value="{{.}}">{{.}}</option>{{end}}
              </select>
              <button type="submit" class="ghost btn-sm">Add to squad</button>
            </form>
            {{else}}
            <p class="muted">Add members to {{$squad.TeamName}} to designate them into this squad.</p>
            {{end}}
          </div>
          {{end}}
        </div>
      </div>
    </div>
    {{else}}
    <p>Organization: <strong>{{.Org.Name}}</strong> ({{len .Members}} {{if eq (len .Members) 1}}member{{else}}members{{end}})</p>
    <p>Your teams: {{if .MyTeams}}{{range $i, $n := .MyTeams}}{{if $i}}, {{end}}<strong>{{$n}}</strong>{{end}}{{else}}<span class="muted">None assigned</span>{{end}}</p>
    <p>Your squads: {{if .MySquads}}{{range $i, $n := .MySquads}}{{if $i}}, {{end}}<strong>{{$n}}</strong>{{end}}{{else}}<span class="muted">None assigned</span>{{end}}</p>
    <p class="muted">Only an org owner or admin can change organization, team, and squad designations.</p>
    {{if and .CanSwitchOrgs (not .ViewerIsOwner)}}
    <div class="org-leave-bar">
      <span class="muted" style="font-size:0.8125rem">No longer contributing to <strong>{{.Org.Name}}</strong>?</span>
      <form method="POST" action="/app/orgs/leave" data-confirm-leave="{{.Org.Name}}">
        <input type="hidden" name="csrf" value="{{.CSRF}}">
        <input type="hidden" name="org_id" value="{{.Org.ID}}">
        <button type="submit" class="ghost btn-xs danger-ghost">Leave organization</button>
      </form>
    </div>
    {{end}}
    {{end}}
  </section>

  {{if .CanManageOrg}}
  <dialog id="confirm-remove-user-dialog" class="confirm" aria-labelledby="confirm-remove-user-title" aria-describedby="confirm-remove-user-msg">
    <div class="confirm-head">
      <span class="confirm-icon" aria-hidden="true"><svg viewBox="0 0 16 16"><circle cx="6.25" cy="5" r="2.5" fill="none" stroke="currentColor" stroke-width="1.4"/><path d="M1.75 13.25a4.5 4.5 0 0 1 9 0M11 7.5h3.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/></svg></span>
      <div>
        <h2 id="confirm-remove-user-title">Are you sure?</h2>
        <p class="muted confirm-sub" id="confirm-remove-user-msg"></p>
      </div>
    </div>
    <ul class="confirm-list" id="confirm-remove-user-target" hidden>
      <li>
        <span class="confirm-item-title" id="confirm-remove-user-email"></span>
        <span class="confirm-item-meta"><span class="confirm-item-count" id="confirm-remove-user-scope"></span></span>
      </li>
    </ul>
    <div class="confirm-actions">
      <button type="button" class="ghost" data-confirm-cancel>Cancel</button>
      <button type="button" class="bad btn-confirm-del" data-confirm-accept>Remove user</button>
    </div>
  </dialog>
  <script>
  (function () {
    var dlg = document.getElementById("confirm-remove-user-dialog");
    if (!dlg || dlg.getAttribute("data-confirm-bound") === "1") return;
    dlg.setAttribute("data-confirm-bound", "1");

    var titleEl = document.getElementById("confirm-remove-user-title");
    var msgEl = document.getElementById("confirm-remove-user-msg");
    var targetList = document.getElementById("confirm-remove-user-target");
    var emailEl = document.getElementById("confirm-remove-user-email");
    var scopeEl = document.getElementById("confirm-remove-user-scope");
    var cancelBtn = dlg.querySelector("[data-confirm-cancel]");
    var acceptBtn = dlg.querySelector("[data-confirm-accept]");
    var pendingForm = null;
    var triggerEl = null;

    function closeDialog() {
      if (typeof dlg.close === "function" && dlg.open) {
        dlg.close();
      } else {
        dlg.removeAttribute("open");
        var restore = triggerEl;
        pendingForm = null;
        triggerEl = null;
        if (restore && typeof restore.focus === "function") {
          try { restore.focus(); } catch (e) {}
        }
      }
    }

    dlg.addEventListener("close", function () {
      // HTMLDialogElement.close() sets dlg.open=false synchronously and queues
      // the "close" event asynchronously. If the dialog was immediately re-opened
      // before the stale event ran, do not wipe the new pendingForm or steal focus.
      if (dlg.open) return;
      var restore = triggerEl;
      pendingForm = null;
      triggerEl = null;
      if (restore && typeof restore.focus === "function") {
        try { restore.focus(); } catch (e) {}
      }
    });

    dlg.addEventListener("click", function (ev) {
      if (ev.target !== dlg) return;
      var r = dlg.getBoundingClientRect();
      if (ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom) {
        closeDialog();
      }
    });

    if (cancelBtn) {
      cancelBtn.addEventListener("click", function () {
        closeDialog();
      });
    }

    if (acceptBtn) {
      acceptBtn.addEventListener("click", function () {
        var form = pendingForm;
        if (!form) {
          closeDialog();
          return;
        }
        pendingForm = null;
        triggerEl = null;
        acceptBtn.disabled = true;
        acceptBtn.setAttribute("aria-busy", "true");
        if (typeof dlg.close === "function" && dlg.open) {
          dlg.close();
        } else {
          dlg.removeAttribute("open");
        }
        form.setAttribute("data-confirm-approved", "1");
        if (typeof form.requestSubmit === "function") {
          form.requestSubmit();
        } else {
          if (window.__step23SoftNav && typeof window.__step23SoftNav.clearCache === "function") {
            window.__step23SoftNav.clearCache();
          }
          form.submit();
        }
      });
    }

    function openConfirm(form, submitter) {
      pendingForm = form;
      triggerEl = submitter || document.activeElement;
      if (titleEl) {
        titleEl.textContent = form.getAttribute("data-confirm-title") || "Are you sure?";
      }
      if (msgEl) {
        msgEl.textContent = form.getAttribute("data-confirm-message") || "Are you sure you want to remove this user?";
      }
      var target = form.getAttribute("data-confirm-target") || "";
      var scope = form.getAttribute("data-confirm-scope") || "";
      if (targetList && emailEl && scopeEl) {
        if (target) {
          emailEl.textContent = target;
          scopeEl.textContent = scope;
          scopeEl.hidden = !scope;
          targetList.hidden = false;
        } else {
          targetList.hidden = true;
        }
      }
      if (acceptBtn) {
        acceptBtn.disabled = false;
        acceptBtn.removeAttribute("aria-busy");
        acceptBtn.textContent = form.getAttribute("data-confirm-cta") || "Remove";
      }
      if (typeof dlg.showModal === "function") {
        if (!dlg.open) dlg.showModal();
      } else {
        dlg.setAttribute("open", "open");
      }
      if (cancelBtn && typeof cancelBtn.focus === "function") {
        cancelBtn.focus();
      }
    }

    var forms = document.querySelectorAll("form[data-confirm-remove]");
    for (var i = 0; i < forms.length; i++) {
      (function (form) {
        if (form.getAttribute("data-confirm-bound") === "1") return;
        form.setAttribute("data-confirm-bound", "1");
        form.addEventListener("submit", function (ev) {
          if (form.getAttribute("data-confirm-approved") === "1") {
            form.removeAttribute("data-confirm-approved");
            return;
          }
          ev.preventDefault();
          openConfirm(form, ev.submitter || form.querySelector('button[type="submit"]'));
        });
      })(forms[i]);
    }
  })();
  </script>
  {{end}}
</main>
</body></html>`, "__APP_HEAD__", appHeadLinks, 1))))
