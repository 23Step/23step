package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/23Step/23step/server/internal/api"
	"github.com/23Step/23step/cli/pkg/selfupdate"
)

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "update":
			os.Exit(selfupdate.RunUpdateCLI("23step-mcp", os.Args[2:]))
		case "version", "-v", "--version":
			os.Exit(selfupdate.RunVersionCLI("23step-mcp", os.Args[2:]))
		case selfupdate.InternalAutoUpdateSubcommand:
			os.Exit(selfupdate.RunInternalAutoUpdate("23step-mcp", os.Args[2:]))
		case "-h", "--help", "help":
			fmt.Fprintf(os.Stderr, "Usage:\n  23step-mcp\n  23step-mcp update [--api URL] [--check] [--json]\n  23step-mcp version [--json]\n")
			os.Exit(0)
		}
	}
	log.SetFlags(0)
	addr := ":" + env("PORT", "8080")
	srv, err := api.New(api.Config{
		Token:           os.Getenv("STEP23_TOKEN"),
		Storage:         env("STEP23_STORAGE", "gcs"),
		LocalDir:        env("STEP23_LOCAL_DIR", "data"),
		DistDir:         os.Getenv("STEP23_DIST_DIR"),
		Bucket:          os.Getenv("STEP23_BUCKET"),
		DistBucket:      os.Getenv("STEP23_DIST_BUCKET"),
		SAEmail:         os.Getenv("STEP23_SA_EMAIL"),
		PublicBase:      os.Getenv("STEP23_PUBLIC_URL"),
		OwnerEmail:      seedEmail(),
		GoogleClient:    os.Getenv("STEP23_GOOGLE_CLIENT_ID"),
		MicrosoftClient: os.Getenv("STEP23_MICROSOFT_CLIENT_ID"),
		MicrosoftSecret: os.Getenv("STEP23_MICROSOFT_CLIENT_SECRET"),
		MicrosoftTenant: os.Getenv("STEP23_MICROSOFT_TENANT"),
		GitHubClient:    os.Getenv("STEP23_GITHUB_CLIENT_ID"),
		GitHubSecret:    os.Getenv("STEP23_GITHUB_CLIENT_SECRET"),
		Team:            os.Getenv("STEP23_TEAM"),
		SessionSecret:   os.Getenv("STEP23_SESSION_SECRET"),
		MediaKey:        os.Getenv("STEP23_MEDIA_KEY"),
		MigrateURL:      os.Getenv("STEP23_MIGRATE_URL"),
		RuntimeRole:     env("STEP23_DB_RUNTIME_ROLE", "step23_runtime"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		AppURL:          os.Getenv("STEP23_APP_URL"),
		AllowedHosts:    os.Getenv("STEP23_ALLOWED_HOSTS"),
		StripeSecret:        os.Getenv("STRIPE_SECRET_KEY"),
		StripeWebhook:       os.Getenv("STRIPE_WEBHOOK_SECRET"),
		StripePrice:         os.Getenv("STRIPE_PRICE_PRO"),
		VertexProject:       env("STEP23_VERTEX_PROJECT", os.Getenv("GOOGLE_CLOUD_PROJECT")),
		VertexLocation:      env("STEP23_VERTEX_LOCATION", "global"),
		VertexEmbedLocation: os.Getenv("STEP23_VERTEX_EMBED_LOCATION"),
		VertexEmbedModel:    os.Getenv("STEP23_VERTEX_EMBED_MODEL"),
		VertexModel:         os.Getenv("STEP23_VERTEX_MODEL"),
		VertexEndpoint:      os.Getenv("STEP23_VERTEX_ENDPOINT"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "23step-mcp: %s\n", err)
		os.Exit(1)
	}
	defer srv.Close()
	updCtx, updCancel := context.WithCancel(context.Background())
	defer updCancel()
	go selfupdate.RunBackgroundLoop(updCtx, "23step-mcp", os.Getenv("STEP23_API"), 30*time.Minute)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.MCPHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf(`{"msg":"listening","addr":%q,"service":"mcp"}`, addr)
		errCh <- httpSrv.ListenAndServe()
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case <-sig:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}

func seedEmail() string {
	if v := os.Getenv("STEP23_SEED_EMAIL"); v != "" {
		return v
	}
	if v := os.Getenv("STEP23_OWNER_EMAIL"); v != "" {
		return v
	}
	return "konradjanica@23step.com"
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
