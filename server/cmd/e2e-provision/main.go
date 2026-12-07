// Command e2e-provision idempotently provisions a dedicated E2E test organization
// ("23step E2E", owned by e2e-bot@23step.com on the Team plan with 7-day retention)
// in the dev 23step database, optionally rotates/mints scoped st_ API keys and a
// short-lived browser session cookie for Playwright onboarding UI tests, and writes
// the resulting JSON to stdout or a private GCS handoff object (--gcs-out) without
// printing secrets to Cloud Run logs.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/storage"

	"github.com/23Step/23step/server/internal/tenant"
)

type memberCredentials struct {
	Role          string   `json:"role"`
	Email         string   `json:"email"`
	Teams         []string `json:"teams,omitempty"`
	Squads        []string `json:"squads,omitempty"`
	WriteKey      string   `json:"write_key,omitempty"`
	ReadKey       string   `json:"read_key,omitempty"`
	RWUIKey       string   `json:"rw_ui_key,omitempty"`
	SessionCookie string   `json:"session_cookie,omitempty"`
}

type provisionOutput struct {
	OrgID         string                       `json:"org_id"`
	OrgName       string                       `json:"org_name"`
	OwnerEmail    string                       `json:"owner_email"`
	Plan          string                       `json:"plan"`
	RetentionDays int                          `json:"retention_days"`
	Topology      string                       `json:"topology,omitempty"`
	WriteKey      string                       `json:"write_key,omitempty"`
	ReadKey       string                       `json:"read_key,omitempty"`
	RWUIKey       string                       `json:"rw_ui_key,omitempty"`
	SessionCookie string                       `json:"session_cookie,omitempty"`
	Teams         map[string]string            `json:"teams,omitempty"`
	Squads        map[string]string            `json:"squads,omitempty"`
	Members       map[string]memberCredentials `json:"members,omitempty"`
}

type provisionOptions struct {
	Driver        string
	DSN           string
	OrgName       string
	OwnerEmail    string
	ActorEmail    string
	Plan          string
	RetentionDays int
	MintKeys      bool
	SessionSecret string
	FallbackToken string
	SessionTTL    time.Duration
	Topology      string
}

func signBrowserSession(sessionSecret, fallbackToken, email string, ttl time.Duration) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || (sessionSecret == "" && fallbackToken == "") {
		return ""
	}
	var key [32]byte
	if sessionSecret != "" {
		key = sha256.Sum256([]byte(sessionSecret))
	} else {
		key = sha256.Sum256([]byte("step23-session:" + fallbackToken))
	}
	exp := time.Now().UTC().Add(ttl).Unix()
	payload := email + "\n" + strconv.FormatInt(exp, 10)
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func run(ctx context.Context, driver, dsn, orgName, ownerEmail, actorEmail, plan string, retentionDays int, mintKeys bool, sessionSecret, fallbackToken string, sessionTTL time.Duration) (provisionOutput, error) {
	return runWithOptions(ctx, provisionOptions{
		Driver:        driver,
		DSN:           dsn,
		OrgName:       orgName,
		OwnerEmail:    ownerEmail,
		ActorEmail:    actorEmail,
		Plan:          plan,
		RetentionDays: retentionDays,
		MintKeys:      mintKeys,
		SessionSecret: sessionSecret,
		FallbackToken: fallbackToken,
		SessionTTL:    sessionTTL,
	})
}

func runWithOptions(ctx context.Context, opts provisionOptions) (provisionOutput, error) {
	var db *tenant.DB
	var err error
	if opts.Driver == "sqlite" {
		db, err = tenant.Open("sqlite", opts.DSN)
	} else {
		db, err = tenant.Connect(opts.Driver, opts.DSN)
	}
	if err != nil {
		return provisionOutput{}, fmt.Errorf("connect db: %w", err)
	}
	defer db.Close()

	ownerEmail := strings.ToLower(strings.TrimSpace(opts.OwnerEmail))
	orgName := strings.TrimSpace(opts.OrgName)
	plan := strings.TrimSpace(opts.Plan)
	topology := strings.ToLower(strings.TrimSpace(opts.Topology))
	if plan == "" {
		plan = "team"
	}
	retentionDays := opts.RetentionDays
	if retentionDays < tenant.RetentionMin {
		retentionDays = 7
	}
	if topology != "" && topology != "live-widget" {
		return provisionOutput{}, fmt.Errorf("unsupported --topology %q (expected empty or live-widget)", topology)
	}

	orgs, err := db.AdminListOrgs(ctx, tenant.AdminOrgFilter{Query: ownerEmail, Limit: 50})
	if err != nil {
		return provisionOutput{}, fmt.Errorf("list orgs: %w", err)
	}
	var targetOrg tenant.Org
	found := false
	for _, summary := range orgs {
		if strings.EqualFold(summary.Org.OwnerEmail, ownerEmail) {
			targetOrg = summary.Org
			found = true
			break
		}
	}
	if !found {
		targetOrg, err = db.AdminCreateOrg(ctx, opts.ActorEmail, orgName, ownerEmail, plan)
		if err != nil {
			return provisionOutput{}, fmt.Errorf("create org: %w", err)
		}
	}

	if targetOrg.Plan != plan || targetOrg.PlanStatus != "active" {
		if err := db.AdminSetOrgPlan(ctx, opts.ActorEmail, targetOrg.ID, plan, "active", nil, nil); err != nil {
			return provisionOutput{}, fmt.Errorf("set org plan: %w", err)
		}
	}
	days := retentionDays
	if err := db.AdminSetOrgRetention(ctx, opts.ActorEmail, targetOrg.ID, &days); err != nil {
		return provisionOutput{}, fmt.Errorf("set org retention: %w", err)
	}
	_ = db.AdminResetMeters(ctx, opts.ActorEmail, targetOrg.ID)

	p, err := db.PrincipalForPerspective(ctx, ownerEmail, targetOrg.ID)
	if err != nil {
		return provisionOutput{}, fmt.Errorf("principal for perspective: %w", err)
	}
	if orgName != "" && targetOrg.Name != orgName {
		if err := db.RenameOrg(ctx, p, orgName); err != nil {
			return provisionOutput{}, fmt.Errorf("rename org: %w", err)
		}
	}

	out := provisionOutput{
		OrgID:         targetOrg.ID,
		OrgName:       orgName,
		OwnerEmail:    ownerEmail,
		Plan:          plan,
		RetentionDays: retentionDays,
		Topology:      topology,
		SessionCookie: signBrowserSession(opts.SessionSecret, opts.FallbackToken, ownerEmail, opts.SessionTTL),
	}

	if opts.MintKeys {
		existing, err := db.ListKeys(ctx, p)
		if err != nil {
			return provisionOutput{}, fmt.Errorf("list keys: %w", err)
		}
		for _, k := range existing {
			if !k.Revoked && strings.HasPrefix(k.Name, "e2e-auto-") {
				_ = db.RevokeKey(ctx, p, k.ID)
			}
		}
		writePlain, _, err := db.CreateKey(ctx, p, "e2e-auto-write", []string{tenant.ScopeWrite})
		if err != nil {
			return provisionOutput{}, fmt.Errorf("mint write key: %w", err)
		}
		readPlain, _, err := db.CreateKey(ctx, p, "e2e-auto-read", []string{tenant.ScopeRead})
		if err != nil {
			return provisionOutput{}, fmt.Errorf("mint read key: %w", err)
		}
		rwUIPlain, _, err := db.CreateKey(ctx, p, "e2e-auto-rw-ui", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeUI})
		if err != nil {
			return provisionOutput{}, fmt.Errorf("mint rw+ui key: %w", err)
		}
		out.WriteKey = writePlain
		out.ReadKey = readPlain
		out.RWUIKey = rwUIPlain
	}

	if topology == "live-widget" {
		if err := provisionLiveWidgetTopology(ctx, db, p, opts, &out); err != nil {
			return provisionOutput{}, fmt.Errorf("provision live-widget topology: %w", err)
		}
	}

	return out, nil
}

func provisionLiveWidgetTopology(ctx context.Context, db *tenant.DB, ownerP tenant.Principal, opts provisionOptions, out *provisionOutput) error {
	if err := db.SetDefaultVisibility(ctx, ownerP, "private"); err != nil {
		return fmt.Errorf("set default visibility: %w", err)
	}

	type memberSpec struct {
		Role   string
		Email  string
		Teams  []string
		Squads []string
	}
	specs := []memberSpec{
		{
			Role:   "owner",
			Email:  out.OwnerEmail,
			Teams:  []string{"Core Engineering"},
			Squads: []string{"Checkout"},
		},
		{
			Role:   "squadmate",
			Email:  "e2e-live-widget-squad@23step.com",
			Teams:  []string{"Core Engineering"},
			Squads: []string{"Checkout"},
		},
		{
			Role:   "teammate",
			Email:  "e2e-live-widget-team@23step.com",
			Teams:  []string{"Core Engineering"},
			Squads: []string{"Payments"},
		},
		{
			Role:   "orgonly",
			Email:  "e2e-live-widget-org@23step.com",
			Teams:  []string{"Platform"},
			Squads: []string{"Infra"},
		},
	}

	existingMembers, err := db.ListOrgMembers(ctx, ownerP.OrgID)
	if err != nil {
		return fmt.Errorf("list org members: %w", err)
	}
	enabledMembers := make(map[string]bool, len(existingMembers))
	for _, em := range existingMembers {
		if em.Enabled {
			enabledMembers[strings.ToLower(strings.TrimSpace(em.Email))] = true
		}
	}
	var toAddMembers []string
	for _, m := range specs {
		if m.Role == "owner" || enabledMembers[m.Email] {
			continue
		}
		toAddMembers = append(toAddMembers, m.Email)
	}
	if len(toAddMembers) > 0 {
		if _, err := db.AddOrgMembers(ctx, ownerP, strings.Join(toAddMembers, ","), true); err != nil {
			return fmt.Errorf("add org members %v: %w", toAddMembers, err)
		}
	}

	existingTeams, err := db.ListTeams(ctx, ownerP.OrgID)
	if err != nil {
		return fmt.Errorf("list teams: %w", err)
	}
	teamByName := make(map[string]tenant.Team, len(existingTeams))
	for _, tm := range existingTeams {
		teamByName[strings.ToLower(strings.TrimSpace(tm.Name))] = tm
	}
	ensureTeam := func(name string) (tenant.Team, error) {
		key := strings.ToLower(strings.TrimSpace(name))
		if tm, ok := teamByName[key]; ok {
			return tm, nil
		}
		created, err := db.CreateTeam(ctx, ownerP, name)
		if err != nil {
			return tenant.Team{}, fmt.Errorf("create team %s: %w", name, err)
		}
		teamByName[key] = created
		return created, nil
	}

	coreTeam, err := ensureTeam("Core Engineering")
	if err != nil {
		return err
	}
	platformTeam, err := ensureTeam("Platform")
	if err != nil {
		return err
	}
	coreTeamID := coreTeam.ID
	platformTeamID := platformTeam.ID

	// Ensure exact team memberships while avoiding redundant SQL round-trips when already synced.
	teamCurrent := map[string]map[string]bool{
		coreTeamID:     {},
		platformTeamID: {},
	}
	for _, em := range coreTeam.Members {
		teamCurrent[coreTeamID][strings.ToLower(strings.TrimSpace(em))] = true
	}
	for _, em := range platformTeam.Members {
		teamCurrent[platformTeamID][strings.ToLower(strings.TrimSpace(em))] = true
	}
	teamDefs := map[string]map[string]bool{
		coreTeamID: {
			out.OwnerEmail:                      true,
			"e2e-live-widget-squad@23step.com": true,
			"e2e-live-widget-team@23step.com":  true,
		},
		platformTeamID: {
			"e2e-live-widget-org@23step.com": true,
		},
	}
	for tid, wantSet := range teamDefs {
		curSet := teamCurrent[tid]
		for _, m := range specs {
			if wantSet[m.Email] {
				if !curSet[m.Email] {
					if err := db.AddTeamMember(ctx, ownerP, tid, m.Email); err != nil {
						return fmt.Errorf("add %s to team %s: %w", m.Email, tid, err)
					}
				}
			} else if curSet[m.Email] {
				_ = db.RemoveTeamMember(ctx, ownerP, tid, m.Email)
			}
		}
	}

	existingSquads, err := db.ListSquads(ctx, ownerP.OrgID)
	if err != nil {
		return fmt.Errorf("list squads: %w", err)
	}
	squadKey := func(teamID, name string) string {
		return teamID + "\x00" + strings.ToLower(strings.TrimSpace(name))
	}
	squadByKey := make(map[string]tenant.Squad, len(existingSquads))
	for _, sq := range existingSquads {
		squadByKey[squadKey(sq.TeamID, sq.Name)] = sq
	}
	ensureSquad := func(teamID, name string) (tenant.Squad, error) {
		k := squadKey(teamID, name)
		if sq, ok := squadByKey[k]; ok {
			return sq, nil
		}
		created, err := db.CreateSquad(ctx, ownerP, teamID, name)
		if err != nil {
			return tenant.Squad{}, fmt.Errorf("create squad %s: %w", name, err)
		}
		squadByKey[k] = created
		return created, nil
	}

	checkoutSquad, err := ensureSquad(coreTeamID, "Checkout")
	if err != nil {
		return err
	}
	paymentsSquad, err := ensureSquad(coreTeamID, "Payments")
	if err != nil {
		return err
	}
	infraSquad, err := ensureSquad(platformTeamID, "Infra")
	if err != nil {
		return err
	}
	checkoutSquadID := checkoutSquad.ID
	paymentsSquadID := paymentsSquad.ID
	infraSquadID := infraSquad.ID

	squadCurrent := map[string]map[string]bool{
		checkoutSquadID: {},
		paymentsSquadID: {},
		infraSquadID:    {},
	}
	for _, em := range checkoutSquad.Members {
		squadCurrent[checkoutSquadID][strings.ToLower(strings.TrimSpace(em))] = true
	}
	for _, em := range paymentsSquad.Members {
		squadCurrent[paymentsSquadID][strings.ToLower(strings.TrimSpace(em))] = true
	}
	for _, em := range infraSquad.Members {
		squadCurrent[infraSquadID][strings.ToLower(strings.TrimSpace(em))] = true
	}
	squadDefs := map[string]map[string]bool{
		checkoutSquadID: {
			out.OwnerEmail:                      true,
			"e2e-live-widget-squad@23step.com": true,
		},
		paymentsSquadID: {
			"e2e-live-widget-team@23step.com": true,
		},
		infraSquadID: {
			"e2e-live-widget-org@23step.com": true,
		},
	}
	for sid, wantSet := range squadDefs {
		curSet := squadCurrent[sid]
		for _, m := range specs {
			if wantSet[m.Email] {
				if !curSet[m.Email] {
					if err := db.AddSquadMember(ctx, ownerP, sid, m.Email); err != nil {
						return fmt.Errorf("add %s to squad %s: %w", m.Email, sid, err)
					}
				}
			} else if curSet[m.Email] {
				_ = db.RemoveSquadMember(ctx, ownerP, sid, m.Email)
			}
		}
	}

	out.Teams = map[string]string{
		"Core Engineering": coreTeamID,
		"Platform":         platformTeamID,
	}
	out.Squads = map[string]string{
		"Checkout": checkoutSquadID,
		"Payments": paymentsSquadID,
		"Infra":    infraSquadID,
	}
	out.Members = make(map[string]memberCredentials, len(specs))

	for _, m := range specs {
		mp, err := db.PrincipalForPerspective(ctx, m.Email, ownerP.OrgID)
		if err != nil {
			return fmt.Errorf("principal for %s: %w", m.Email, err)
		}
		// Reset server-side live notification preferences to clean defaults on every run.
		if err := db.SetMemberNotificationSettings(ctx, mp, tenant.NotificationSettings{
			NotifySquads:     true,
			NotifyTeams:      true,
			NotifyBackground: false,
			NotifyPlugins:    false,
		}); err != nil {
			return fmt.Errorf("reset notification prefs for %s: %w", m.Email, err)
		}

		creds := memberCredentials{
			Role:          m.Role,
			Email:         m.Email,
			Teams:         m.Teams,
			Squads:        m.Squads,
			SessionCookie: signBrowserSession(opts.SessionSecret, opts.FallbackToken, m.Email, opts.SessionTTL),
		}
		if m.Role == "owner" {
			creds.WriteKey = out.WriteKey
			creds.ReadKey = out.ReadKey
			creds.RWUIKey = out.RWUIKey
		} else if opts.MintKeys {
			writePlain, _, err := db.CreateKey(ctx, mp, "e2e-auto-"+m.Role+"-write", []string{tenant.ScopeWrite})
			if err != nil {
				return fmt.Errorf("mint write key for %s: %w", m.Role, err)
			}
			readPlain, _, err := db.CreateKey(ctx, mp, "e2e-auto-"+m.Role+"-read", []string{tenant.ScopeRead})
			if err != nil {
				return fmt.Errorf("mint read key for %s: %w", m.Role, err)
			}
			rwUIPlain, _, err := db.CreateKey(ctx, mp, "e2e-auto-"+m.Role+"-rw-ui", []string{tenant.ScopeRead, tenant.ScopeWrite, tenant.ScopeUI})
			if err != nil {
				return fmt.Errorf("mint rw+ui key for %s: %w", m.Role, err)
			}
			creds.WriteKey = writePlain
			creds.ReadKey = readPlain
			creds.RWUIKey = rwUIPlain
		}
		out.Members[m.Role] = creds
	}

	return nil
}

func writeGCSObject(ctx context.Context, gsURI string, payload []byte) error {
	trimmed := strings.TrimPrefix(strings.TrimSpace(gsURI), "gs://")
	slash := strings.IndexByte(trimmed, '/')
	if slash <= 0 || slash == len(trimmed)-1 {
		return fmt.Errorf("invalid --gcs-out URI %q (expected gs://bucket/object)", gsURI)
	}
	bucket := trimmed[:slash]
	obj := trimmed[slash+1:]
	cl, err := storage.NewClient(ctx)
	if err != nil {
		return err
	}
	defer cl.Close()
	w := cl.Bucket(bucket).Object(obj).NewWriter(ctx)
	w.ContentType = "application/json"
	w.CacheControl = "no-store"
	if _, err := w.Write(payload); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

func main() {
	var (
		driver        = flag.String("driver", "pgx", "database driver (pgx or sqlite)")
		dsn           = flag.String("dsn", os.Getenv("DATABASE_URL"), "database DSN (defaults to DATABASE_URL)")
		orgName       = flag.String("org-name", "23step E2E", "dedicated E2E test organization name")
		ownerEmail    = flag.String("owner-email", "e2e-bot@23step.com", "dedicated E2E test owner email")
		actorEmail    = flag.String("actor-email", "konradjanica@23step.com", "admin actor email for audit log")
		plan          = flag.String("plan", "team", "subscription plan for the E2E org")
		retentionDays = flag.Int("retention-days", 7, "retention days for automatic GC of E2E runs")
		mintKeys      = flag.Bool("mint-keys", true, "mint fresh e2e-auto-{write,read,rw-ui} keys (revoking older e2e-auto-* keys)")
		sessionTTL    = flag.Duration("session-ttl", 4*time.Hour, "TTL for signed browser session cookie")
		gcsOut        = flag.String("gcs-out", "", "optional private gs://bucket/object destination instead of stdout")
		topology      = flag.String("topology", "", "optional multi-member team/squad topology to seed (e.g. live-widget)")
		allowNonDev   = flag.Bool("allow-non-dev", false, "allow running when STEP23_ENV is set to a non-dev value")
	)
	flag.Parse()

	if env := strings.TrimSpace(os.Getenv("STEP23_ENV")); env != "" && env != "dev" && !*allowNonDev {
		fmt.Fprintf(os.Stderr, "e2e-provision: refusing to run with STEP23_ENV=%q (expected dev)\n", env)
		os.Exit(2)
	}
	if strings.TrimSpace(*dsn) == "" {
		fmt.Fprintln(os.Stderr, "e2e-provision: --dsn or DATABASE_URL is required")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()

	res, err := runWithOptions(ctx, provisionOptions{
		Driver:        strings.TrimSpace(*driver),
		DSN:           strings.TrimSpace(*dsn),
		OrgName:       *orgName,
		OwnerEmail:    *ownerEmail,
		ActorEmail:    *actorEmail,
		Plan:          *plan,
		RetentionDays: *retentionDays,
		MintKeys:      *mintKeys,
		SessionSecret: os.Getenv("STEP23_SESSION_SECRET"),
		FallbackToken: os.Getenv("STEP23_TOKEN"),
		SessionTTL:    *sessionTTL,
		Topology:      strings.TrimSpace(*topology),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e-provision: %v\n", err)
		os.Exit(1)
	}

	payload, err := json.Marshal(res)
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e-provision encode: %v\n", err)
		os.Exit(1)
	}

	if strings.TrimSpace(*gcsOut) != "" {
		if err := writeGCSObject(ctx, *gcsOut, payload); err != nil {
			fmt.Fprintf(os.Stderr, "e2e-provision gcs write: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "e2e-provision: provisioned org %s (%s)\n", res.OrgID, res.OwnerEmail)
		return
	}

	_, _ = os.Stdout.Write(append(payload, '\n'))
}
