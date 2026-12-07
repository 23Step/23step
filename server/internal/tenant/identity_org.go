package tenant

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"
)

const (
	// Identity providers stored in org_identities for automatic company org resolution.
	// Google Workspace uses ProviderGoogleHD (subject = verified hd claim).
	// Microsoft Entra ID uses ProviderMicrosoftTID (subject = tenant UUID tid).
	// Okta uses ProviderOktaOrg (subject = canonical issuer URL).
	// ProviderVerifiedDomain links verified corporate domains across IdPs so an org
	// moving from Google Workspace to Okta or Microsoft Entra resolves to the same org.
	ProviderGoogleHD       = "google_hd"
	ProviderMicrosoftTID   = "microsoft_tid"
	ProviderOktaOrg        = "okta_org"
	ProviderVerifiedDomain = "verified_domain"

	// MicrosoftConsumerTenantID is Entra's public consumer tenant (outlook.com, live.com, xbox, etc.).
	// Logins from this tenant never form a shared company org.
	MicrosoftConsumerTenantID = "9188040d-6c67-4c5b-b112-36a304b66dad"
)

var consumerDomains = map[string]bool{
	"gmail.com":      true,
	"googlemail.com": true,
	"outlook.com":    true,
	"hotmail.com":    true,
	"live.com":       true,
	"msn.com":        true,
	"yahoo.com":      true,
	"ymail.com":      true,
	"icloud.com":     true,
	"me.com":         true,
	"mac.com":        true,
	"proton.me":      true,
	"protonmail.com": true,
	"pm.me":          true,
	"aol.com":        true,
	"fastmail.com":   true,
	"gmx.com":        true,
	"mail.com":       true,
}

// OrgIdentity represents an external IdP tenant or verified domain bound to an org.
type OrgIdentity struct {
	Provider  string
	Subject   string
	OrgID     string
	Domain    string
	CreatedAt string
}

// IdentityLogin carries verified identity claims from an OIDC provider.
type IdentityLogin struct {
	Email    string
	Provider string
	Subject  string
	Domain   string
}

// DisabledMemberError is returned when a user belongs to an organization whose
// admin has not enabled their account (or toggled it off).
type DisabledMemberError struct {
	OrgID      string
	OrgName    string
	OwnerEmail string
	Email      string
}

func (e *DisabledMemberError) Error() string {
	if e == nil || e.OrgName == "" {
		return ErrMemberDisabled.Error()
	}
	return "member is disabled in " + e.OrgName
}

func (e *DisabledMemberError) Unwrap() error {
	return ErrMemberDisabled
}

func (d *DB) disabledMemberErr(ctx context.Context, orgID, email string) error {
	out := &DisabledMemberError{OrgID: orgID, Email: email}
	if org, err := d.Org(ctx, orgID); err == nil {
		out.OrgName = org.Name
		out.OwnerEmail = org.OwnerEmail
	}
	return out
}

// NormalizeCompanyDomain validates and normalizes a corporate domain name.
// Returns "" for empty, malformed, or consumer email domains (such as gmail.com).
func NormalizeCompanyDomain(raw string) string {
	dom := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@")))
	dom = strings.TrimSuffix(dom, ".")
	if dom == "" || len(dom) > 253 || consumerDomains[dom] {
		return ""
	}
	labels := strings.Split(dom, ".")
	if len(labels) < 2 {
		return ""
	}
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 || lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return ""
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return ""
			}
		}
	}
	return dom
}

func emailDomainPart(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return ""
	}
	return NormalizeCompanyDomain(email[at+1:])
}

// GoogleIdentityLogin builds an IdentityLogin from a verified Google ID token.
// Workspace accounts carry a non-empty hd claim; personal Gmail accounts have hd="".
func GoogleIdentityLogin(email, hd string) IdentityLogin {
	cleanHD := NormalizeCompanyDomain(hd)
	if cleanHD == "" {
		return IdentityLogin{Email: email}
	}
	return IdentityLogin{
		Email:    email,
		Provider: ProviderGoogleHD,
		Subject:  cleanHD,
		Domain:   cleanHD,
	}
}

// MicrosoftIdentityLogin builds an IdentityLogin for a verified Microsoft Entra ID login.
// Consumer Microsoft accounts (MicrosoftConsumerTenantID) map to personal logins.
func MicrosoftIdentityLogin(email, tid, verifiedDomain string) IdentityLogin {
	tid = strings.ToLower(strings.TrimSpace(tid))
	if tid == "" || tid == MicrosoftConsumerTenantID {
		return IdentityLogin{Email: email}
	}
	dom := NormalizeCompanyDomain(verifiedDomain)
	return IdentityLogin{
		Email:    email,
		Provider: ProviderMicrosoftTID,
		Subject:  tid,
		Domain:   dom,
	}
}

// OktaIdentityLogin builds an IdentityLogin for a verified Okta org OIDC login.
func OktaIdentityLogin(email, issuerURL, verifiedDomain string) IdentityLogin {
	raw := strings.TrimSpace(issuerURL)
	if raw == "" {
		return IdentityLogin{Email: email}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return IdentityLogin{Email: email}
	}
	canon := "https://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
	dom := NormalizeCompanyDomain(verifiedDomain)
	return IdentityLogin{
		Email:    email,
		Provider: ProviderOktaOrg,
		Subject:  canon,
		Domain:   dom,
	}
}

// EnsureIdentityOrg resolves or creates an organization for a verified OIDC login.
//   - Corporate logins (Google Workspace hd, Microsoft Entra tid, Okta org) resolve to a
//     shared organization via org_identities (matching IdP subject or verified domain).
//     New coworkers are enabled automatically only when org.AutoEnableDomain ("All") is on;
//     otherwise they are recorded with enabled=0 and DisabledMemberError is returned.
//   - Personal logins (e.g. consumer Gmail without hd) join an existing org if pre-invited
//     or create an isolated personal organization with onboarding_completed=0.
func (d *DB) EnsureIdentityOrg(ctx context.Context, in IdentityLogin) (Principal, bool, error) {
	email, err := cleanMemberEmail(in.Email)
	if err != nil {
		return Principal{}, false, err
	}
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	subject := strings.ToLower(strings.TrimSpace(in.Subject))
	domain := NormalizeCompanyDomain(in.Domain)

	if provider == ProviderGoogleHD {
		subject = NormalizeCompanyDomain(subject)
		domain = subject
	}
	if provider == ProviderMicrosoftTID && subject == MicrosoftConsumerTenantID {
		provider = ""
		subject = ""
		domain = ""
	}
	if provider == "" || subject == "" {
		return d.ensurePersonalIdentityOrg(ctx, email)
	}

	for attempt := 0; attempt < 2; attempt++ {
		orgID, err := d.lookupIdentityOrg(ctx, provider, subject, domain)
		if err != nil {
			return Principal{}, false, err
		}
		if orgID == "" {
			// Upgrade an existing org already owned by this corporate email (such as SeedOrgID)
			// before minting a duplicate org for the same company.
			orgID, err = d.adoptExistingOwnedDomainOrg(ctx, email, domain)
			if err != nil {
				return Principal{}, false, err
			}
		}
		if orgID != "" {
			p, err := d.joinExistingIdentityOrg(ctx, orgID, email, provider, subject, domain)
			return p, false, err
		}

		createdID, conflict, err := d.createIdentityOrg(ctx, email, provider, subject, domain)
		if err != nil {
			return Principal{}, false, err
		}
		if conflict {
			continue
		}
		p, err := d.PrincipalForEmail(ctx, email)
		return p, createdID != "", err
	}
	return Principal{}, false, errors.New("concurrent organization creation conflict")
}

func (d *DB) lookupIdentityOrg(ctx context.Context, provider, subject, domain string) (string, error) {
	tx, err := d.beginFlags(ctx, "", map[string]string{"identity_lookup": "1"})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	var orgID string
	err = tx.QueryRowContext(ctx, d.rebind(`
		SELECT org_id FROM org_identities WHERE provider = ? AND subject = ?`), provider, subject).Scan(&orgID)
	if err == nil && orgID != "" {
		return orgID, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if domain != "" {
		err = tx.QueryRowContext(ctx, d.rebind(`
			SELECT org_id FROM org_identities WHERE provider = ? AND subject = ?`), ProviderVerifiedDomain, domain).Scan(&orgID)
		if err == nil && orgID != "" {
			return orgID, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	return "", nil
}

func (d *DB) adoptExistingOwnedDomainOrg(ctx context.Context, email, domain string) (string, error) {
	if domain == "" || emailDomainPart(email) != domain {
		return "", nil
	}
	tx, err := d.beginFlags(ctx, "", map[string]string{"member_lookup": "1"})
	if err != nil {
		return "", err
	}
	var orgID, role string
	err = tx.QueryRowContext(ctx, d.rebind(`
		SELECT org_id, role FROM members WHERE lower(email) = ? AND role = 'owner' LIMIT 1`), email).Scan(&orgID, &role)
	_ = tx.Rollback()
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	org, err := d.Org(ctx, orgID)
	if err != nil {
		return "", nil
	}
	if org.PrimaryDomain != "" && org.PrimaryDomain != domain {
		return "", nil
	}
	return orgID, nil
}

func (d *DB) joinExistingIdentityOrg(ctx context.Context, orgID, email, provider, subject, domain string) (Principal, error) {
	org, err := d.Org(ctx, orgID)
	if err != nil {
		return Principal{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.begin(ctx, orgID)
	if err != nil {
		return Principal{}, err
	}
	defer tx.Rollback()

	if org.PrimaryDomain == "" && domain != "" {
		if _, err := tx.ExecContext(ctx, d.rebind(`UPDATE orgs SET primary_domain = ? WHERE id = ? AND primary_domain = ''`), domain, orgID); err != nil {
			return Principal{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO org_identities (provider, subject, org_id, domain, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(provider, subject) DO NOTHING`), provider, subject, orgID, domain, now); err != nil {
		return Principal{}, err
	}
	if domain != "" && provider != ProviderVerifiedDomain {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO org_identities (provider, subject, org_id, domain, created_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(provider, subject) DO NOTHING`), ProviderVerifiedDomain, domain, orgID, domain, now); err != nil {
			return Principal{}, err
		}
	}

	var role string
	var enabled int
	err = tx.QueryRowContext(ctx, d.rebind(`SELECT role, enabled FROM members WHERE org_id = ? AND lower(email) = ?`), orgID, email).Scan(&role, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		enabled = boolInt(org.AutoEnableDomain)
		if enabled == 1 {
			if seatLimit := org.PlanSeatLimit(); seatLimit > 0 {
				curEnabled, cerr := d.countEnabledMembersTx(ctx, tx, orgID)
				if cerr != nil {
					return Principal{}, cerr
				}
				if curEnabled >= seatLimit {
					enabled = 0
				}
			}
		}
		role = "member"
		if _, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, 'member', ?)
			ON CONFLICT(org_id, email) DO NOTHING`), orgID, email, enabled); err != nil {
			return Principal{}, err
		}
	} else if err != nil {
		return Principal{}, err
	}

	if err := tx.Commit(); err != nil {
		return Principal{}, err
	}
	if enabled == 0 && role != "owner" {
		return Principal{}, &DisabledMemberError{
			OrgID:      org.ID,
			OrgName:    org.Name,
			OwnerEmail: org.OwnerEmail,
			Email:      email,
		}
	}
	return Principal{
		UserID:  email,
		OrgID:   orgID,
		Email:   email,
		Session: true,
		Scopes:  map[string]bool{ScopeRead: true, ScopeWrite: true, ScopeUI: true},
	}, nil
}

func (d *DB) createIdentityOrg(ctx context.Context, email, provider, subject, domain string) (string, bool, error) {
	id := "org_" + hex.EncodeToString(mustRand(8))
	name := domain
	if name == "" {
		name = email
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := d.begin(ctx, id)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO orgs (id, name, owner_email, plan, plan_status, primary_domain, auto_enable_domain, onboarding_completed)
		VALUES (?, ?, ?, 'free', 'active', ?, 0, 0)`), id, name, email, domain); err != nil {
		return "", false, err
	}
	res, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO org_identities (provider, subject, org_id, domain, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(provider, subject) DO NOTHING`), provider, subject, id, domain, now)
	if err != nil {
		return "", false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", true, nil
	}
	if domain != "" && provider != ProviderVerifiedDomain {
		resDom, err := tx.ExecContext(ctx, d.rebind(`
			INSERT INTO org_identities (provider, subject, org_id, domain, created_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(provider, subject) DO NOTHING`), ProviderVerifiedDomain, domain, id, domain, now)
		if err != nil {
			return "", false, err
		}
		if n, _ := resDom.RowsAffected(); n == 0 {
			return "", true, nil
		}
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, 'owner', 1)`), id, email); err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return id, false, nil
}

func (d *DB) ensurePersonalIdentityOrg(ctx context.Context, email string) (Principal, bool, error) {
	p, err := d.PrincipalForEmail(ctx, email)
	if err == nil {
		return p, false, nil
	}
	if errors.Is(err, ErrMemberDisabled) {
		return Principal{}, false, err
	}
	if !errors.Is(err, ErrNotFound) {
		return Principal{}, false, err
	}
	id := "org_" + hex.EncodeToString(mustRand(8))
	tx, err := d.begin(ctx, id)
	if err != nil {
		return Principal{}, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO orgs (id, name, owner_email, plan, plan_status, primary_domain, auto_enable_domain, onboarding_completed)
		VALUES (?, ?, ?, 'free', 'active', '', 0, 0)`), id, email, email); err != nil {
		return Principal{}, false, err
	}
	if _, err := tx.ExecContext(ctx, d.rebind(`
		INSERT INTO members (org_id, email, role, enabled) VALUES (?, ?, 'owner', 1)`), id, email); err != nil {
		return Principal{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Principal{}, false, err
	}
	p, err = d.PrincipalForEmail(ctx, email)
	return p, true, err
}

// ListOrgIdentities returns all external IdP bindings (Google hd, Microsoft tid, Okta org, verified domains) for orgID.
func (d *DB) ListOrgIdentities(ctx context.Context, orgID string) ([]OrgIdentity, error) {
	var out []OrgIdentity
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT provider, subject, org_id, domain, created_at
			FROM org_identities
			WHERE org_id = ?
			ORDER BY provider, subject`), orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item OrgIdentity
			if err := rows.Scan(&item.Provider, &item.Subject, &item.OrgID, &item.Domain, &item.CreatedAt); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}
