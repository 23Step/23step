package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

// Config selects storage and the required bearer token.
type Config struct {
	Token                  string
	Storage                string
	LocalDir               string
	DistDir                string
	Bucket                 string
	DistBucket             string
	SAEmail                string
	PublicBase             string
	OwnerEmail             string
	GoogleClient           string
	MicrosoftClient        string
	MicrosoftSecret        string
	MicrosoftTenant        string
	GitHubClient           string
	GitHubSecret           string
	Team                   string
	SessionSecret          string
	MediaKey               string
	MigrateURL             string
	RuntimeRole            string
	DatabaseURL            string
	AppURL                 string
	AllowedHosts           string
	StatusAPIURL           string
	StatusMCPURL           string
	StatusSiteURL          string
	StripeSecret           string
	StripeWebhook          string
	StripePrice            string
	StripePriceTeam        string
	StripePriceProAnnual   string
	StripePriceTeamAnnual  string
	StripePriceCredits100  string
	StripePriceCredits300  string
	StripePriceCredits1000 string
	StripeAutoTax          string
	StripeAPI              string
	// AdminEmails adds extra emails or @domains beyond @23step.com / @*.23step.com.
	AdminEmails string
	// PreprodAllowedEmails adds extra emails or @domains allowed to sign in on
	// pre-production environments (dev/staging) beyond @23step.com / AdminEmails / Team.
	PreprodAllowedEmails string
	// ServeMCP mounts /mcp only when it is "1" or "true". Unset fails closed.
	// api.23step.com and app.23step.com leave it unset. Only mcp.23step.com sets 1.
	ServeMCP string
	// MaxAskWaitSeconds optionally caps how long ask_user_in_23step blocks on /mcp
	// (set below Cloud Run --timeout to return a clean status="pending" instead of HTTP 504).
	MaxAskWaitSeconds    int
	MaxAskWaitSecondsRaw string
	// ServeApp marks the app host. GET and HEAD / then redirect to /app.
	// Unset leaves / as an authenticated API route. The app host also
	// redirects when the request host is STEP23_APP_URL.
	ServeApp string
	// Build & environment metadata for the web app footer, /health, and rollout routing.
	AppVersion                    string
	AppCommit                     string
	AppBuiltAt                    string
	Environment                   string
	RevisionTag                   string
	RevisionURLs                  string
	StaleRunTimeout               time.Duration
	StaleRunTimeoutRaw            string
	TemporalAddress               string
	TemporalNamespace             string
	TemporalTaskQueue             string
	TemporalAPIKey                string
	TemporalTLS                   string
	DisableEmbeddedTemporalWorker string
	SessionCompleteQuiet          time.Duration
	SessionCompleteQuietRaw       string
	VertexProject                 string
	VertexLocation                string
	VertexEmbedLocation           string
	VertexEmbedModel              string
	VertexEmbedEndpoint           string
	VertexModel                   string
	VertexDeepModel               string
	VertexThinkingLevel           string
	VertexEndpoint                string
	VertexAPIKey                  string
	SupportAllowedOrigins         string
	SupportDailyLimit             string
	SupportStaticBaseURL          string
	// Edition selects "cloud" (default) or "oss" (AGPLv3 self-hosted core + LastLook BYOK).
	Edition string
	// Self-hosted authentication options (local email/password, Generic OIDC, trusted Auth Proxy).
	LocalAuth             string
	LocalAdminEmail       string
	LocalAdminPassword    string
	LocalAdminName        string
	OIDCIssuer            string
	OIDCClientID          string
	OIDCClientSecret      string
	OIDCName              string
	OIDCScopes            string
	OIDCAllowedDomains    string
	OIDCDefaultOrg        string
	AuthProxyHeader       string
	AuthProxyNameHeader   string
	AuthProxyTrustedCIDRs string
	AuthProxyDefaultOrg   string
	// LastLook BYOK LLM settings for self-hosted deployments (gemini, openai, anthropic, openai_compatible).
	LLMProvider  string
	LLMAPIKey    string
	LLMModel     string
	LLMDeepModel string
	LLMBaseURL   string
	// Self-hosted Badge Relay client settings (pushes zero-PII LastLook badge state to 23step Cloud).
	BadgeRelayURL string
	BadgeRelayKey string
	// Offline Ed25519-signed Enterprise license key (-tags ee builds only).
	LicenseKey     string
	LicenseKeyFile string
	LicensePubKey  string
	// RequireLicense enforces license verification even inside `go test` runs.
	RequireLicense bool
}

type stripedMutex struct {
	buckets [64]sync.Mutex
}

func (m *stripedMutex) lock(key string) func() {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	mu := &m.buckets[h&63]
	mu.Lock()
	return mu.Unlock
}

// Server is the 23step HTTP API.
type Server struct {
	token      string
	store      store
	publicBase string
	distDir    string
	// directPUT is the local-mode stand-in for a signed GCS URL.
	directPUT bool
	// annMu serializes the read-and-write of one annotation version per run.
	annMu stripedMutex
	// artMu serializes artifact seq allocation per run within this instance.
	artMu stripedMutex
	// tileMu serializes frame-tile cache writes per run so a srcset pair
	// cannot drop one rendition's fingerprint.
	tileMu stripedMutex
	// sheetMu serializes sheet cache writes per run.
	sheetMu stripedMutex
	// annLimit is the per-share write budget. Nil uses the default.
	annLimit *annLimiter
	// otelLimit bounds OTLP exports per org.
	otelLimit *annLimiter
	// beforeAnnotation runs inside the version lock, before the write.
	// Tests use it to hold a stale PUT open.
	beforeAnnotation   func()
	ownerEmail         string
	googleClientID     string
	githubClientID     string
	githubClientSecret string
	sessionSecret      string
	team               teamList
	teamMu             sync.Mutex
	teamAt             time.Time
	teamFile           teamList
	// googleVerify replaces Google's token check in tests.
	googleVerify         func(ctx context.Context, raw string) (string, error)
	googleIdentityVerify func(ctx context.Context, raw string) (verifiedIdentity, error)
	// Self-hosted authentication & edition state.
	edition          string
	localAuth        bool
	localSetupMu     sync.Mutex
	localAuthLimit   *annLimiter
	oauthDeviceLimit *annLimiter
	oauthClock       func() time.Time
	ssoFields
	badgeRelayFields
	githubAuthBaseURL    string
	githubTokenURL       string
	githubAPIBaseURL     string
	githubHTTPClient     *http.Client
	githubIdentityVerify func(ctx context.Context, code, verifier string) (verifiedIdentity, error)
	accounts             *tenant.DB
	plans                billing.Catalog
	creditPacks          billing.CreditPackCatalog
	plugins              billing.PluginCatalog
	stripeSecret         string
	stripeHook           string
	stripePrice          string
	stripeAutoTax        bool
	stripeAPI            string
	stripeClient         *http.Client
	oauthCIMDClient      *http.Client
	mpEngine             *marketplace.Engine
	vertexDeepModel      string
	lastlookGen          *lastlook.Generator
	lastlookWorker       *lastlook.Worker
	commercialFields
	adminAllow           teamList
	preprodAllow         teamList
	appURL               string
	allowedHosts         []string
	mediaKey             []byte
	serveMCP             bool
	maxAskWaitSeconds    int
	serveApp             bool
	appVersion           string
	appCommit            string
	appBuiltAt           string
	environment          string
	revisionTag          string
	revisionURLs         map[string]*url.URL
	rollout              *rolloutCache
	revisionTransport    http.RoundTripper
	versionSeen          sync.Map
	live                 *liveHub
	runCache             *stepRunCache
	instanceID           string
	pgNotifyCh           chan tenant.LiveNotification
	pgListenCancel       context.CancelFunc
	pgListenWG           sync.WaitGroup
	staleRunTimeout      time.Duration
	lastlookStaleTimeout time.Duration
	reaperStop           chan struct{}
	reaperCloseOnce      sync.Once
	startedAt            time.Time
	statusAPIURL         string
	statusMCPURL         string
	statusSiteURL        string
	statusClient         *http.Client
	statusCache          *statusCache
	wtEnginesMu          sync.Mutex
	wtEngines            map[string]*cachedOrgWatchtowerEngine
}

// New fails closed when the bearer token is missing or too short.
func New(cfg Config) (*Server, error) {
	token := strings.TrimSpace(cfg.Token)
	if len(cfg.MediaKey) < 32 {
		return nil, errors.New("STEP23_MEDIA_KEY must be at least 32 bytes; refusing to start")
	}
	if token != "" && len(token) < 16 {
		return nil, errors.New("STEP23_TOKEN must be at least 16 characters; refusing to start (fail closed)")
	}
	mode := cfg.Storage
	if mode == "" {
		mode = "gcs"
	}
	var st store
	switch mode {
	case "local":
		ls, err := newLocalStore(cfg.LocalDir, cfg.PublicBase)
		if err != nil {
			return nil, err
		}
		st = ls
	case "gcs":
		gs, err := newGCSStore(context.Background(), cfg.Bucket, cfg.DistBucket, cfg.SAEmail)
		if err != nil {
			return nil, err
		}
		st = gs
	default:
		return nil, fmt.Errorf("unknown storage %q", mode)
	}
	db, err := openAccounts(cfg)
	if err != nil {
		return nil, err
	}
	db.SetLastLookShareSecret([]byte(cfg.MediaKey))
	edition := strings.ToLower(strings.TrimSpace(cfg.Edition))
	if edition == "" {
		edition = BuildEdition
	}
	if edition != "cloud" && edition != "oss" && edition != "enterprise" {
		return nil, fmt.Errorf("invalid STEP23_EDITION %q (expected cloud, oss, or enterprise)", cfg.Edition)
	}
	owner := strings.ToLower(strings.TrimSpace(cfg.OwnerEmail))
	if owner == "" {
		if edition == "oss" || edition == "enterprise" {
			if adminEmail := strings.ToLower(strings.TrimSpace(cfg.LocalAdminEmail)); adminEmail != "" {
				owner = adminEmail
			} else {
				owner = "admin@localhost"
			}
		} else {
			owner = tenant.SeedEmail
		}
	}
	if err := db.EnsureSeed(context.Background(), owner, strings.Split(cfg.Team, ",")); err != nil {
		return nil, err
	}
	if token != "" {
		if err := db.ImportPlainKey(context.Background(), tenant.SeedOrgID, "imported-shared-token", token, []string{tenant.ScopeRead, tenant.ScopeWrite}); err != nil {
			return nil, err
		}
	}
	localAuth := serveMCPEnabled(cfg.LocalAuth) || strings.TrimSpace(cfg.LocalAdminPassword) != ""
	if strings.TrimSpace(cfg.LocalAdminPassword) != "" {
		adminEmail := strings.ToLower(strings.TrimSpace(cfg.LocalAdminEmail))
		if adminEmail == "" {
			adminEmail = owner
		}
		adminName := strings.TrimSpace(cfg.LocalAdminName)
		if adminName == "" {
			adminName = "Admin"
		}
		if _, err := db.UpsertLocalUser(context.Background(), tenant.SeedOrgID, adminEmail, adminName, cfg.LocalAdminPassword, "owner"); err != nil {
			return nil, fmt.Errorf("bootstrap local admin: %w", err)
		}
		_ = db.ClaimSeedOrgOwner(context.Background(), adminEmail)
	}
	srv := &Server{
		token:              token,
		store:              st,
		publicBase:         strings.TrimRight(cfg.PublicBase, "/"),
		distDir:            cfg.DistDir,
		directPUT:          mode == "local",
		annLimit:           newAnnLimiter(annotationBurst, annotationRefill),
		otelLimit:          newAnnLimiter(30, time.Second),
		ownerEmail:         owner,
		googleClientID:     strings.TrimSpace(cfg.GoogleClient),
		edition:            edition,
		localAuth:          localAuth,
		localAuthLimit:     newAnnLimiter(10, 6*time.Second),
		oauthDeviceLimit:   newAnnLimiter(15, 4*time.Second),
		githubClientID:     strings.TrimSpace(cfg.GitHubClient),
		githubClientSecret: strings.TrimSpace(cfg.GitHubSecret),
		sessionSecret:      cfg.SessionSecret,
		team:               parseTeam(cfg.Team),
		accounts:           db,
		plans: billing.NewCatalog(billing.CatalogPrices{
			Pro:        cfg.StripePrice,
			Team:       cfg.StripePriceTeam,
			ProAnnual:  cfg.StripePriceProAnnual,
			TeamAnnual: cfg.StripePriceTeamAnnual,
		}),
		creditPacks: billing.NewCreditPackCatalog(billing.CreditPackPrices{
			Pack100:  cfg.StripePriceCredits100,
			Pack300:  cfg.StripePriceCredits300,
			Pack1000: cfg.StripePriceCredits1000,
		}),
		plugins:         billing.NewPluginCatalog(billing.PluginPrices{}),
		stripeSecret:    cfg.StripeSecret,
		stripeHook:      cfg.StripeWebhook,
		stripePrice:     cfg.StripePrice,
		stripeAutoTax:   serveMCPEnabled(cfg.StripeAutoTax),
		stripeAPI:       cfg.StripeAPI,
		adminAllow:      parseTeam(cfg.AdminEmails),
		preprodAllow:    parseTeam(cfg.PreprodAllowedEmails),
		appURL:          strings.TrimRight(cfg.AppURL, "/"),
		allowedHosts:    splitHosts(cfg.AllowedHosts),
		mediaKey:        []byte(cfg.MediaKey),
		serveMCP:          serveMCPEnabled(cfg.ServeMCP),
		maxAskWaitSeconds: resolveMaxAskWaitSeconds(cfg.MaxAskWaitSeconds, cfg.MaxAskWaitSecondsRaw, edition),
		serveApp:          serveMCPEnabled(cfg.ServeApp),
		appVersion:      resolveAppVersion(cfg.AppVersion),
		appCommit:       resolveAppCommit(cfg.AppCommit),
		appBuiltAt:      resolveAppBuiltAt(cfg.AppBuiltAt),
		environment:     strings.ToLower(strings.TrimSpace(cfg.Environment)),
		revisionTag:     strings.TrimSpace(cfg.RevisionTag),
		revisionURLs:    parseRevisionURLs(cfg.RevisionURLs),
		rollout:         &rolloutCache{},
		live:            newLiveHub(),
		runCache:        newStepRunCache(),
		instanceID:      newInstanceID(),
		staleRunTimeout: resolveStaleRunTimeout(cfg.StaleRunTimeout, cfg.StaleRunTimeoutRaw),
		startedAt:       time.Now().UTC(),
		statusAPIURL:    strings.TrimRight(strings.TrimSpace(cfg.StatusAPIURL), "/"),
		statusMCPURL:    strings.TrimRight(strings.TrimSpace(cfg.StatusMCPURL), "/"),
		statusSiteURL:   strings.TrimRight(strings.TrimSpace(cfg.StatusSiteURL), "/"),
		statusCache:     &statusCache{},
	}
	srv.initLicense(cfg)
	srv.applyDBSelfHost()
	srv.initBadgeRelay(cfg)
	if err := srv.initSSO(cfg); err != nil {
		return nil, err
	}
	if (edition == "oss" || edition == "enterprise") && !srv.localAuth && !srv.hasGoogleAuth() && !srv.hasGitHubAuth() && !srv.hasMicrosoftAuth() && !srv.hasOIDCAuth() && !srv.hasAuthProxy() {
		srv.localAuth = true
	}
	srv.startPGLiveBridge()
	srv.initMemory(cfg)
	srv.initSupportChat(cfg)
	srv.initMarketplace(cfg)
	srv.startStaleRunReaper()
	warmAssets()
	return srv, nil
}

func newInstanceID() string {
	if id, err := contract.NewObjectID(); err == nil && id != "" {
		return id
	}
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

func serveMCPEnabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func resolveMaxAskWaitSeconds(explicit int, raw, edition string) int {
	v := explicit
	if v <= 0 && strings.TrimSpace(raw) != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
			v = n
		}
	}
	if v <= 0 && strings.EqualFold(strings.TrimSpace(edition), "cloud") {
		v = 270
	}
	if v > contract.MaxUserQuestionWaitSeconds {
		v = contract.MaxUserQuestionWaitSeconds
	}
	if v > 0 && v < contract.MinUserQuestionWaitSeconds {
		v = contract.MinUserQuestionWaitSeconds
	}
	return v
}

func splitHosts(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if u, err := url.Parse(part); err == nil && u.Hostname() != "" {
			out = append(out, u.Hostname())
			continue
		}
		out = append(out, part)
	}
	return out
}

func openAccounts(cfg Config) (*tenant.DB, error) {
	if cfg.DatabaseURL != "" {
		return tenant.Connect("pgx", cfg.DatabaseURL)
	}
	dir := cfg.LocalDir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return tenant.Open("sqlite", filepath.Join(dir, "meta.db"))
}

// Close releases the storage client when it has one.
func (s *Server) Close() error {
	if s.reaperStop != nil {
		s.reaperCloseOnce.Do(func() { close(s.reaperStop) })
	}
	if s.pgListenCancel != nil {
		s.pgListenCancel()
		s.pgListenWG.Wait()
	}
	if s.mpEngine != nil {
		_ = s.mpEngine.Close()
	}
	s.closeCommercial()
	if s.live != nil {
		s.live.close()
	}
	if s.runCache != nil {
		s.runCache.close()
	}
	if c, ok := s.store.(interface{ Close() error }); ok {
		return c.Close()
	}
	return nil
}

// Handler routes the API. Every route runs through the auth middleware.
// The allowlist is health, the installer, Google sign-in, the Stripe webhook,
// signed media URLs, and step-link routes whose visibility is enforced in the handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /status", s.statusPage)
	mux.HandleFunc("GET /status/{$}", s.appStatusRedirect)
	mux.HandleFunc("OPTIONS /status", s.statusPreflight)
	mux.HandleFunc("GET /status.json", s.statusJSON)
	mux.HandleFunc("OPTIONS /status.json", s.statusPreflight)
	mux.HandleFunc("GET /app/status", s.appStatusRedirect)
	mux.HandleFunc("GET /app/status/{$}", s.appStatusRedirect)
	mux.HandleFunc("GET /robots.txt", s.robotsTxt)
	mux.HandleFunc("GET /install.sh", s.installSh)
	mux.HandleFunc("GET /dist/23step-linux-amd64", s.distBinary)
	mux.HandleFunc("GET /dist/23step-linux-amd64.sha256", s.distSum)
	mux.HandleFunc("GET /dist/{name...}", s.distAsset)
	mux.HandleFunc("POST /runs", s.postRun)
	mux.HandleFunc("GET /runs/reconcile/open", s.getOpenReconcileRuns)
	mux.HandleFunc("POST /runs/reconcile", s.postReconcile)
	mux.HandleFunc("POST /sessions/launches/claim", s.postClaimSessionLaunches)
	mux.HandleFunc("POST /sessions/launches/{id}/status", s.postSessionLaunchStatus)
	mux.HandleFunc("POST /runs/{id}/frames", s.postFrames)
	mux.HandleFunc("POST /runs/{id}/heartbeat", s.postHeartbeat)
	mux.HandleFunc("POST /runs/{id}/commands", s.postCommand)
	mux.HandleFunc("POST /runs/{id}/artifacts", s.postArtifact)
	mux.HandleFunc("POST /runs/{id}/upload-token", s.postUploadToken)
	mux.HandleFunc("POST /runs/{id}/finalize", s.finalize)
	mux.HandleFunc("GET /runs/{id}", s.getRun)
	mux.HandleFunc("GET /runs/{id}/feedback", s.getRunFeedback)
	mux.HandleFunc("DELETE /runs/{id}", s.deleteRun)
	mux.HandleFunc("DELETE /sessions/{id}", s.deleteSession)
	mux.HandleFunc("GET /runs/{id}/view", s.view)
	mux.HandleFunc("GET /runs/{id}/frames/{seq}", s.getFrame)
	mux.HandleFunc("GET /runs/{id}/thumb/{seq}", s.getRunThumb)
	mux.HandleFunc("GET /runs/{id}/tile/{seq}", s.getRunTile)
	mux.HandleFunc("GET /auth/start", s.authStart)
	mux.HandleFunc("GET /auth/google/start", s.authGoogleStart)
	mux.HandleFunc("GET /auth/microsoft/start", s.authMicrosoftStart)
	mux.HandleFunc("GET /auth/microsoft/callback", s.authMicrosoftCallback)
	mux.HandleFunc("GET /auth/oidc/start", s.authOIDCStart)
	mux.HandleFunc("GET /auth/oidc/callback", s.authOIDCCallback)
	mux.HandleFunc("GET /auth/local", s.localSignInPage)
	mux.HandleFunc("POST /auth/local", s.authLocal)
	mux.HandleFunc("POST /auth/local/setup", s.authLocalSetup)
	mux.HandleFunc("POST /auth/local/password", s.authLocalPasswordChange)
	mux.HandleFunc("GET /auth/github/start", s.authGitHubStart)
	mux.HandleFunc("GET /auth/github/callback", s.authGitHubCallback)
	mux.HandleFunc("POST /auth/google", s.authGoogle)
	mux.HandleFunc("POST /auth/logout", s.authLogout)
	mux.HandleFunc("POST /v1/traces", s.otelTraces)
	mux.HandleFunc("POST /v1/logs", s.otelLogs)
	mux.HandleFunc("GET /auth/me", s.authMe)
	mux.HandleFunc("GET /.well-known/security.txt", s.securityTxt)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.oauthAuthServerMetadata)
	mux.HandleFunc("OPTIONS /.well-known/oauth-authorization-server", s.oauthPreflight)
	mux.HandleFunc("GET /.well-known/openid-configuration", s.oauthAuthServerMetadata)
	mux.HandleFunc("OPTIONS /.well-known/openid-configuration", s.oauthPreflight)
	mux.HandleFunc("POST /oauth/register", s.oauthRegister)
	mux.HandleFunc("OPTIONS /oauth/register", s.oauthPreflight)
	mux.HandleFunc("GET /oauth/authorize", s.oauthAuthorize)
	mux.HandleFunc("POST /oauth/authorize", s.oauthAuthorize)
	mux.HandleFunc("POST /oauth/device_authorization", s.oauthDeviceAuthorization)
	mux.HandleFunc("OPTIONS /oauth/device_authorization", s.oauthPreflight)
	mux.HandleFunc("GET /oauth/device", s.oauthDeviceVerify)
	mux.HandleFunc("POST /oauth/device", s.oauthDeviceVerify)
	mux.HandleFunc("POST /oauth/token", s.oauthToken)
	mux.HandleFunc("OPTIONS /oauth/token", s.oauthPreflight)
	mux.HandleFunc("POST /oauth/cli-key", s.oauthCLIKey)
	mux.HandleFunc("OPTIONS /oauth/cli-key", s.oauthPreflight)
	mux.HandleFunc("POST /oauth/revoke", s.oauthRevoke)
	mux.HandleFunc("OPTIONS /oauth/revoke", s.oauthPreflight)
	if s.serveMCP {
		mcpH := s.mcpHandler()
		mux.Handle("/.well-known/oauth-protected-resource", mcpH)
		mux.Handle("/.well-known/oauth-protected-resource/", mcpH)
		mux.Handle("/mcp", mcpH)
		mux.Handle("/mcp/plugins", mcpH)
		mux.Handle("/mcp/plugins/", mcpH)
	}
	mux.HandleFunc("GET /app", s.appPage)
	mux.HandleFunc("GET /app/launch", s.launchPage)
	mux.HandleFunc("GET /app/launch/data", s.getLaunchData)
	mux.HandleFunc("POST /app/launch", s.postLaunch)
	mux.HandleFunc("POST /app/launch/{id}/cancel", s.postCancelLaunch)
	mux.HandleFunc("GET /app/account", s.accountPage)
	mux.HandleFunc("GET /app/billing", s.billingPage)
	mux.HandleFunc("GET /app/billing/enterprise", s.billingEnterprisePage)
	mux.HandleFunc("POST /app/billing/enterprise", s.billingEnterpriseSubmit)
	mux.HandleFunc("GET /app/keys/new", s.newAPIKeyPage)
	mux.HandleFunc("GET /app/avatar", s.appAvatar)
	mux.HandleFunc("GET /app/mark.png", s.appMark)
	mux.HandleFunc("GET /app/pr-lastlook-preview.webp", s.appPRLastLookPreview)
	mux.HandleFunc("GET /app/font/inter-latin.woff2", s.appFont)
	mux.HandleFunc("GET /favicon.ico", s.appFavicon)
	mux.HandleFunc("GET /app/settings", s.settingsPage)
	mux.HandleFunc("POST /app/settings", s.saveSettings)
	mux.HandleFunc("GET /app/organization", s.organizationPage)
	mux.HandleFunc("POST /app/organization", s.saveOrganization)
	mux.HandleFunc("POST /app/organization/local-users", s.adminCreateLocalUser)
	mux.HandleFunc("GET /app/orgs", s.listOrgs)
	mux.HandleFunc("POST /app/orgs", s.createOrg)
	mux.HandleFunc("POST /app/orgs/switch", s.switchOrg)
	mux.HandleFunc("POST /app/orgs/leave", s.leaveOrg)
	mux.HandleFunc("POST /app/orgs/invites", s.createOrgInvite)
	mux.HandleFunc("POST /app/orgs/invites/{id}/revoke", s.revokeOrgInvite)
	mux.HandleFunc("GET /invite/{token}", s.invitePage)
	mux.HandleFunc("POST /invite/{token}/register", s.registerInviteLocal)
	mux.HandleFunc("POST /invite/{token}", s.acceptInvite)
	// The legacy setup wizard was retired; old links land on Settings.
	mux.HandleFunc("GET /app/onboarding", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/app/settings", http.StatusFound)
	})
	mux.HandleFunc("POST /app/onboarding/wizard", s.saveOnboardingWizardState)
	mux.HandleFunc("GET /app/admin", s.adminPage)
	mux.HandleFunc("POST /app/admin", s.adminAction)
	mux.HandleFunc("POST /app/admin/perspective/stop", s.adminStopPerspective)
	mux.HandleFunc("GET /app/admin/object", s.adminGetObject)
	mux.HandleFunc("GET /app/sessions", s.sessionsPage)
	mux.HandleFunc("POST /app/sessions/delete", s.deleteSessions)
	mux.HandleFunc("GET /app/sessions/{id}", s.sessionDetailPage)
	mux.HandleFunc("PATCH /app/sessions/{id}", s.patchSession)
	mux.HandleFunc("DELETE /app/sessions/{id}", s.deleteSession)
	mux.HandleFunc("GET /app/plugins", s.pluginsEntry)
	s.registerWatchtowerRoutes(mux)
	s.registerUserQuestionRoutes(mux)
	mux.HandleFunc("GET /app/marketplace", s.marketplaceEntry)
	mux.HandleFunc("GET /app/marketplace/catalog", s.marketplaceCatalogPage)
	mux.HandleFunc("GET /app/marketplace/lastlook", s.lastlookFeedPage)
	mux.HandleFunc("GET /app/marketplace/catch", func(w http.ResponseWriter, r *http.Request) {
		target := "/app/marketplace/lastlook"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	})
	mux.HandleFunc("GET /app/marketplace/catch/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		target := "/app/marketplace/lastlook/" + r.PathValue("rest")
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	})
	mux.HandleFunc("GET /app/marketplace/lastlook/settings", s.lastlookSettingsPage)
	mux.HandleFunc("POST /app/marketplace/lastlook/request", s.lastlookRequestOnDemand)
	mux.HandleFunc("GET /app/marketplace/lastlook/{id}", s.lastlookDocPage)
	mux.HandleFunc("PATCH /app/marketplace/lastlook/{id}", s.patchLastLookDoc)
	mux.HandleFunc("GET /app/marketplace/lastlook/{id}/thumb/{run}/{seq}", s.lastlookDocThumb)
	mux.HandleFunc("GET /app/marketplace/lastlook/{id}/frames/{run}/{seq}", s.lastlookDocFrame)
	mux.HandleFunc("POST /app/marketplace/lastlook/{id}/generate", s.lastlookGenerateNow)
	mux.HandleFunc("GET /c/{id}", s.lastlookDocPage)
	mux.HandleFunc("PATCH /c/{id}", s.patchLastLookDoc)
	mux.HandleFunc("GET /c/{id}/thumb/{run}/{seq}", s.lastlookDocThumb)
	mux.HandleFunc("GET /c/{id}/frames/{run}/{seq}", s.lastlookDocFrame)
	for _, sp := range tenant.AllPRSyncPlugins() {
		badgeHandler := s.pluginBadgeSVG(sp.ID)
		mux.HandleFunc("GET /app/marketplace/"+sp.ID+"/{id}/badge.svg", badgeHandler)
		mux.HandleFunc("GET "+sp.ShortPrefix+"{id}/badge.svg", badgeHandler)
		previewHandler := s.pluginPreviewSVG(sp.ID)
		mux.HandleFunc("GET /app/marketplace/"+sp.ID+"/{id}/preview.svg", previewHandler)
		mux.HandleFunc("GET "+sp.ShortPrefix+"{id}/preview.svg", previewHandler)
	}
	mux.HandleFunc("GET /badge/replay.svg", s.replayBadgeSVG)
	mux.HandleFunc("GET /x/{id}/badge.svg", s.serveRelayedBadgeSVG)
	mux.HandleFunc("GET /x/{id}", s.redirectRelayedBadge)
	mux.HandleFunc("PUT /v1/relay/badges", s.upsertRelayBadge)
	mux.HandleFunc("POST /v1/relay/badges", s.upsertRelayBadge)
	mux.HandleFunc("GET /app/relay-keys", s.listRelayKeys)
	mux.HandleFunc("POST /app/relay-keys", s.postRelayKey)
	mux.HandleFunc("POST /app/relay-keys/{id}/base-url", s.updateRelayKeyBaseURL)
	mux.HandleFunc("POST /app/relay-keys/{id}/revoke", s.revokeRelayKey)
	mux.HandleFunc("GET /app/marketplace/codestamp", s.prSyncHomePage)
	mux.HandleFunc("GET /app/marketplace/codestamp/settings", s.prSyncSettingsPage)
	mux.HandleFunc("GET /app/marketplace/codestamp/preview", s.prSyncPreviewJSON)
	s.registerCommercialRoutes(mux)
	mux.HandleFunc("POST /app/marketplace/plugins/{plugin}/subscribe", s.pluginSubscribe)
	mux.HandleFunc("POST /app/marketplace/plugins/{plugin}/unsubscribe", s.pluginUnsubscribe)
	mux.HandleFunc("POST /app/marketplace/plugins/{plugin}/resume", s.pluginResume)
	mux.HandleFunc("POST /app/marketplace/plugins/{plugin}/settings", s.pluginSaveSettings)
	mux.HandleFunc("GET /app/marketplace/plugins/{plugin}/collab", s.pluginCollabOverview)
	mux.HandleFunc("GET /app/marketplace/plugins/{plugin}/docs/{id}/tasks", s.pluginDocTasksGET)
	mux.HandleFunc("GET /app/marketplace/plugins/{plugin}/docs/{id}/annotations", s.pluginAnnotationsGET)
	mux.HandleFunc("PUT /app/marketplace/plugins/{plugin}/docs/{id}/media-annotations", s.pluginPutMediaAnnotations)
	mux.HandleFunc("POST /app/marketplace/plugins/{plugin}/docs/{id}/media-annotations", s.pluginPutMediaAnnotations)
	mux.HandleFunc("POST /app/marketplace/plugins/{plugin}/docs/{id}/comments", s.pluginPostComment)
	mux.HandleFunc("DELETE /app/marketplace/plugins/{plugin}/docs/{id}/comments/{cid}", s.pluginDeleteComment)
	mux.HandleFunc("POST /app/marketplace/plugins/{plugin}/docs/{id}/tasks/{task_id}", s.pluginToggleTask)
	mux.HandleFunc("PATCH /app/marketplace/plugins/{plugin}/docs/{id}/tasks/{task_id}", s.pluginToggleTask)
	mux.HandleFunc("GET /app/runs", s.stepsPage)
	mux.HandleFunc("GET /app/steps", s.stepsPage)
	mux.HandleFunc("GET /app/dashboard", s.dashboardPage)
	mux.HandleFunc("GET /app/runs/{id}", s.openStep)
	mux.HandleFunc("GET /app/steps/{id}", s.openStep)
	mux.HandleFunc("POST /app/runs/delete", s.deleteSteps)
	mux.HandleFunc("POST /app/steps/delete", s.deleteSteps)
	mux.HandleFunc("GET /app/live/events", s.liveEvents)
	mux.HandleFunc("GET /app/live/snapshot", s.liveSnapshot)
	mux.HandleFunc("POST /app/live/preferences", s.saveLivePreferences)
	mux.HandleFunc("POST /app/live/sessions/complete", s.completeLiveSession)
	mux.HandleFunc("POST /app/live/sessions/background", s.backgroundLiveSession)
	mux.HandleFunc("POST /runs/{id}/frames/{seq}/note", s.postFrameNote)
	mux.HandleFunc("POST /app/keys", s.createAPIKey)
	mux.HandleFunc("POST /app/keys/{id}/revoke", s.revokeAPIKey)
	mux.HandleFunc("POST /app/oauth-sessions/{family}/revoke", s.revokeOAuthSession)
	mux.HandleFunc("POST /billing/checkout", s.billingCheckout)
	mux.HandleFunc("POST /billing/credits/checkout", s.billingCreditsCheckout)
	mux.HandleFunc("POST /billing/portal", s.billingPortal)
	mux.HandleFunc("POST /billing/webhook", s.billingWebhook)
	mux.HandleFunc("GET /media/{token}", s.media)
	mux.HandleFunc("POST /runs/{id}/share", s.createShare)
	mux.HandleFunc("GET /s/{id}/preview", s.stepPreview)
	mux.HandleFunc("GET /s/{id}/preview-thumb", s.stepPreviewThumb)
	mux.HandleFunc("GET /s/{id}/preview-frame", s.stepPreviewFrame)
	mux.HandleFunc("GET /s/{id}/thumb/{seq}", s.stepThumb)
	mux.HandleFunc("GET /s/{id}/tile/{seq}", s.stepTile)
	mux.HandleFunc("GET /s/{id}/sheets/{n}", s.stepSheet)
	mux.HandleFunc("GET /s/{id}/sheets", s.stepSheets)
	mux.HandleFunc("GET /s/{id}/events", s.stepLiveEvents)
	mux.HandleFunc("GET /s/{id}/trace-events/{eid}", s.stepTraceEventByID)
	mux.HandleFunc("GET /s/{id}/trace-events", s.stepTraceEvents)
	mux.HandleFunc("GET /s/{id}/codestamp.svg", s.stepCodeStampSVG)
	mux.HandleFunc("GET /s/{id}/plugins", s.stepPluginsStatus)
	mux.HandleFunc("POST /s/{id}/plugins/{plugin}/request", s.stepPluginRequest)
	mux.HandleFunc("GET /s/{id}", s.stepPage)
	mux.HandleFunc("PATCH /s/{id}", s.patchStep)
	mux.HandleFunc("POST /s/{id}/comments", s.postStepComment)
	mux.HandleFunc("DELETE /s/{id}/comments/{cid}", s.deleteStepComment)
	mux.HandleFunc("GET /s/{id}/frames/{seq}", s.stepFrame)
	mux.HandleFunc("PUT /s/{id}/frames/{seq}/annotations", s.putStepAnnotations)
	mux.HandleFunc("PUT /s/{id}/commands/{seq}/annotations", s.putCommandAnnotations)
	mux.HandleFunc("PUT /s/{id}/events/{eid}/annotations", s.putEventAnnotations)
	mux.HandleFunc("PUT /s/{id}/prompt/annotations", s.putPromptAnnotations)
	if s.directPUT {
		mux.HandleFunc("PUT /upload/{id}/{seq}", s.putUpload)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.restoreRevHopHost(r)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", defaultReferrerPolicy(r))
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), interest-cohort=()")
		if s.isPreprod() || isNoIndexAppPath(r.URL.Path) {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		isMCPPath := r.URL.Path == "/mcp" || r.URL.Path == "/mcp/plugins" || strings.HasPrefix(r.URL.Path, "/mcp/plugins/")
		if isMCPPath && !s.serveMCP {
			http.NotFound(w, r)
			return
		}
		if s.serveAsset(w, r) {
			return
		}
		if credentialInQuery(r) {
			writeErr(w, http.StatusBadRequest, "credentials must not be in the query string")
			return
		}
		if emptyBearer(r) && !(s.serveMCP && isMCPPath) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if s.routeOrRecordUserVersion(w, r) {
			return
		}
		hw := newHTMLFooterWriter(w, r, s)
		defer hw.finish()
		if s.enforcePreprodSession(hw, r) {
			return
		}
		if s.redirectBrowserHome(hw, r) {
			return
		}
		if s.appRoot(r) {
			if wantsJSON(r) {
				writeErr(hw, http.StatusUnauthorized, "unauthorized")
				return
			}
			http.Redirect(hw, r, "/app", http.StatusFound)
			return
		}
		if !routeAllowed(r) {
			scope := tenant.ScopeRead
			if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
				scope = tenant.ScopeWrite
			}
			if !s.require(hw, r, scope) {
				return
			}
		} else if p, ok := s.optionalPrincipal(r); ok {
			*r = *r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
		}
		mux.ServeHTTP(hw, r)
	})
}

// appRoot is a browser GET or HEAD of / on the app service or the app host.
func (s *Server) appRoot(r *http.Request) bool {
	if r.URL.Path != "/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	if s.serveApp {
		return true
	}
	appHost := urlHostname(s.appURL)
	return appHost != "" && requestHostname(r) == appHost
}

func requestHostname(r *http.Request) string {
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSpace(host))
}

func urlHostname(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func emptyBearer(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	if h == "" || !strings.HasPrefix(strings.ToLower(h), "bearer") {
		return false
	}
	token := ""
	if len(h) > 7 && h[6] == ' ' {
		token = strings.TrimSpace(h[7:])
	}
	return token == ""
}

func credentialInQuery(r *http.Request) bool {
	q := r.URL.Query()
	for _, k := range []string{"token", "access_token", "api_key", "key"} {
		if q.Get(k) != "" {
			return true
		}
	}
	return false
}

func stepOpenPath(p string) bool {
	if strings.HasPrefix(p, "/app/runs/") {
		return contract.ValidRunID(strings.TrimPrefix(p, "/app/runs/"))
	}
	if strings.HasPrefix(p, "/app/steps/") {
		return contract.ValidRunID(strings.TrimPrefix(p, "/app/steps/"))
	}
	return false
}

func sessionOpenPath(p string) bool {
	const prefix = "/app/sessions/"
	if !strings.HasPrefix(p, prefix) {
		return false
	}
	id := strings.TrimPrefix(p, prefix)
	return id != "" && id != "delete" && len(id) <= 128 && !strings.ContainsAny(id, "/\\")
}

func runMediaReadPath(p string) bool {
	if !strings.HasPrefix(p, "/runs/") {
		return false
	}
	rest := strings.TrimPrefix(p, "/runs/")
	id, tail, ok := strings.Cut(rest, "/")
	if !ok || !contract.ValidRunID(id) {
		return false
	}
	return strings.HasPrefix(tail, "frames/") || strings.HasPrefix(tail, "thumb/") || strings.HasPrefix(tail, "tile/")
}

func routeAllowed(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == "/mcp" || p == "/mcp/plugins" || strings.HasPrefix(p, "/mcp/plugins/") || p == "/app/watchtower" || strings.HasPrefix(p, "/api/watchtower/") || p == "/api/questions" || strings.HasPrefix(p, "/api/questions/"):
		return true
	case r.Method == http.MethodOptions && (strings.HasPrefix(p, "/.well-known/") || strings.HasPrefix(p, "/oauth/") || p == "/status" || p == "/status.json" || p == "/api/support/chat"):
		return true
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && (p == "/oauth/authorize" || p == "/oauth/device" || p == "/health" || p == "/demo" || p == "/demo/" || p == "/request-demo" || p == "/book-demo" || p == "/status" || p == "/status/" || p == "/status.json" || p == "/app/status" || p == "/app/status/" || p == "/robots.txt" || p == "/install.sh" || p == "/favicon.ico" || p == "/badge/replay.svg" || strings.HasPrefix(p, "/x/") || strings.HasPrefix(p, "/invite/") || p == "/app" || p == "/app/account" || p == "/app/organization" || p == "/app/orgs" || p == "/app/relay-keys" || p == "/app/billing" || p == "/app/billing/enterprise" || p == "/app/keys/new" || p == "/app/settings" || p == "/app/onboarding" || p == "/app/admin" || p == "/app/admin/object" || p == "/app/sessions" || p == "/app/plugins" || p == "/app/marketplace" || strings.HasPrefix(p, "/app/marketplace/") || strings.HasPrefix(p, "/c/") || strings.HasPrefix(p, "/r/") || strings.HasPrefix(p, "/l/") || strings.HasPrefix(p, "/e/") || strings.HasPrefix(p, "/d/") || strings.HasPrefix(p, "/p/") || strings.HasPrefix(p, "/b/") || strings.HasPrefix(p, "/a/") || strings.HasPrefix(p, "/t/") || strings.HasPrefix(p, "/w/") || strings.HasPrefix(p, "/f/") || strings.HasPrefix(p, "/g/") || strings.HasPrefix(p, "/n/") || strings.HasPrefix(p, "/k/") || p == "/app/runs" || p == "/app/steps" || p == "/app/launch" || p == "/app/launch/data" || p == "/app/dashboard" || p == "/app/brain" || p == "/app/brain/recall" || p == "/api/memory/recall" || p == "/app/live/events" || p == "/app/live/snapshot" || p == "/app/avatar" || p == "/app/mark.png" || p == "/app/pr-lastlook-preview.webp" || p == "/app/font/inter-latin.woff2" || p == "/auth/start" || p == "/auth/google/start" || p == "/auth/microsoft/start" || p == "/auth/microsoft/callback" || p == "/auth/github/start" || p == "/auth/github/callback" || p == "/auth/oidc/start" || p == "/auth/oidc/callback" || p == "/auth/local" || p == "/auth/me" || p == "/runs/reconcile/open" || strings.HasPrefix(p, "/dist/") || strings.HasPrefix(p, "/.well-known/") || strings.HasPrefix(p, "/media/") || strings.HasPrefix(p, "/s/") || stepOpenPath(p) || sessionOpenPath(p) || runMediaReadPath(p) || (strings.HasPrefix(p, "/runs/") && (strings.HasSuffix(p, "/view") || strings.HasSuffix(p, "/feedback")))):
		return true
	case r.Method == http.MethodPost && (p == "/demo" || p == "/api/support/chat" || p == "/v1/relay/badges" || p == "/oauth/register" || p == "/oauth/authorize" || p == "/oauth/device_authorization" || p == "/oauth/device" || p == "/oauth/token" || p == "/oauth/cli-key" || p == "/oauth/revoke" || p == "/auth/google" || p == "/auth/local" || p == "/auth/local/setup" || p == "/auth/local/password" || p == "/auth/logout" || p == "/billing/webhook" || p == "/billing/checkout" || p == "/billing/credits/checkout" || p == "/billing/portal" || p == "/app/billing/enterprise" || p == "/app/keys" || p == "/app/organization/local-users" || p == "/app/orgs" || p == "/app/orgs/switch" || p == "/app/orgs/leave" || p == "/app/orgs/invites" || (strings.HasPrefix(p, "/app/orgs/invites/") && strings.HasSuffix(p, "/revoke")) || strings.HasPrefix(p, "/invite/") || p == "/app/relay-keys" || (strings.HasPrefix(p, "/app/relay-keys/") && (strings.HasSuffix(p, "/revoke") || strings.HasSuffix(p, "/base-url"))) || (strings.HasPrefix(p, "/app/keys/") && strings.HasSuffix(p, "/revoke")) || (strings.HasPrefix(p, "/app/oauth-sessions/") && strings.HasSuffix(p, "/revoke")) || p == "/app/live/preferences" || p == "/app/live/sessions/complete" || p == "/app/live/sessions/background" || p == "/app/onboarding/wizard" || strings.HasPrefix(p, "/app/marketplace/") || p == "/app/sessions/delete" || p == "/app/runs/delete" || p == "/app/steps/delete" || p == "/app/launch" || (strings.HasPrefix(p, "/app/launch/") && strings.HasSuffix(p, "/cancel")) || p == "/app/admin" || p == "/app/admin/perspective/stop" || p == "/app/brain/recall" || p == "/app/brain/ask" || p == "/app/brain/sync" || p == "/api/memory/recall" || p == "/api/memory/ask" || p == "/api/memory/reindex"):
		return true
	case r.Method == http.MethodPatch && (strings.HasPrefix(p, "/app/marketplace/plugins/") || strings.HasPrefix(p, "/app/marketplace/lastlook/") || strings.HasPrefix(p, "/app/marketplace/shiplog/") || strings.HasPrefix(p, "/app/marketplace/adr/") || strings.HasPrefix(p, "/app/marketplace/lore/") || strings.HasPrefix(p, "/app/marketplace/stride/") || strings.HasPrefix(p, "/app/marketplace/debtradar/") || strings.HasPrefix(p, "/app/marketplace/polygraph/") || strings.HasPrefix(p, "/app/marketplace/aegis/") || strings.HasPrefix(p, "/app/marketplace/attest/") || strings.HasPrefix(p, "/app/marketplace/schemawatch/") || strings.HasPrefix(p, "/app/marketplace/testforge/") || strings.HasPrefix(p, "/app/marketplace/guidecraft/") || strings.HasPrefix(p, "/app/marketplace/techradar/") || strings.HasPrefix(p, "/app/marketplace/skilled/") || strings.HasPrefix(p, "/c/") || strings.HasPrefix(p, "/r/") || strings.HasPrefix(p, "/l/") || strings.HasPrefix(p, "/e/") || strings.HasPrefix(p, "/d/") || strings.HasPrefix(p, "/p/") || strings.HasPrefix(p, "/a/") || strings.HasPrefix(p, "/t/") || strings.HasPrefix(p, "/w/") || strings.HasPrefix(p, "/f/") || strings.HasPrefix(p, "/g/") || strings.HasPrefix(p, "/n/") || strings.HasPrefix(p, "/k/")):
		return true
	case r.Method == http.MethodDelete && (strings.HasPrefix(p, "/app/marketplace/plugins/") || strings.HasPrefix(p, "/app/marketplace/skilled/") || strings.HasPrefix(p, "/app/marketplace/adr/") || strings.HasPrefix(p, "/app/marketplace/lore/") || strings.HasPrefix(p, "/l/")):
		return true
	case r.Method == http.MethodPut && (p == "/v1/relay/badges" || strings.HasPrefix(p, "/upload/") || strings.HasPrefix(p, "/app/marketplace/plugins/")):
		return true
	case (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete) && strings.HasPrefix(p, "/s/"):
		return true
	case (r.Method == http.MethodPatch || r.Method == http.MethodDelete) && sessionOpenPath(p):
		return true
	default:
		return false
	}
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"ok":      true,
		"version": s.displayVersion(),
	}
	if s.appCommit != "" {
		out["commit"] = s.appCommit
	}
	if s.appBuiltAt != "" {
		out["built_at"] = s.appBuiltAt
	}
	if env := s.envName(); env != "" {
		out["env"] = env
	}
	if rev := s.selfRevisionTag(); rev != "" {
		out["revision"] = rev
	}
	if s.mpEngine != nil && s.mpEngine.TemporalConnected() {
		out["temporal"] = "connected"
		out["temporal_worker"] = s.mpEngine.WorkerStarted()
		out["temporal_plugins"] = s.mpEngine.RegisteredPlugins()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) postRun(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	var in contract.CreateRunRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	caller := s.caller(r)
	in, err := contract.ValidateCreatePII(in, s.redactPII(r.Context(), caller.OrgID))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.CorrelationID != "" {
		existing, err := s.accounts.FindCorrelation(r.Context(), caller.OrgID, in.CorrelationID)
		if err == nil {
			if !s.mayUseCorrelation(r.Context(), caller, existing) {
				writeErr(w, http.StatusForbidden, "forbidden")
				return
			}
			if existing.Hostname == "" && in.Hostname != "" {
				s.backfillRunHostname(r.Context(), caller, existing.ID, in.Hostname)
			}
			_ = s.accounts.UpdateRunSessionMeta(r.Context(), caller, existing.ID, tenant.RunSessionMetaUpdate{
				ConversationID: in.ConversationID, SessionTitle: in.SessionTitle,
				AgentName: in.AgentName, AgentRole: in.AgentRole, Killed: in.Killed,
				GitRepo: in.GitRepo, GitBranch: in.GitBranch, Workspace: in.Workspace,
			})
			s.attachShare(r.Context(), caller, existing.ID, existing.OwnerEmail, s.runDefaultVisibility(r.Context(), caller, existing.ID))
			writeJSON(w, http.StatusOK, contract.CreateRunResponse{
				RunID:     existing.ID,
				ViewerURL: s.base(r) + "/runs/" + existing.ID + "/view",
			})
			return
		}
		if !errors.Is(err, tenant.ErrNotFound) {
			s.fail(w, err)
			return
		}
	}
	if caller.UploadRun != "" {
		writeErr(w, http.StatusForbidden, "upload token is limited to its run")
		return
	}
	ownerEmail := caller.Email
	if ownerEmail == "" {
		org, err := s.accounts.Org(r.Context(), caller.OrgID)
		if err != nil {
			s.fail(w, err)
			return
		}
		ownerEmail = org.OwnerEmail
	}
	if in.JoinSession && in.RunID != "" {
		if err := s.accounts.OwnRun(r.Context(), caller, in.RunID); err == nil {
			if existing, gerr := s.accounts.GetRun(r.Context(), caller, in.RunID); gerr == nil && !existing.Finalized {
				if existing.Hostname == "" && in.Hostname != "" {
					s.backfillRunHostname(r.Context(), caller, existing.ID, in.Hostname)
				}
				_ = s.accounts.UpdateRunSessionMeta(r.Context(), caller, existing.ID, tenant.RunSessionMetaUpdate{
					ConversationID: in.ConversationID, SessionTitle: in.SessionTitle,
					AgentName: in.AgentName, AgentRole: in.AgentRole, Killed: in.Killed,
					GitRepo: in.GitRepo, GitBranch: in.GitBranch, Workspace: in.Workspace,
				})
				s.attachShare(r.Context(), caller, existing.ID, existing.OwnerEmail, s.runDefaultVisibility(r.Context(), caller, existing.ID))
				writeJSON(w, http.StatusOK, contract.CreateRunResponse{
					RunID:     existing.ID,
					ViewerURL: s.base(r) + "/runs/" + existing.ID + "/view",
				})
				return
			}
		}
	}
	if in.JoinSession && in.SessionID != "" && ownerEmail != "" {
		existing, err := s.accounts.LatestSessionRun(r.Context(), caller.OrgID, ownerEmail, in.SessionID)
		if err == nil {
			if existing.Hostname == "" && in.Hostname != "" {
				s.backfillRunHostname(r.Context(), caller, existing.ID, in.Hostname)
			}
			_ = s.accounts.UpdateRunSessionMeta(r.Context(), caller, existing.ID, tenant.RunSessionMetaUpdate{
				ConversationID: in.ConversationID, SessionTitle: in.SessionTitle,
				AgentName: in.AgentName, AgentRole: in.AgentRole, Killed: in.Killed,
				GitRepo: in.GitRepo, GitBranch: in.GitBranch, Workspace: in.Workspace,
			})
			s.attachShare(r.Context(), caller, existing.ID, existing.OwnerEmail, s.runDefaultVisibility(r.Context(), caller, existing.ID))
			writeJSON(w, http.StatusOK, contract.CreateRunResponse{
				RunID:     existing.ID,
				ViewerURL: s.base(r) + "/runs/" + existing.ID + "/view",
			})
			return
		}
		if !errors.Is(err, tenant.ErrNotFound) {
			s.fail(w, err)
			return
		}
	}
	id, err := contract.NewRunID()
	if err != nil {
		s.fail(w, err)
		return
	}
	runName := strings.TrimSpace(in.RunName)
	if runName == "" {
		runName = contract.PromptTitle(in.Prompt)
	}
	run := contract.Run{
		RunID:     id,
		RunName:   runName,
		Hostname:  in.Hostname,
		ScreenW:   in.ScreenW,
		ScreenH:   in.ScreenH,
		Scale:     in.Scale,
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Source:    in.Source,
		OrgID:     s.caller(r).OrgID,
	}
	if err := s.withinPlan(r.Context(), run.OrgID); err != nil {
		if errors.Is(err, errPlanLimited) {
			lbl := strings.TrimSpace(in.RunName)
			if lbl == "" {
				lbl = contract.PromptTitle(in.Prompt)
			}
			s.recordQuotaBlock(run.OrgID, lbl)
			writeErr(w, http.StatusTooManyRequests, "plan limit exceeded")
			return
		}
		s.fail(w, err)
		return
	}
	if err := s.store.CreateRun(r.Context(), run); err != nil {
		s.fail(w, err)
		return
	}
	vis := s.defaultVisibility(r.Context(), caller.OrgID)
	if err := s.accounts.InsertRun(r.Context(), caller, tenant.RunMeta{
		ID: id, OwnerEmail: ownerEmail, Name: runName, Hostname: in.Hostname, Source: in.Source,
		Visibility: vis, ScreenW: in.ScreenW, ScreenH: in.ScreenH, CreatedAt: run.CreatedAt,
		CorrelationID: in.CorrelationID, Prompt: in.Prompt, PromptRedacted: in.PromptRedacted,
		PromptTruncated: in.PromptTruncated, SessionID: in.SessionID, PreviousRunID: in.PreviousStep,
		IsBackground: in.IsBackground, BackgroundKind: in.BackgroundKind,
		ConversationID: in.ConversationID, SessionTitle: in.SessionTitle,
		AgentName: in.AgentName, AgentRole: in.AgentRole, Killed: in.Killed,
		GitRepo: in.GitRepo, GitBranch: in.GitBranch, Workspace: in.Workspace,
	}); err != nil {
		if errors.Is(err, tenant.ErrLink) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	s.attachShare(r.Context(), caller, id, ownerEmail, s.runDefaultVisibility(r.Context(), caller, id))
	if s.mpEngine != nil && strings.TrimSpace(in.SessionID) != "" {
		s.mpEngine.NotifySessionActivity(r.Context(), caller.OrgID, in.SessionID, id, false)
	}
	s.notifyLive(run.OrgID, "run_started", id)
	log.Printf("run created %s", id)
	writeJSON(w, http.StatusCreated, contract.CreateRunResponse{
		RunID:     id,
		ViewerURL: s.base(r) + "/runs/" + id + "/view",
	})
}

func (s *Server) backfillRunHostname(ctx context.Context, p tenant.Principal, runID, hostname string) {
	hostname = contract.CleanHostname(hostname)
	if hostname == "" || runID == "" {
		return
	}
	if s.accounts != nil {
		_, _ = s.accounts.SetRunHostname(ctx, p, runID, hostname)
	}
	if s.store != nil {
		if run, err := s.store.GetRun(ctx, runID); err == nil && run.Hostname == "" {
			run.Hostname = hostname
			if raw, merr := json.Marshal(run); merr == nil {
				_ = s.store.PutBytes(ctx, contract.RunKey(runID), raw)
				s.invalidateRunCache(runID)
			}
		}
	}
}

func (s *Server) defaultVisibility(ctx context.Context, orgID string) string {
	if s.accounts == nil || orgID == "" {
		return contract.VisPrivate
	}
	org, err := s.accounts.Org(ctx, orgID)
	if err != nil {
		return contract.VisPrivate
	}
	return org.EffectiveDefaultVisibility()
}

func (s *Server) redactPII(ctx context.Context, orgID string) bool {
	if s.accounts == nil || orgID == "" {
		return true
	}
	return s.accounts.OrgRedactPII(ctx, orgID)
}

func (s *Server) runDefaultVisibility(ctx context.Context, p tenant.Principal, runID string) string {
	if s.accounts != nil && p.OrgID != "" && runID != "" {
		if meta, err := s.accounts.GetRun(ctx, p, runID); err == nil && contract.ValidVisibility(meta.Visibility) {
			return meta.Visibility
		}
	}
	return s.defaultVisibility(ctx, p.OrgID)
}

func (s *Server) attachShare(ctx context.Context, p tenant.Principal, runID, ownerEmail, defaultVis string) {
	share, err := s.ensureShare(ctx, runID, ownerEmail, defaultVis)
	if err != nil {
		log.Printf("share %s: %v", runID, err)
		return
	}
	vis := share.Visibility
	if vis == "" {
		vis = contract.VisPrivate
	}
	if err := s.accounts.BindShare(ctx, p, runID, share.ShareID, vis); err != nil {
		log.Printf("bind share %s: %v", runID, err)
	}
}

func (s *Server) stepURL(r *http.Request, shareID string) string {
	base := strings.TrimRight(s.appURL, "/")
	if base == "" {
		base = s.base(r)
	}
	return base + "/s/" + shareID
}

func (s *Server) mayUseCorrelation(ctx context.Context, p tenant.Principal, run tenant.RunMeta) bool {
	if p.UploadRun != "" {
		return p.UploadRun == run.ID
	}
	owner := strings.ToLower(strings.TrimSpace(p.Email))
	if owner == "" {
		if org, err := s.accounts.Org(ctx, p.OrgID); err == nil {
			owner = strings.ToLower(strings.TrimSpace(org.OwnerEmail))
		}
	}
	return owner != "" && strings.EqualFold(owner, run.OwnerEmail)
}

func (s *Server) postFrames(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	batch, frames, err := readFrames(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(frames) == 0 {
		writeErr(w, http.StatusBadRequest, "no frames")
		return
	}
	if len(frames) > 50 {
		writeErr(w, http.StatusBadRequest, "at most 50 frames per request")
		return
	}
	redactPII := s.redactPII(r.Context(), s.caller(r).OrgID)
	seen := map[string]struct{}{}
	for i, f := range frames {
		f, err = contract.ValidateFramePII(f, redactPII)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		key := f.Branch + "#" + strconv.Itoa(f.Seq)
		if _, ok := seen[key]; ok {
			writeErr(w, http.StatusBadRequest, "duplicate seq in batch")
			return
		}
		seen[key] = struct{}{}
		frames[i] = f
	}
	if !s.ownRun(w, r, id) {
		return
	}
	if s.runFinalized(r.Context(), s.caller(r), id) {
		writeErr(w, http.StatusConflict, "run is finalized")
		return
	}
	if _, err := s.store.GetRun(r.Context(), id); err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	out, err := s.issueBatch(r, id, frames)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeFeedbackSeqHeader(r.Context(), w, s.caller(r).OrgID, id)
	if batch {
		writeJSON(w, http.StatusOK, contract.BatchFrameResponse{Frames: out})
		return
	}
	writeJSON(w, http.StatusOK, out[0])
}

func (s *Server) postHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if !s.ownRun(w, r, id) {
		return
	}
	if s.runFinalized(r.Context(), s.caller(r), id) {
		writeErr(w, http.StatusConflict, "run is finalized")
		return
	}
	now := time.Now().UTC()
	body, err := json.Marshal(map[string]string{"at": now.Format(time.RFC3339Nano)})
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.PutBytes(r.Context(), contract.HeartbeatKey(id), body); err != nil {
		s.fail(w, err)
		return
	}
	if s.accounts != nil {
		s.accounts.TouchRunLastActivity(r.Context(), s.caller(r).OrgID, id, now.UnixNano())
	}
	s.writeFeedbackSeqHeader(r.Context(), w, s.caller(r).OrgID, id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) runFinalized(ctx context.Context, p tenant.Principal, id string) bool {
	if s.accounts == nil || id == "" {
		return false
	}
	run, err := s.accounts.GetRun(ctx, p, id)
	return err == nil && run.Finalized
}

func (s *Server) heartbeatTime(ctx context.Context, id string) time.Time {
	if s.store == nil || id == "" {
		return time.Time{}
	}
	raw, err := s.store.GetBytes(ctx, contract.HeartbeatKey(id))
	if err != nil || len(raw) == 0 {
		return time.Time{}
	}
	var doc struct {
		At string `json:"at"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return time.Time{}
	}
	t, ok := contract.ParseStepTime(doc.At)
	if !ok {
		return time.Time{}
	}
	return t
}

func (s *Server) ownRun(w http.ResponseWriter, r *http.Request, id string) bool {
	p := s.caller(r)
	if p.UploadRun != "" && p.UploadRun != id {
		writeErr(w, http.StatusNotFound, "not found")
		return false
	}
	if err := s.accounts.OwnRun(r.Context(), p, id); err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return false
		}
		s.fail(w, err)
		return false
	}
	return true
}

func (s *Server) issue(r *http.Request, id string, f contract.Frame) (contract.FrameUpload, error) {
	if err := s.accounts.OwnRun(r.Context(), s.caller(r), id); err != nil {
		return contract.FrameUpload{}, err
	}
	outs, err := s.issueBatch(r, id, []contract.Frame{f})
	if err != nil {
		return contract.FrameUpload{}, err
	}
	return outs[0], nil
}

func (s *Server) issueBatch(r *http.Request, id string, frames []contract.Frame) ([]contract.FrameUpload, error) {
	if len(frames) == 0 {
		return nil, nil
	}
	ctx := r.Context()
	caller := s.caller(r)
	orgID := caller.OrgID
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	storedList := make([]contract.StoredFrame, len(frames))
	uploads := make([]contract.FrameUpload, len(frames))
	indexItems := make([]tenant.FrameIndexInput, len(frames))
	firstHost := ""
	anyDedup := false

	processOne := func(idx int) error {
		f := frames[idx]
		f.Branch = contract.NormalizeBranch(f.Branch)
		targetSeq := f.Seq
		if f.IdenticalToSeq > 0 && f.IdenticalToSeq < f.Seq {
			targetSeq = f.IdenticalToSeq
		}
		stored := contract.StoredFrame{
			Frame:       f,
			Object:      contract.FramePNG(id, f.Branch, targetSeq),
			ThumbObject: contract.FrameThumb(id, f.Branch, targetSeq),
			ReceivedAt:  nowStr,
		}
		body, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		if _, err := s.store.PutFrameSidecar(ctx, id, f.Branch, f.Seq, body); err != nil {
			return err
		}
		storedList[idx] = stored
		indexItems[idx] = tenant.FrameIndexInput{
			Seq:         f.Seq,
			App:         f.App,
			URL:         f.URL,
			WindowTitle: f.WindowTitle,
			Description: f.Description,
			NoteOrigin:  f.NoteOrigin,
			Branch:      f.Branch,
			Hostname:    f.Hostname,
		}
		if targetSeq != f.Seq {
			uploads[idx] = contract.FrameUpload{
				Seq:          f.Seq,
				UploadURL:    "",
				Object:       stored.Object,
				ThumbObject:  stored.ThumbObject,
				Deduplicated: true,
			}
			return nil
		}
		var (
			u, thumbURL string
			uErr, tErr  error
			wg          sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			u, uErr = s.store.UploadURL(ctx, r, id, f.Seq, orgID, f.Branch)
		}()
		go func() {
			defer wg.Done()
			thumbURL, tErr = s.store.ThumbUploadURL(ctx, r, id, f.Seq, orgID, f.Branch)
		}()
		wg.Wait()
		if uErr != nil {
			return uErr
		}
		if tErr != nil {
			log.Printf("thumb upload url %s/%d: %v", id, f.Seq, tErr)
			thumbURL = ""
		}
		uploads[idx] = contract.FrameUpload{
			Seq:            f.Seq,
			UploadURL:      u,
			Object:         stored.Object,
			ThumbUploadURL: thumbURL,
			ThumbObject:    stored.ThumbObject,
		}
		return nil
	}

	if len(frames) == 1 {
		if err := processOne(0); err != nil {
			return nil, err
		}
	} else {
		const maxWorkers = 8
		workers := len(frames)
		if workers > maxWorkers {
			workers = maxWorkers
		}
		jobs := make(chan int, len(frames))
		for i := range frames {
			jobs <- i
		}
		close(jobs)
		errs := make([]error, len(frames))
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					errs[idx] = processOne(idx)
				}
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return nil, err
			}
		}
	}

	if err := s.accounts.IndexFrames(ctx, caller, id, indexItems, true); err != nil {
		return nil, err
	}
	for i, stored := range storedList {
		s.recordLiveFrameCache(id, stored)
		if firstHost == "" && stored.Hostname != "" {
			firstHost = stored.Hostname
		}
		if uploads[i].Deduplicated {
			anyDedup = true
		}
	}
	if firstHost != "" {
		s.backfillRunHostname(ctx, caller, id, firstHost)
	}
	if anyDedup {
		s.notifyLive(orgID, "screenshot", id)
	} else {
		s.notifyLive(orgID, "run_updated", id)
	}
	return uploads, nil
}

func (s *Server) resolveCanonicalSeq(ctx context.Context, id, branch string, seq int) (int, bool) {
	branch = contract.NormalizeBranch(branch)
	cur := seq
	for hops := 0; hops < 4; hops++ {
		raw, err := s.store.GetBytes(ctx, contract.FrameSidecar(id, branch, cur))
		if err != nil {
			return 0, false
		}
		var sf contract.StoredFrame
		if json.Unmarshal(raw, &sf) != nil || sf.IdenticalToSeq <= 0 || sf.IdenticalToSeq >= cur {
			break
		}
		cur = sf.IdenticalToSeq
	}
	if cur != seq {
		return cur, true
	}
	return 0, false
}

func (s *Server) openFrameResolved(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error) {
	rc, err := s.store.OpenFrame(ctx, id, branch, seq)
	if err == nil || !errors.Is(err, errNotFound) {
		return rc, err
	}
	if target, ok := s.resolveCanonicalSeq(ctx, id, branch, seq); ok {
		return s.store.OpenFrame(ctx, id, branch, target)
	}
	return nil, err
}

func (s *Server) imageSizeResolved(ctx context.Context, id, branch string, seq int) (int64, error) {
	sz, err := s.store.ImageSize(ctx, id, branch, seq)
	if err == nil || !errors.Is(err, errNotFound) {
		return sz, err
	}
	if target, ok := s.resolveCanonicalSeq(ctx, id, branch, seq); ok {
		return s.store.ImageSize(ctx, id, branch, target)
	}
	return 0, err
}

func (s *Server) openThumbResolved(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error) {
	rc, err := s.store.OpenThumb(ctx, id, branch, seq)
	if err == nil || !errors.Is(err, errNotFound) {
		return rc, err
	}
	if target, ok := s.resolveCanonicalSeq(ctx, id, branch, seq); ok {
		return s.store.OpenThumb(ctx, id, branch, target)
	}
	return nil, err
}

func (s *Server) thumbSizeResolved(ctx context.Context, id, branch string, seq int) (int64, error) {
	sz, err := s.store.ThumbSize(ctx, id, branch, seq)
	if err == nil || !errors.Is(err, errNotFound) {
		return sz, err
	}
	if target, ok := s.resolveCanonicalSeq(ctx, id, branch, seq); ok {
		return s.store.ThumbSize(ctx, id, branch, target)
	}
	return 0, err
}

func (s *Server) frameReadyResolved(ctx context.Context, id, branch string, seq int) bool {
	if sz, err := s.thumbSizeResolved(ctx, id, branch, seq); err == nil && sz > 0 {
		return true
	}
	if sz, err := s.imageSizeResolved(ctx, id, branch, seq); err == nil && sz > 0 {
		return true
	}
	return false
}

// ensureFrameThumb returns the compressed, resized JPEG thumbnail copy for one
// frame. When the thumbnail object already exists in storage, it is read directly
// without decoding the full PNG or assembling a manifest. Legacy frames that only
// have a stored PNG lazily encode and persist the thumbnail copy on first read.
func (s *Server) ensureFrameThumb(ctx context.Context, id, branch string, seq int) ([]byte, string, error) {
	if rc, err := s.openThumbResolved(ctx, id, branch, seq); err == nil {
		body, readErr := io.ReadAll(io.LimitReader(rc, 2<<20))
		rc.Close()
		if readErr == nil && len(body) > 0 {
			return body, contract.ThumbContentType, nil
		}
	}
	rc, err := s.openFrameResolved(ctx, id, branch, seq)
	if err != nil {
		return nil, "", err
	}
	rawPNG, readErr := io.ReadAll(io.LimitReader(rc, 32<<20))
	rc.Close()
	if readErr != nil {
		return nil, "", readErr
	}
	if len(rawPNG) == 0 {
		return nil, "", errNotFound
	}
	thumb, err := contract.EncodeThumbnail(rawPNG)
	if err != nil {
		return nil, "", err
	}
	targetSeq := seq
	if canon, ok := s.resolveCanonicalSeq(ctx, id, branch, seq); ok {
		targetSeq = canon
	}
	_ = s.store.SaveThumb(ctx, id, contract.NormalizeBranch(branch), targetSeq, thumb, false)
	return thumb, contract.ThumbContentType, nil
}

func (s *Server) finalize(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if !s.ownRun(w, r, id) {
		return
	}
	var fin contract.FinalizeRequest
	if r.Body != nil {
		rawReq, rerr := io.ReadAll(io.LimitReader(r.Body, 16<<10))
		if rerr != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		trimmed := strings.TrimSpace(string(rawReq))
		if trimmed != "" && trimmed != "{}" {
			if err := json.Unmarshal([]byte(trimmed), &fin); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid json")
				return
			}
		}
	}
	man, err := s.finalizeRunWithMeta(r.Context(), s.caller(r), id, fin)
	if err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	log.Printf("finalized %s frames=%d gaps=%d", id, man.FrameCount, len(man.Gaps))
	writeJSON(w, http.StatusOK, contract.FinalizeResponse{
		OK:         true,
		FrameCount: man.FrameCount,
		Gaps:       man.Gaps,
	})
}

func (s *Server) finalizeRun(ctx context.Context, p tenant.Principal, id, outcome, status, reason string) (contract.Manifest, error) {
	return s.finalizeRunWithMeta(ctx, p, id, contract.FinalizeRequest{
		Outcome: outcome,
		Status:  status,
		Reason:  reason,
	})
}

func (s *Server) finalizeRunWithMeta(ctx context.Context, p tenant.Principal, id string, in contract.FinalizeRequest) (contract.Manifest, error) {
	man, err := s.manifest(ctx, id)
	if err != nil {
		return contract.Manifest{}, err
	}
	if strings.TrimSpace(in.Outcome) != "" || strings.TrimSpace(in.Status) != "" || strings.TrimSpace(in.Reason) != "" {
		man.Outcome, man.OutcomeDetail = contract.ClassifyStepOutcome(in.Outcome, in.Status, in.Reason)
	}
	if in.Killed {
		man.Killed = true
	}
	man.Finalized = true
	if man.FinalizedAt == "" {
		if finAt, ok := contract.ParseStepTime(in.FinalizedAt); ok {
			man.FinalizedAt = finAt.UTC().Format(time.RFC3339Nano)
		} else {
			man.FinalizedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
	}
	raw, err := json.Marshal(man)
	if err != nil {
		return contract.Manifest{}, err
	}
	if err := s.store.PutManifest(ctx, id, raw); err != nil {
		return contract.Manifest{}, err
	}
	_ = s.accounts.UpdateRunSessionMeta(ctx, p, id, tenant.RunSessionMetaUpdate{
		ConversationID: in.ConversationID,
		SessionTitle:   in.SessionTitle,
		AgentName:      in.AgentName,
		AgentRole:      in.AgentRole,
		Killed:         in.Killed,
		GitRepo:        in.GitRepo,
		GitBranch:      in.GitBranch,
		Workspace:      in.Workspace,
	})
	if err := s.accounts.MarkFinal(ctx, p, id); err != nil {
		return contract.Manifest{}, err
	}
	s.attachShare(ctx, p, id, p.Email, s.runDefaultVisibility(ctx, p, id))
	s.invalidateRunCache(id)
	s.warmPreview(ctx, id, man)
	s.syncFinalizedManifest(ctx, p.OrgID, id, man)
	if s.mpEngine != nil {
		var sid string
		if rm, rerr := s.accounts.GetRun(ctx, p, id); rerr == nil {
			sid = rm.SessionID
		}
		s.mpEngine.NotifySessionActivity(ctx, p.OrgID, sid, id, true)
	}
	s.notifyLive(p.OrgID, "run_completed", id)
	s.enqueueMemoryRun(p.OrgID, id)
	return man, nil
}

func (s *Server) reopenFinalizedRun(ctx context.Context, p tenant.Principal, id string) bool {
	if s == nil || s.store == nil || s.accounts == nil || !contract.ValidRunID(id) || p.OrgID == "" {
		return false
	}
	if err := s.store.DeleteManifest(ctx, id); err != nil {
		return false
	}
	if err := s.accounts.ReopenRun(ctx, p, id); err != nil {
		return false
	}
	s.evictRunCache(id)
	s.invalidateRunCache(id)
	s.notifyLive(p.OrgID, "run_updated", id)
	return true
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	if !s.require(w, r, tenant.ScopeRead) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	man, err := s.manifest(r.Context(), id)
	if err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	if !man.Finalized {
		if reaped, ok := s.maybeReapSingleRun(r.Context(), s.caller(r).OrgID, id, time.Now().UTC()); ok {
			man = reaped
		}
	}
	writeJSON(w, http.StatusOK, man)
}

func (s *Server) getFrame(w http.ResponseWriter, r *http.Request) {
	if !s.requireAny(w, r, tenant.ScopeRead) {
		return
	}
	if !s.runVisible(r, r.PathValue("id")) {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		http.NotFound(w, r)
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		http.NotFound(w, r)
		return
	}
	rc, err := s.openFrameResolved(r.Context(), id, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", contract.ImageContentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = io.Copy(w, rc)
}

func (s *Server) putUpload(w http.ResponseWriter, r *http.Request) {
	ls, ok := s.store.(*localStore)
	if !ok {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if !contract.ValidRunID(id) || err != nil || seq < 1 || seq > contract.MaxSeq {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	branch := r.URL.Query().Get("b")
	isThumb := r.URL.Query().Get("kind") == "thumb"
	var org string
	var validTok bool
	if isThumb {
		org, validTok = ls.checkThumbToken(id, seq, r.URL.Query().Get("t"), branch)
	} else {
		org, validTok = ls.checkToken(id, seq, r.URL.Query().Get("t"), branch)
	}
	if !validTok {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if err := s.accounts.OwnRun(r.Context(), tenant.Principal{OrgID: org}, id); err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if isThumb {
		if ct != contract.ThumbContentType {
			writeErr(w, http.StatusUnsupportedMediaType, "content type must be image/jpeg")
			return
		}
	} else if ct != contract.ImageContentType {
		writeErr(w, http.StatusUnsupportedMediaType, "content type must be image/png")
		return
	}
	if r.Header.Get(contract.GenerationMatchHeader) != contract.GenerationMatchValue {
		writeErr(w, http.StatusBadRequest, "x-goog-if-generation-match: 0 is required")
		return
	}
	if _, err := s.store.GetRun(r.Context(), id); err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	if isThumb {
		thumbBody, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
		if readErr != nil {
			s.fail(w, readErr)
			return
		}
		err = s.store.SaveThumb(r.Context(), id, branch, seq, thumbBody, true)
		if errors.Is(err, errExists) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		if s.runCache != nil {
			s.runCache.markReady(id, branch, seq)
		}
		if s.accounts != nil && org != "" {
			s.accounts.MarkRunPreviewReady(r.Context(), org, id, branch, seq)
		}
		s.notifyLive(org, "screenshot", id)
		w.WriteHeader(http.StatusOK)
		return
	}
	pngBody, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if readErr != nil {
		s.fail(w, readErr)
		return
	}
	err = s.store.SaveFrame(r.Context(), id, branch, seq, bytes.NewReader(pngBody), true)
	if errors.Is(err, errExists) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if sz, terr := s.store.ThumbSize(r.Context(), id, branch, seq); terr != nil || sz <= 0 {
		if thumbBody, encErr := contract.EncodeThumbnail(pngBody); encErr == nil && len(thumbBody) > 0 {
			_ = s.store.SaveThumb(r.Context(), id, branch, seq, thumbBody, true)
		}
	}
	if s.runCache != nil {
		s.runCache.markReady(id, branch, seq)
	}
	if s.accounts != nil && org != "" {
		s.accounts.MarkRunPreviewReady(r.Context(), org, id, branch, seq)
	}
	s.notifyLive(org, "screenshot", id)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) manifest(ctx context.Context, id string) (contract.Manifest, error) {
	run, err := s.store.GetRun(ctx, id)
	if err != nil {
		return contract.Manifest{}, err
	}
	blobs, err := s.store.ListSidecars(ctx, id)
	if err != nil {
		return contract.Manifest{}, err
	}
	finalized, err := s.store.HasManifest(ctx, id)
	if err != nil {
		return contract.Manifest{}, err
	}
	man, err := assemble(run, blobs, finalized)
	if err != nil {
		return contract.Manifest{}, err
	}
	if finalized {
		if raw, merr := s.store.GetBytes(ctx, contract.ManifestKey(id)); merr == nil {
			var stored contract.Manifest
			if json.Unmarshal(raw, &stored) == nil {
				man.FinalizedAt = stored.FinalizedAt
				man.Outcome = stored.Outcome
				man.OutcomeDetail = stored.OutcomeDetail
				if stored.Killed {
					man.Killed = true
				}
				if man.Hostname == "" && stored.Hostname != "" {
					man.Hostname = stored.Hostname
				}
			}
		}
	}
	if man.Hostname == "" && s.accounts != nil && run.OrgID != "" {
		if meta, merr := s.accounts.GetRun(ctx, tenant.Principal{OrgID: run.OrgID, Scopes: map[string]bool{tenant.ScopeRead: true}}, id); merr == nil && meta.Hostname != "" {
			man.Hostname = meta.Hostname
		}
	}
	return man, nil
}

func (s *Server) auth(w http.ResponseWriter, r *http.Request) bool {
	return s.require(w, r, tenant.ScopeWrite)
}

type principalKey struct{}

func (s *Server) require(w http.ResponseWriter, r *http.Request, scope string) bool {
	if scope == "" {
		return s.requireAny(w, r)
	}
	return s.requireAny(w, r, scope)
}

func (s *Server) requireAny(w http.ResponseWriter, r *http.Request, scopes ...string) bool {
	p, err := s.lookupPrincipal(r)
	if errors.Is(err, tenant.ErrNotFound) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if errors.Is(err, tenant.ErrAPIKeysDisabled) {
		writeErr(w, http.StatusForbidden, "API keys are disabled by organization policy; run `23step login` to authenticate with OAuth")
		return false
	}
	if errors.Is(err, tenant.ErrMemberDisabled) {
		writeErr(w, http.StatusForbidden, "account is not enabled in this organization")
		return false
	}
	if errors.Is(err, tenant.ErrForbidden) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return false
	}
	if err != nil {
		s.fail(w, err)
		return false
	}
	if len(scopes) > 0 {
		ok := false
		for _, sc := range scopes {
			if sc == "" || p.Has(sc) {
				ok = true
				break
			}
		}
		if !ok {
			writeErr(w, http.StatusForbidden, "missing scope")
			return false
		}
	}
	*r = *r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
	return true
}

func (s *Server) optionalPrincipal(r *http.Request) (tenant.Principal, bool) {
	p, err := s.lookupPrincipal(r)
	if err != nil {
		if !errors.Is(err, tenant.ErrNotFound) && !errors.Is(err, tenant.ErrMemberDisabled) && !errors.Is(err, tenant.ErrAPIKeysDisabled) && !errors.Is(err, tenant.ErrForbidden) {
			log.Printf("principal lookup: %v", err)
		}
		return tenant.Principal{}, false
	}
	return p, true
}

func (s *Server) resolveOAuthBearer(r *http.Request, token string) (tenant.Principal, error) {
	now := s.oauthNow().UTC()
	var reqOrigin string
	if r != nil && r.Host != "" {
		scheme := "https"
		if !cookieSecure(r) {
			scheme = "http"
		}
		reqOrigin = tenant.NormalizeOAuthResource(scheme + "://" + r.Host)
	}
	primary := reqOrigin
	if primary == "" {
		primary = tenant.NormalizeOAuthResource(s.publicBase)
	}
	p, err := s.accounts.ResolveOAuthAccessToken(r.Context(), token, primary, now)
	if err == nil || !errors.Is(err, tenant.ErrForbidden) {
		return p, err
	}
	// Allow tokens bound to https://api.23step.com when hitting companion app.23step.com
	// API endpoints (e.g. /auth/me, /app/live/events, /app/live/preferences), while keeping
	// MCP-bound tokens (https://mcp.23step.com) strictly isolated from the REST API.
	if primary == tenant.NormalizeOAuthResource("https://app.23step.com") {
		if p2, err2 := s.accounts.ResolveOAuthAccessToken(r.Context(), token, "https://api.23step.com", now); err2 == nil {
			return p2, nil
		}
	}
	if pub := tenant.NormalizeOAuthResource(s.publicBase); pub != "" && pub != primary && !strings.Contains(pub, "mcp.23step.com") {
		if p2, err2 := s.accounts.ResolveOAuthAccessToken(r.Context(), token, pub, now); err2 == nil {
			return p2, nil
		}
	}
	return tenant.Principal{}, err
}

func (s *Server) lookupPrincipal(r *http.Request) (tenant.Principal, error) {
	if p, ok := r.Context().Value(principalKey{}).(tenant.Principal); ok && p.OrgID != "" {
		return p, nil
	}
	header := r.Header.Get("Authorization")
	if len(header) > 7 && strings.EqualFold(header[:7], "bearer ") {
		token := strings.TrimSpace(header[7:])
		if strings.HasPrefix(token, "up_") {
			return s.accounts.ResolveUploadToken(r.Context(), token)
		}
		if strings.HasPrefix(token, tenant.OAuthAccessPrefix) {
			return s.resolveOAuthBearer(r, token)
		}
		return s.accounts.ResolveKey(r.Context(), token)
	}
	if targetEmail, targetOrg, ok := s.activePerspective(r); ok {
		p, err := s.accounts.PrincipalForPerspective(r.Context(), targetEmail, targetOrg)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, tenant.ErrNotFound) {
			return tenant.Principal{}, err
		}
	}
	var sessionErr error
	if email := s.sessionEmail(r); email != "" {
		p, err := s.accounts.PrincipalForEmailInOrg(r.Context(), email, s.activeOrgID(r, email))
		if errors.Is(err, tenant.ErrNotFound) {
			if proxyEmail, _, ok := s.authProxyIdentity(r); ok && proxyEmail == email {
				p, err = s.accounts.EnsureSelfHostMember(r.Context(), proxyEmail, s.authProxyOrg())
			}
		}
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, tenant.ErrNotFound) && !errors.Is(err, tenant.ErrMemberDisabled) {
			return tenant.Principal{}, err
		}
		if errors.Is(err, tenant.ErrMemberDisabled) {
			sessionErr = err
		}
	}
	if sessionErr != nil {
		return tenant.Principal{}, sessionErr
	}
	return tenant.Principal{}, tenant.ErrNotFound
}

func (s *Server) caller(r *http.Request) tenant.Principal {
	if p, ok := r.Context().Value(principalKey{}).(tenant.Principal); ok && p.OrgID != "" {
		return p
	}
	p, _ := s.optionalPrincipal(r)
	return p
}

func (s *Server) runVisible(r *http.Request, id string) bool {
	p := s.caller(r)
	if p.OrgID == "" || !contract.ValidRunID(id) {
		return false
	}
	_, err := s.accounts.GetRun(r.Context(), p, id)
	return err == nil
}

var errPlanLimited = errors.New("plan limit")

func (s *Server) effectivePlan(org tenant.Org) billing.Plan {
	if org.SelfHost || s.edition == "oss" || s.edition == "enterprise" {
		if org.EffectivePlanID() == "enterprise" {
			plan := s.plans.Get("enterprise")
			plan.Seats = org.PlanSeatLimit()
			plan.RunsPerMonth = org.PlanRunsLimit()
			plan.AICreditsPerMonth = org.PlanAICreditLimit()
			plan.UnlimitedRetention = true
			return plan
		}
		return billing.Plan{
			ID:                 "selfhost",
			Name:               "Self-Hosted",
			Seats:              0,
			RunsPerMonth:       0,
			RetentionDays:      365,
			MediaRetentionDays: 365,
			UnlimitedRetention: true,
			AICreditsPerMonth:  0,
			KeyRPM:             6000,
			OrgRPM:             15000,
			DailyImageBytes:    0,
		}
	}
	if !org.Paid() {
		return s.plans.Get("free")
	}
	plan := s.plans.Get(org.Plan)
	if plan.ID == "enterprise" {
		if org.EnterpriseSeats > 0 {
			plan.Seats = org.EnterpriseSeats
		}
		if org.EnterpriseRunsPerMonth > 0 {
			plan.RunsPerMonth = org.EnterpriseRunsPerMonth
		}
		if org.EnterpriseAICredits > 0 {
			plan.AICreditsPerMonth = org.EnterpriseAICredits
		}
	}
	return plan
}

func (s *Server) withinPlan(ctx context.Context, orgID string) error {
	org, err := s.accounts.Org(ctx, orgID)
	if err != nil {
		return err
	}
	plan := s.effectivePlan(org)
	since := time.Now().UTC().AddDate(0, 0, -31).Format(time.RFC3339)
	n, err := s.accounts.CountRunsSince(ctx, orgID, since)
	if err != nil {
		return err
	}
	if plan.RunsPerMonth > 0 && n >= plan.RunsPerMonth {
		return fmt.Errorf("%w: plan %s allows %d runs per month", errPlanLimited, plan.Name, plan.RunsPerMonth)
	}
	return nil
}

func bearerOK(header, token string) bool {
	if len(header) < 7 || !strings.EqualFold(header[:6], "bearer") || header[6] != ' ' {
		return false
	}
	got := sha256.Sum256([]byte(header[7:]))
	want := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func (s *Server) base(r *http.Request) string {
	if s.publicBase != "" {
		return s.publicBase
	}
	if ls, ok := s.store.(*localStore); ok {
		if b := ls.base(r); b != "" {
			return b
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = p
	}
	return scheme + "://" + r.Host
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

func (s *Server) failPage(w http.ResponseWriter, r *http.Request, err error) {
	if r == nil || !browserHTML(r) || wantsJSON(r) || strings.TrimSpace(r.URL.Query().Get("format")) != "" {
		s.fail(w, err)
		return
	}
	log.Printf("page error (%s): %v", r.URL.Path, err)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", s.stepCSP())
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = io.WriteString(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>23step · Temporary issue</title>`+appHeadLinks+`</head><body>`+string(s.pageHeader(r, ""))+`<main class="wrap"><section class="card" style="max-width:560px;margin:48px auto;padding:28px"><h1 style="margin:0 0 10px;font-size:1.25rem">Temporary overload loading this view</h1><p style="margin:0 0 18px;color:var(--mute);line-height:1.5">Many runs are active right now and this request timed out or hit a temporary backend error. Your run data is safe.</p><div style="display:flex;gap:10px;align-items:center"><a class="btn" href="">Try again</a><a class="ghost" href="/app/runs">Back to runs</a></div></section></main></body></html>`)
}

func readFrames(r *http.Request) (bool, []contract.Frame, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return false, nil, err
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		return false, nil, fmt.Errorf("invalid json")
	}
	if _, ok := probe["frames"]; ok {
		var wrap contract.BatchFrameRequest
		if err := json.Unmarshal(body, &wrap); err != nil {
			return true, nil, fmt.Errorf("invalid json")
		}
		return true, wrap.Frames, nil
	}
	var one contract.Frame
	if err := json.Unmarshal(body, &one); err != nil {
		return false, nil, fmt.Errorf("invalid json")
	}
	return false, []contract.Frame{one}, nil
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}
