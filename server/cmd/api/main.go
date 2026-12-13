package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/23Step/23step/server/internal/api"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

func main() {
	if len(os.Args) >= 2 && (os.Args[1] == "version" || os.Args[1] == "-v" || os.Args[1] == "--version") {
		os.Exit(selfupdate.RunVersionCLI("23step-api", os.Args[2:]))
	}
	log.SetPrefix("23step-api: ")
	log.SetFlags(log.LstdFlags)
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "23step-api: %s\n", err)
		os.Exit(1)
	}
}

func run() error {
	addr := ":" + env("PORT", "8080")
	if v := os.Getenv("STEP23_ADDR"); v != "" {
		addr = v
	}
	for i := 1; i < len(os.Args); i++ {
		if os.Args[i] == "--addr" && i+1 < len(os.Args) {
			addr = os.Args[i+1]
			i++
		}
	}
	isStandaloneWorker := temporalWorkerMode()
	disableEmbedded := os.Getenv("STEP23_DISABLE_EMBEDDED_TEMPORAL_WORKER")
	if isStandaloneWorker && disableEmbedded == "" {
		disableEmbedded = "1"
	}
	edition := strings.ToLower(strings.TrimSpace(env("STEP23_EDITION", api.BuildEdition)))
	defaultStorage := "gcs"
	defaultServeApp := ""
	defaultServeMCP := ""
	if edition == "oss" || edition == "enterprise" {
		defaultStorage = "local"
		defaultServeApp = "1"
		defaultServeMCP = "1"
	}
	llmProvider, llmKey := resolveBYOKLLM()
	cfg := api.Config{
		Token:                         os.Getenv("STEP23_TOKEN"),
		Storage:                       env("STEP23_STORAGE", defaultStorage),
		LocalDir:                      env("STEP23_LOCAL_DIR", "data"),
		DistDir:                       os.Getenv("STEP23_DIST_DIR"),
		Bucket:                        os.Getenv("STEP23_BUCKET"),
		DistBucket:                    os.Getenv("STEP23_DIST_BUCKET"),
		SAEmail:                       os.Getenv("STEP23_SA_EMAIL"),
		PublicBase:                    os.Getenv("STEP23_PUBLIC_URL"),
		OwnerEmail:                    seedEmail(edition),
		GoogleClient:                  os.Getenv("STEP23_GOOGLE_CLIENT_ID"),
		MicrosoftClient:               os.Getenv("STEP23_MICROSOFT_CLIENT_ID"),
		MicrosoftSecret:               os.Getenv("STEP23_MICROSOFT_CLIENT_SECRET"),
		MicrosoftTenant:               os.Getenv("STEP23_MICROSOFT_TENANT"),
		GitHubClient:                  os.Getenv("STEP23_GITHUB_CLIENT_ID"),
		GitHubSecret:                  os.Getenv("STEP23_GITHUB_CLIENT_SECRET"),
		Team:                          os.Getenv("STEP23_TEAM"),
		SessionSecret:                 os.Getenv("STEP23_SESSION_SECRET"),
		MediaKey:                      os.Getenv("STEP23_MEDIA_KEY"),
		MigrateURL:                    os.Getenv("STEP23_MIGRATE_URL"),
		RuntimeRole:                   env("STEP23_DB_RUNTIME_ROLE", "step23_runtime"),
		DatabaseURL:                   os.Getenv("DATABASE_URL"),
		AppURL:                        os.Getenv("STEP23_APP_URL"),
		AllowedHosts:                  os.Getenv("STEP23_ALLOWED_HOSTS"),
		StatusAPIURL:                  os.Getenv("STEP23_API_URL"),
		StatusMCPURL:                  os.Getenv("STEP23_MCP_URL"),
		StatusSiteURL:                 os.Getenv("STEP23_SITE_URL"),
		StripeSecret:                  os.Getenv("STRIPE_SECRET_KEY"),
		StripeWebhook:                 os.Getenv("STRIPE_WEBHOOK_SECRET"),
		StripePrice:                   os.Getenv("STRIPE_PRICE_PRO"),
		StripePriceTeam:               os.Getenv("STRIPE_PRICE_TEAM"),
		StripePriceProAnnual:          os.Getenv("STRIPE_PRICE_PRO_ANNUAL"),
		StripePriceTeamAnnual:         os.Getenv("STRIPE_PRICE_TEAM_ANNUAL"),
		StripePriceCredits100:         os.Getenv("STRIPE_PRICE_CREDITS_100"),
		StripePriceCredits300:         os.Getenv("STRIPE_PRICE_CREDITS_300"),
		StripePriceCredits1000:        os.Getenv("STRIPE_PRICE_CREDITS_1000"),
		StripeAutoTax:                 os.Getenv("STRIPE_AUTOMATIC_TAX"),
		AdminEmails:                   os.Getenv("STEP23_ADMIN_EMAILS"),
		PreprodAllowedEmails:          os.Getenv("STEP23_PREPROD_ALLOWED_EMAILS"),
		ServeMCP:                      env("STEP23_SERVE_MCP", defaultServeMCP),
		MaxAskWaitSecondsRaw:          os.Getenv("STEP23_MCP_MAX_ASK_WAIT_SECONDS"),
		ServeApp:                      env("STEP23_SERVE_APP", defaultServeApp),
		AppVersion:                    os.Getenv("STEP23_VERSION"),
		AppCommit:                     os.Getenv("STEP23_COMMIT"),
		AppBuiltAt:                    os.Getenv("STEP23_BUILT_AT"),
		Environment:                   os.Getenv("STEP23_ENV"),
		RevisionTag:                   os.Getenv("STEP23_REVISION_TAG"),
		RevisionURLs:                  os.Getenv("STEP23_REVISIONS"),
		StaleRunTimeoutRaw:            os.Getenv("STEP23_STALE_RUN_TIMEOUT"),
		TemporalAddress:               os.Getenv("STEP23_TEMPORAL_ADDRESS"),
		TemporalNamespace:             os.Getenv("STEP23_TEMPORAL_NAMESPACE"),
		TemporalTaskQueue:             os.Getenv("STEP23_TEMPORAL_TASK_QUEUE"),
		TemporalAPIKey:                os.Getenv("STEP23_TEMPORAL_API_KEY"),
		TemporalTLS:                   os.Getenv("STEP23_TEMPORAL_TLS"),
		DisableEmbeddedTemporalWorker: disableEmbedded,
		SessionCompleteQuietRaw:       os.Getenv("STEP23_SESSION_COMPLETE_QUIET"),
		VertexProject:                 env("STEP23_VERTEX_PROJECT", os.Getenv("GOOGLE_CLOUD_PROJECT")),
		VertexLocation:                env("STEP23_VERTEX_LOCATION", "global"),
		VertexEmbedLocation:           os.Getenv("STEP23_VERTEX_EMBED_LOCATION"),
		VertexEmbedModel:              os.Getenv("STEP23_VERTEX_EMBED_MODEL"),
		VertexModel:                   os.Getenv("STEP23_VERTEX_MODEL"),
		VertexDeepModel:               os.Getenv("STEP23_VERTEX_DEEP_MODEL"),
		VertexThinkingLevel:           os.Getenv("STEP23_VERTEX_THINKING_LEVEL"),
		VertexEndpoint:                os.Getenv("STEP23_VERTEX_ENDPOINT"),
		SupportAllowedOrigins:         os.Getenv("STEP23_SUPPORT_ALLOWED_ORIGINS"),
		SupportDailyLimit:             os.Getenv("STEP23_SUPPORT_DAILY_LIMIT"),
		SupportStaticBaseURL:          os.Getenv("STEP23_SUPPORT_STATIC_BASE_URL"),
		Edition:                       edition,
		LocalAuth:                     os.Getenv("STEP23_LOCAL_AUTH"),
		LocalAdminEmail:               os.Getenv("STEP23_LOCAL_ADMIN_EMAIL"),
		LocalAdminPassword:            os.Getenv("STEP23_LOCAL_ADMIN_PASSWORD"),
		LocalAdminName:                os.Getenv("STEP23_LOCAL_ADMIN_NAME"),
		OIDCIssuer:                    os.Getenv("STEP23_OIDC_ISSUER"),
		OIDCClientID:                  os.Getenv("STEP23_OIDC_CLIENT_ID"),
		OIDCClientSecret:              os.Getenv("STEP23_OIDC_CLIENT_SECRET"),
		OIDCName:                      os.Getenv("STEP23_OIDC_NAME"),
		OIDCScopes:                    os.Getenv("STEP23_OIDC_SCOPES"),
		OIDCAllowedDomains:            os.Getenv("STEP23_OIDC_ALLOWED_DOMAINS"),
		OIDCDefaultOrg:                os.Getenv("STEP23_OIDC_DEFAULT_ORG"),
		AuthProxyHeader:               os.Getenv("STEP23_AUTH_PROXY_HEADER"),
		AuthProxyNameHeader:           os.Getenv("STEP23_AUTH_PROXY_NAME_HEADER"),
		AuthProxyTrustedCIDRs:         os.Getenv("STEP23_AUTH_PROXY_TRUSTED_CIDRS"),
		AuthProxyDefaultOrg:           os.Getenv("STEP23_AUTH_PROXY_DEFAULT_ORG"),
		LLMProvider:                   llmProvider,
		LLMAPIKey:                     llmKey,
		LLMModel:                      os.Getenv("STEP23_LLM_MODEL"),
		LLMDeepModel:                  os.Getenv("STEP23_LLM_DEEP_MODEL"),
		LLMBaseURL:                    os.Getenv("STEP23_LLM_BASE_URL"),
		BadgeRelayURL:                 os.Getenv("STEP23_BADGE_RELAY_URL"),
		BadgeRelayKey:                 os.Getenv("STEP23_BADGE_RELAY_KEY"),
		LicenseKey:                    os.Getenv("STEP23_LICENSE_KEY"),
		LicenseKeyFile:                os.Getenv("STEP23_LICENSE_KEY_FILE"),
		LicensePubKey:                 os.Getenv("STEP23_LICENSE_PUBKEY"),
	}
	for i := 1; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--storage":
			if i+1 < len(os.Args) {
				cfg.Storage = os.Args[i+1]
				i++
			}
		case "--data":
			if i+1 < len(os.Args) {
				cfg.LocalDir = os.Args[i+1]
				i++
			}
		}
	}
	if autoSecretsEnabled(edition, cfg.Storage) {
		if err := ensureLocalSecrets(&cfg); err != nil {
			return fmt.Errorf("auto-secrets: %w", err)
		}
	}
	srv, err := api.New(cfg)
	if err != nil {
		return err
	}
	defer srv.Close()
	if retainMode() {
		n, err := srv.PurgeDue(context.Background())
		if err != nil {
			return err
		}
		log.Printf("retention deleted %d steps", n)
		return nil
	}
	if isStandaloneWorker {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		log.Printf("starting standalone marketplace Temporal worker")
		return srv.RunTemporalWorker(ctx)
	}
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("listening on %s storage=%s (bearer required; /view, frame GETs, and /install.sh are open)", addr, cfg.Storage)
		errCh <- httpSrv.ListenAndServe()
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-sig:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(ctx)
}

func retainMode() bool {
	return workerMode("retain")
}

func temporalWorkerMode() bool {
	for _, m := range []string{
		"temporal-worker",
		"marketplace-worker",
		"lastlook-worker",
		"lore-worker",
		"stride-worker",
		"aegis-worker",
		"attest-worker",
		"shiplog-worker",
		"schemawatch-worker",
		"testforge-worker",
		"debtradar-worker",
		"polygraph-worker",
		"guidecraft-worker",
		"techradar-worker",
		"skilled-worker",
	} {
		if workerMode(m) {
			return true
		}
	}
	return false
}

func workerMode(name string) bool {
	if os.Getenv("STEP23_MODE") == name {
		return true
	}
	return len(os.Args) > 1 && os.Args[1] == name
}

func seedEmail(edition string) string {
	if v := os.Getenv("STEP23_SEED_EMAIL"); v != "" {
		return v
	}
	if v := os.Getenv("STEP23_OWNER_EMAIL"); v != "" {
		return v
	}
	if edition == "oss" || edition == "enterprise" {
		if v := strings.TrimSpace(os.Getenv("STEP23_LOCAL_ADMIN_EMAIL")); v != "" {
			return v
		}
		return "admin@localhost"
	}
	return "konradjanica@23step.com"
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func resolveBYOKLLM() (provider, apiKey string) {
	provider = strings.TrimSpace(os.Getenv("STEP23_LLM_PROVIDER"))
	apiKey = strings.TrimSpace(os.Getenv("STEP23_LLM_API_KEY"))
	if apiKey == "" {
		switch strings.ToLower(provider) {
		case "gemini", "google", "aistudio":
			apiKey = strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
		case "openai":
			apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
		case "anthropic", "claude":
			apiKey = strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
		case "":
			switch {
			case strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "":
				provider = "gemini"
				apiKey = strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
			case strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "":
				provider = "openai"
				apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
			case strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "":
				provider = "anthropic"
				apiKey = strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
			}
		}
	}
	return provider, apiKey
}

func autoSecretsEnabled(edition, storage string) bool {
	if raw := strings.ToLower(strings.TrimSpace(os.Getenv("STEP23_AUTO_SECRETS"))); raw != "" {
		return raw == "1" || raw == "true" || raw == "yes"
	}
	return (edition == "oss" || edition == "enterprise") && strings.EqualFold(strings.TrimSpace(storage), "local")
}

type persistedSecrets struct {
	MediaKey      string `json:"media_key"`
	SessionSecret string `json:"session_secret"`
}

func ensureLocalSecrets(cfg *api.Config) error {
	if cfg.MediaKey != "" && cfg.SessionSecret != "" {
		return nil
	}
	dir := strings.TrimSpace(cfg.LocalDir)
	if dir == "" {
		dir = "data"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, ".secrets.json")
	var sec persistedSecrets
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &sec)
	}
	changed := false
	if len(sec.MediaKey) < 32 {
		k, err := randomHexBytes(32)
		if err != nil {
			return err
		}
		sec.MediaKey = k
		changed = true
	}
	if len(sec.SessionSecret) < 32 {
		k, err := randomHexBytes(32)
		if err != nil {
			return err
		}
		sec.SessionSecret = k
		changed = true
	}
	if changed {
		raw, err := json.MarshalIndent(sec, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			return err
		}
	}
	if cfg.MediaKey == "" {
		cfg.MediaKey = sec.MediaKey
	}
	if cfg.SessionSecret == "" {
		cfg.SessionSecret = sec.SessionSecret
	}
	return nil
}

func randomHexBytes(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
