package main

import (
	"fmt"
	"os"

	"github.com/23Step/23step/cli/pkg/selfupdate"
	"github.com/23Step/23step/server/internal/tenant"
)

// migrate applies the schema as the migrator role and grants the runtime role.
// It is the only process that should hold STEP23_MIGRATE_URL.
func main() {
	if len(os.Args) >= 2 && (os.Args[1] == "version" || os.Args[1] == "-v" || os.Args[1] == "--version") {
		os.Exit(selfupdate.RunVersionCLI("23step-migrate", os.Args[2:]))
	}
	dsn := os.Getenv("STEP23_MIGRATE_URL")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "23step-migrate: STEP23_MIGRATE_URL is required")
		os.Exit(1)
	}
	role := os.Getenv("STEP23_DB_RUNTIME_ROLE")
	if role == "" {
		role = "step23_runtime"
	}
	if err := tenant.Migrate(dsn, role); err != nil {
		fmt.Fprintf(os.Stderr, "23step-migrate: %s\n", err)
		os.Exit(1)
	}
	fmt.Println("schema version", tenant.SchemaVersion)
}
