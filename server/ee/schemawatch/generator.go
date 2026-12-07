//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package schemawatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/23Step/23step/server/internal/marketplace"
)

const (
	DefaultVertexModel   = "gemini-4-hydrogen"
	DefaultThinkingLevel = "MEDIUM"
)

var (
	// HTTP route declarations across Go net/http, Chi/Gin/Echo, Express/Fastify, FastAPI/Flask.
	goMuxRouteRe     = regexp.MustCompile(`(?:HandleFunc|Handle)\s*\(\s*["']((?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+[^"']+|/[^"']+)["']`)
	routerMethodRe   = regexp.MustCompile(`\.\s*(GET|POST|PUT|PATCH|DELETE| Get|Post|Put|Patch|Delete|get|post|put|patch|delete)\s*\(\s*["'](/[^"']*)["']`)
	pyDecoratorRe    = regexp.MustCompile(`@(?:app|router|bp)\.(get|post|put|patch|delete)\s*\(\s*["'](/[^"']*)["']`)
	nextExportHTTPRe = regexp.MustCompile(`export\s+(?:async\s+)?function\s+(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s*\(`)
	openAPIPathRe    = regexp.MustCompile(`(?m)^\s{2,4}["']?(/[a-zA-Z0-9_./{}-]+)["']?\s*:\s*$`)

	// Wire struct tags, Protobuf fields, GraphQL fields, TypeScript exported types.
	goJSONTagRe   = regexp.MustCompile("`[^`]*json:\"([a-zA-Z0-9_.-]+)(?:,([^\"]*))?\"[^`]*`")
	protoFieldRe  = regexp.MustCompile(`(?m)^\s*(?:optional\s+|repeated\s+|required\s+)?([a-zA-Z0-9_.]+)\s+([a-zA-Z0-9_]+)\s*=\s*([0-9]+)\s*;`)
	protoReservRe = regexp.MustCompile(`(?m)^\s*reserved\s+([^;]+);`)
	gqlFieldRe    = regexp.MustCompile(`(?m)^\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:\([^)]*\))?\s*:\s*([\[!a-zA-Z0-9_\]]+)`)
	tsPropRe      = regexp.MustCompile(`(?m)^\s+(?:readonly\s+)?([a-zA-Z_][a-zA-Z0-9_]*)(\??)\s*:\s*([^;,\n]+)`)

	// SQL & database migration statements.
	sqlCreateTableRe = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `]?([a-zA-Z0-9_.]+)["` + "`" + `]?`)
	sqlDropTableRe   = regexp.MustCompile(`(?i)\bDROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?["` + "`" + `]?([a-zA-Z0-9_.]+)["` + "`" + `]?`)
	sqlAlterTableRe  = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?["` + "`" + `]?([a-zA-Z0-9_.]+)["` + "`" + `]?`)
	sqlDropColRe     = regexp.MustCompile(`(?i)\bDROP\s+COLUMN\s+(?:IF\s+EXISTS\s+)?["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?`)
	sqlAlterColRe    = regexp.MustCompile(`(?i)\b(?:ALTER|MODIFY|RENAME)\s+COLUMN\s+["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?`)
	sqlAddColRe      = regexp.MustCompile(`(?i)\bADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?\s+([^,;\n]+)`)
	sqlCreateIdxRe   = regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?`)

	// Environment variables & CLI flags.
	envReadRe    = regexp.MustCompile(`(?:os\.(?:Getenv|LookupEnv)|env)\s*\(\s*["']([A-Z][A-Z0-9_]{2,})["']|process\.env\.([A-Z][A-Z0-9_]{2,})`)
	envAssignRe  = regexp.MustCompile(`\b([A-Z][A-Z0-9_]{2,})=`)
	goFlagDeclRe = regexp.MustCompile(`flag\.(?:String|Bool|Int|Int64|Duration|Float64)(?:Var)?\s*\([^"]*"([a-zA-Z0-9][a-zA-Z0-9_-]*)"`)
	cliSwitchRe  = regexp.MustCompile(`(?:os\.Args\[[^\]]+\]\s*==\s*|case\s+)["'](--[a-zA-Z0-9][a-zA-Z0-9_-]*)["']`)
)

// VertexConfig configures Vertex AI Gemini enrichment for the SchemaWatch plugin.
type VertexConfig struct {
	ProjectID     string
	Location      string
	Model         string
	ThinkingLevel string
	Endpoint      string
	APIKey        string
	HTTPClient    *http.Client
}

// Generator analyzes completed 23step SessionSnapshotV1 payloads to detect breaking API
// endpoints, wire payload changes, database migrations, missing rollback/RLS coverage,
// and environment variable or CLI flag drift before code ships.
type Generator struct {
	cfg VertexConfig
}

func normalizeVertexThinkingLevel(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "":
		return DefaultThinkingLevel
	case "NONE", "OFF", "DISABLED":
		return ""
	default:
		return strings.ToUpper(strings.TrimSpace(raw))
	}
}

func NewGenerator(cfg VertexConfig) *Generator {
	if strings.TrimSpace(cfg.Location) == "" {
		cfg.Location = "us-central1"
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = DefaultVertexModel
	}
	cfg.ThinkingLevel = normalizeVertexThinkingLevel(cfg.ThinkingLevel)
	return &Generator{cfg: cfg}
}

// SessionTouchesContractPaths reports whether a completed session edited or executed checks
// against HTTP routes, OpenAPI/GraphQL/Protobuf schemas, JSON wire structs, database migrations,
// environment variables, or CLI flags (used by SchemaWatch's Smart Auto trigger mode).
func SessionTouchesContractPaths(snap marketplace.SessionSnapshotV1) bool {
	for _, run := range snap.Runs {
		for _, tr := range run.Traces {
			tool := strings.ToLower(strings.TrimSpace(tr.ToolName))
			isEdit := strings.Contains(tool, "edit") || strings.Contains(tool, "write") ||
				strings.Contains(tool, "patch") || strings.Contains(tool, "replace") ||
				strings.Contains(tool, "create")
			if isEdit && strings.TrimSpace(tr.Args) != "" {
				file, oldS, newS := parseEditTraceArgs(tr.Args, nonEmpty(run.Workspace, snap.Workspace))
				if isContractFilePath(file) || containsContractPatterns(oldS+"\n"+newS) {
					return true
				}
			}
		}
		for _, cmd := range run.Commands {
			low := strings.ToLower(cmd.Command)
			if strings.Contains(low, "migrate") ||
				strings.Contains(low, "protoc") ||
				strings.Contains(low, "buf ") ||
				strings.Contains(low, "prisma") ||
				strings.Contains(low, "openapi") ||
				strings.Contains(low, "graphql") ||
				strings.Contains(low, "alembic") ||
				strings.Contains(low, "drizzle") {
				return true
			}
		}
	}
	return false
}

func isTestFilePath(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, "_test.go") ||
		strings.Contains(low, ".test.") ||
		strings.Contains(low, ".spec.") ||
		strings.Contains(low, "/test/") ||
		strings.Contains(low, "/tests/") ||
		strings.Contains(low, "__tests__")
}

func isDeployOrDocFile(p string) bool {
	low := strings.ToLower(p)
	base := path.Base(low)
	return strings.Contains(low, "deploy/") ||
		strings.Contains(low, ".github/workflows") ||
		strings.HasPrefix(base, ".env") ||
		base == "dockerfile" ||
		strings.HasSuffix(low, ".md") ||
		strings.Contains(low, "docs/") ||
		strings.Contains(low, "helm/") ||
		strings.Contains(low, "terraform/") ||
		strings.HasSuffix(low, "cloudbuild.yaml")
}

func isMigrationOrSchemaFile(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, ".sql") ||
		strings.Contains(low, "migration") ||
		strings.Contains(low, "migrate") ||
		strings.HasSuffix(low, "schema.go") ||
		strings.HasSuffix(low, "schema.prisma") ||
		strings.Contains(low, "drizzle") ||
		strings.Contains(low, "alembic")
}

func isSchemaSpecFile(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, ".proto") ||
		strings.HasSuffix(low, ".graphql") ||
		strings.HasSuffix(low, ".gql") ||
		strings.Contains(low, "openapi") ||
		strings.Contains(low, "swagger") ||
		strings.Contains(low, "/contract/") ||
		strings.HasSuffix(low, "types.ts") ||
		strings.HasSuffix(low, ".d.ts")
}

func isContractFilePath(p string) bool {
	if p == "" || isTestFilePath(p) {
		return false
	}
	if isMigrationOrSchemaFile(p) || isSchemaSpecFile(p) {
		return true
	}
	low := strings.ToLower(p)
	return strings.Contains(low, "/api/") ||
		strings.Contains(low, "route") ||
		strings.Contains(low, "handler") ||
		strings.Contains(low, "server.") ||
		strings.Contains(low, "controller") ||
		strings.Contains(low, "/cmd/") ||
		strings.Contains(low, "/cli/") ||
		strings.Contains(low, "deploy/") ||
		strings.HasPrefix(path.Base(low), ".env")
}

func containsContractPatterns(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	return goMuxRouteRe.MatchString(text) ||
		routerMethodRe.MatchString(text) ||
		pyDecoratorRe.MatchString(text) ||
		goJSONTagRe.MatchString(text) ||
		protoFieldRe.MatchString(text) ||
		sqlCreateTableRe.MatchString(text) ||
		sqlAlterTableRe.MatchString(text) ||
		sqlDropTableRe.MatchString(text) ||
		envReadRe.MatchString(text) ||
		goFlagDeclRe.MatchString(text)
}

func normRepoPath(rawPath, workspace string) string {
	p := strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(p, ws+"/") {
		p = strings.TrimPrefix(p, ws+"/")
	}
	for _, marker := range []string{"/web-app/", "/web/", "/cli/", "/desktop/", "/src/", "/internal/", "/cmd/", "/api/", "/migrations/", "/proto/"} {
		if idx := strings.Index(p, marker); idx > 0 {
			cand := p[idx+1:]
			if strings.Count(cand, "/") >= 1 {
				return cand
			}
		}
	}
	return strings.TrimPrefix(p, "./")
}

func parseEditTraceArgs(rawArgs, workspace string) (cleanFile, oldText, newText string) {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return "", "", ""
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
		return "", "", ""
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	rawFile := pick("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if rawFile != "" {
		cleanFile = normRepoPath(rawFile, workspace)
	}
	oldText = pick("Target", "old_string", "old_str", "search", "oldText")
	newText = pick("Replacement", "new_string", "new_str", "Content", "content", "contents", "newText", "patch")

	// Support MultiEdit / edits array when present.
	if editsArr, ok := args["edits"].([]any); ok && len(editsArr) > 0 {
		var ob, nb strings.Builder
		for _, item := range editsArr {
			if em, ok := item.(map[string]any); ok {
				for _, okKey := range []string{"old_string", "Target", "oldText"} {
					if s, ok := em[okKey].(string); ok && s != "" {
						ob.WriteString(s + "\n")
						break
					}
				}
				for _, nkKey := range []string{"new_string", "Replacement", "newText"} {
					if s, ok := em[nkKey].(string); ok && s != "" {
						nb.WriteString(s + "\n")
						break
					}
				}
			}
		}
		if oldText == "" {
			oldText = ob.String()
		}
		if newText == "" {
			newText = nb.String()
		}
	}
	return cleanFile, oldText, newText
}

type fileEditAggregate struct {
	file     string
	action   string
	oldParts []string
	newParts []string
	added    int
	removed  int
	runLabel string
	stepHref string
	order    int
}

type extractedSignals struct {
	edits             []*fileEditAggregate
	commands          []VerificationCmdRow
	deployEnvMentions map[string][]string // VAR -> files where mentioned in deploy/.env/docs
	clientFilesEdited []string
	docsFilesEdited   []string
	testFilesEdited   []string
	passedTestRuns    int
	failedCommands    int
}

func collectSessionSignals(snap marketplace.SessionSnapshotV1) extractedSignals {
	out := extractedSignals{
		deployEnvMentions: map[string][]string{},
	}
	byFile := map[string]*fileEditAggregate{}
	seq := 0

	addMention := func(key, file string) {
		for _, ex := range out.deployEnvMentions[key] {
			if ex == file {
				return
			}
		}
		out.deployEnvMentions[key] = append(out.deployEnvMentions[key], file)
	}

	for ri, run := range snap.Runs {
		stepHref := "/app/runs/" + run.RunID
		if run.ShareID != "" {
			stepHref = "/s/" + run.ShareID
		}
		runLabel := strings.TrimSpace(run.Name)
		if runLabel == "" {
			runLabel = fmt.Sprintf("Run #%d", ri+1)
		}
		ws := nonEmpty(run.Workspace, snap.Workspace)

		for _, tr := range run.Traces {
			tool := strings.ToLower(strings.TrimSpace(tr.ToolName))
			isEdit := strings.Contains(tool, "edit") || strings.Contains(tool, "write") ||
				strings.Contains(tool, "patch") || strings.Contains(tool, "replace") ||
				strings.Contains(tool, "create")
			if !isEdit || strings.TrimSpace(tr.Args) == "" {
				continue
			}
			file, oldS, newS := parseEditTraceArgs(tr.Args, ws)
			if file == "" {
				continue
			}
			addLines := countNonEmptyLines(newS)
			remLines := countNonEmptyLines(oldS)
			act := "modified"
			if (strings.Contains(tool, "write") || strings.Contains(tool, "create")) && strings.TrimSpace(oldS) == "" {
				act = "added"
			}
			agg, exists := byFile[file]
			if !exists {
				seq++
				agg = &fileEditAggregate{
					file:     file,
					action:   act,
					runLabel: runLabel,
					stepHref: stepHref,
					order:    seq,
				}
				byFile[file] = agg
			}
			if oldS != "" {
				agg.oldParts = append(agg.oldParts, oldS)
			}
			if newS != "" {
				agg.newParts = append(agg.newParts, newS)
			}
			agg.added += addLines
			agg.removed += remLines

			if isDeployOrDocFile(file) || strings.HasSuffix(strings.ToLower(file), "main.go") {
				combined := oldS + "\n" + newS
				for _, m := range envAssignRe.FindAllStringSubmatch(combined, -1) {
					if len(m) > 1 {
						addMention(m[1], file)
					}
				}
				for _, m := range envReadRe.FindAllStringSubmatch(combined, -1) {
					v := nonEmpty(m[1], m[2])
					if v != "" {
						addMention(v, file)
					}
				}
				// Also catch backticked or plain uppercase env tokens in docs/deploy scripts.
				for _, tok := range regexp.MustCompile(`\b[A-Z][A-Z0-9_]{3,}\b`).FindAllString(combined, -1) {
					if strings.Contains(tok, "_") {
						addMention(tok, file)
					}
				}
			}
		}

		for _, cmd := range run.Commands {
			cStr := strings.TrimSpace(cmd.Command)
			if cStr == "" {
				continue
			}
			ec := 0
			hasEC := cmd.ExitCode != nil
			if hasEC {
				ec = *cmd.ExitCode
			}
			passed := !hasEC || ec == 0
			exitLbl := "exit 0"
			if hasEC && ec != 0 {
				exitLbl = fmt.Sprintf("exit %d", ec)
				out.failedCommands++
			}
			low := strings.ToLower(cStr)
			cat := "shell"
			assess := "Recorded workspace command."
			switch {
			case strings.Contains(low, "migrate") || strings.Contains(low, "prisma") || strings.Contains(low, "alembic") || strings.Contains(low, "drizzle"):
				cat = "migration"
				if passed {
					assess = "Database migration / schema validation command succeeded."
					out.passedTestRuns++
				} else {
					assess = "Database migration command exited non-zero."
				}
			case strings.Contains(low, "go test") || strings.Contains(low, "npm test") || strings.Contains(low, "pnpm test") || strings.Contains(low, "pytest") || strings.Contains(low, "vitest") || strings.Contains(low, "jest") || strings.Contains(low, "buf breaking") || strings.Contains(low, "protoc"):
				cat = "schema-test"
				if passed {
					assess = "Automated test / contract verification suite passed."
					out.passedTestRuns++
				} else {
					assess = "Test or contract check failed — verify latest run passed before merge."
				}
			case strings.Contains(low, "build") || strings.Contains(low, "tsc") || strings.Contains(low, "go vet"):
				cat = "build"
				if passed {
					assess = "Type-check / build verification succeeded."
				} else {
					assess = "Type-check or build failed."
				}
			}
			out.commands = append(out.commands, VerificationCmdRow{
				RunLabel:   runLabel,
				Command:    truncateRunes(cStr, 140),
				Category:   cat,
				ExitLabel:  exitLbl,
				Passed:     passed,
				Assessment: assess,
				StepHref:   stepHref,
			})
		}
	}

	out.edits = make([]*fileEditAggregate, 0, len(byFile))
	for _, agg := range byFile {
		out.edits = append(out.edits, agg)
		low := strings.ToLower(agg.file)
		if isTestFilePath(agg.file) {
			out.testFilesEdited = append(out.testFilesEdited, agg.file)
		} else if strings.HasSuffix(low, ".md") || strings.Contains(low, "docs/") {
			out.docsFilesEdited = append(out.docsFilesEdited, agg.file)
		} else if strings.Contains(low, "client") || strings.Contains(low, "sdk") || strings.Contains(low, "frontend") || strings.HasPrefix(low, "web/") || strings.HasPrefix(low, "desktop/") {
			out.clientFilesEdited = append(out.clientFilesEdited, agg.file)
		}
	}
	sort.Slice(out.edits, func(i, j int) bool {
		return out.edits[i].order < out.edits[j].order
	})
	return out
}

func extractRoutes(text, filePath string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(method, route string) {
		route = strings.TrimSpace(route)
		method = strings.ToUpper(strings.TrimSpace(method))
		if route == "" {
			return
		}
		var norm string
		if method != "" {
			norm = method + " " + route
		} else {
			norm = route
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}

	for _, m := range goMuxRouteRe.FindAllStringSubmatch(text, -1) {
		raw := strings.TrimSpace(m[1])
		if parts := strings.Fields(raw); len(parts) == 2 {
			add(parts[0], parts[1])
		} else {
			add("ANY", raw)
		}
	}
	for _, m := range routerMethodRe.FindAllStringSubmatch(text, -1) {
		add(m[1], m[2])
	}
	for _, m := range pyDecoratorRe.FindAllStringSubmatch(text, -1) {
		add(m[1], m[2])
	}
	lowFile := strings.ToLower(filePath)
	if strings.Contains(lowFile, "/api/") && (strings.HasSuffix(lowFile, "/route.ts") || strings.HasSuffix(lowFile, "/route.js")) {
		routePath := "/" + strings.TrimSuffix(strings.TrimSuffix(filePath, "/route.ts"), "/route.js")
		if idx := strings.Index(routePath, "/api/"); idx >= 0 {
			routePath = routePath[idx:]
		}
		for _, m := range nextExportHTTPRe.FindAllStringSubmatch(text, -1) {
			add(m[1], routePath)
		}
	}
	if strings.Contains(lowFile, "openapi") || strings.Contains(lowFile, "swagger") {
		for _, m := range openAPIPathRe.FindAllStringSubmatch(text, -1) {
			add("SPEC", m[1])
		}
	}
	return out
}

func extractJSONFields(text string) map[string]bool {
	out := map[string]bool{} // field -> omitempty
	for _, m := range goJSONTagRe.FindAllStringSubmatch(text, -1) {
		name := strings.TrimSpace(m[1])
		if name == "" || name == "-" {
			continue
		}
		opts := m[2]
		out[name] = strings.Contains(opts, "omitempty")
	}
	return out
}

type protoField struct {
	typ string
	num string
}

func extractProtoFields(text string) (map[string]protoField, string) {
	out := map[string]protoField{}
	for _, m := range protoFieldRe.FindAllStringSubmatch(text, -1) {
		out[m[2]] = protoField{typ: m[1], num: m[3]}
	}
	var res strings.Builder
	for _, m := range protoReservRe.FindAllStringSubmatch(text, -1) {
		res.WriteString(m[1] + " ")
	}
	return out, res.String()
}

func synthesizeBaseline(snap marketplace.SessionSnapshotV1, sig extractedSignals) StructuredSchemaWatch {
	var surfaces []ContractSurfaceItem
	var migrations []MigrationAuditItem
	var driftItems []ConfigDriftItem
	var findings []ContractFinding
	var codeChanges []ContractDiffItem

	apiDeductions := 0
	migDeductions := 0
	cfgDeductions := 0
	verDeductions := 0

	breakingCount := 0
	reviewCount := 0
	additiveCount := 0
	httpRoutesTouched := 0
	schemaSymbolsTouched := 0
	destructiveMigs := 0
	rollbackReady := 0
	rlsCovered := 0

	hasDownMigrationFile := false
	for _, ed := range sig.edits {
		low := strings.ToLower(ed.file)
		newCombined := strings.Join(ed.newParts, "\n")
		if strings.Contains(low, ".down.sql") || strings.Contains(low, "_down.sql") ||
			strings.Contains(strings.ToLower(newCombined), "-- +goose down") ||
			strings.Contains(strings.ToLower(newCombined), "exports.down") ||
			strings.Contains(strings.ToLower(newCombined), "def downgrade(") {
			hasDownMigrationFile = true
		}
	}

	findingSeq := 0
	nextFindingID := func() string {
		findingSeq++
		return fmt.Sprintf("SW-%02d", findingSeq)
	}

	envAddedByCode := map[string]*fileEditAggregate{}
	envRemovedByCode := map[string]*fileEditAggregate{}

	for _, ed := range sig.edits {
		oldText := strings.Join(ed.oldParts, "\n")
		newText := strings.Join(ed.newParts, "\n")
		stepRef := StepRef{Label: ed.runLabel, Href: ed.stepHref}
		isTest := isTestFilePath(ed.file)
		fileHasBreaking := false
		fileHasMigration := isMigrationOrSchemaFile(ed.file) && !isTest

		if !isTest {
			// 1. HTTP Route Contract Analysis
			oldRoutes := extractRoutes(oldText, ed.file)
			newRoutes := extractRoutes(newText, ed.file)
			oldRouteSet := sliceToSet(oldRoutes)
			newRouteSet := sliceToSet(newRoutes)

			for _, r := range oldRoutes {
				if !newRouteSet[r] {
					httpRoutesTouched++
					breakingCount++
					fileHasBreaking = true
					apiDeductions += 14
					surfaces = append(surfaces, ContractSurfaceItem{
						Surface:       r,
						Kind:          "HTTP Route",
						Change:        "removed",
						Compatibility: "breaking",
						File:          ed.file,
						Detail:        "Route handler registration was removed or renamed without a backward-compatible alias.",
						StepRef:       stepRef,
					})
					findings = append(findings, ContractFinding{
						ID:             nextFindingID(),
						Severity:       "critical",
						Category:       "HTTP Route",
						Surface:        r,
						Title:          fmt.Sprintf("Removed or renamed HTTP route `%s`", r),
						Evidence:       fmt.Sprintf("`%s` removed route registration `%s` in `%s`.", path.Base(ed.file), r, ed.runLabel),
						ConsumerImpact: "Existing web, CLI, webhook, or external API callers hitting this path will receive HTTP 404/405.",
						SafeRollout:    "Keep a deprecated alias or redirect forwarding `" + r + "` to the new endpoint for at least one release window.",
						StepRefs:       []StepRef{stepRef},
					})
				}
			}
			for _, r := range newRoutes {
				if !oldRouteSet[r] {
					httpRoutesTouched++
					additiveCount++
					surfaces = append(surfaces, ContractSurfaceItem{
						Surface:       r,
						Kind:          "HTTP Route",
						Change:        "added",
						Compatibility: "compatible",
						File:          ed.file,
						Detail:        "Additive HTTP endpoint registered cleanly without breaking existing route paths.",
						StepRef:       stepRef,
					})
				}
			}

			// 2. JSON Struct Wire Tag Analysis
			oldJSON := extractJSONFields(oldText)
			newJSON := extractJSONFields(newText)
			var removedJSON []string
			var addedJSON []string
			for f := range oldJSON {
				if _, ok := newJSON[f]; !ok {
					removedJSON = append(removedJSON, f)
				}
			}
			for f := range newJSON {
				if _, ok := oldJSON[f]; !ok {
					addedJSON = append(addedJSON, f)
				}
			}
			sort.Strings(removedJSON)
			sort.Strings(addedJSON)

			for _, rf := range removedJSON {
				schemaSymbolsTouched++
				breakingCount++
				fileHasBreaking = true
				apiDeductions += 10
				changeKind := "removed"
				detail := fmt.Sprintf("Wire field `json:%q` was removed from `%s`.", rf, path.Base(ed.file))
				if len(addedJSON) == 1 && len(removedJSON) == 1 {
					changeKind = "renamed"
					detail = fmt.Sprintf("Wire field `json:%q` renamed to `json:%q` without dual-field serialization.", rf, addedJSON[0])
				}
				surfaces = append(surfaces, ContractSurfaceItem{
					Surface:       `json:"` + rf + `"`,
					Kind:          "JSON Field",
					Change:        changeKind,
					Compatibility: "breaking",
					File:          ed.file,
					Detail:        detail,
					StepRef:       stepRef,
				})
				findings = append(findings, ContractFinding{
					ID:             nextFindingID(),
					Severity:       "high",
					Category:       "JSON Wire Contract",
					Surface:        `json:"` + rf + `"`,
					Title:          fmt.Sprintf("Breaking JSON wire field %s: `%s`", changeKind, rf),
					Evidence:       detail,
					ConsumerImpact: "Downstream SDKs, browser clients, Temporal history payloads, or webhook consumers expecting `" + rf + "` will read zero/undefined values.",
					SafeRollout:    "Use expand-contract rollout: populate both old and new JSON keys during transition before retiring `" + rf + "`.",
					StepRefs:       []StepRef{stepRef},
				})
			}
			for _, af := range addedJSON {
				if len(addedJSON) == 1 && len(removedJSON) == 1 {
					continue // already accounted for as rename above
				}
				schemaSymbolsTouched++
				additiveCount++
				surfaces = append(surfaces, ContractSurfaceItem{
					Surface:       `json:"` + af + `"`,
					Kind:          "JSON Field",
					Change:        "added",
					Compatibility: "compatible",
					File:          ed.file,
					Detail:        fmt.Sprintf("Additive JSON field `json:%q` introduced in `%s`.", af, path.Base(ed.file)),
					StepRef:       stepRef,
				})
			}

			// 3. Protobuf / GraphQL / TypeScript Contract Analysis
			if strings.HasSuffix(strings.ToLower(ed.file), ".proto") {
				oldP, _ := extractProtoFields(oldText)
				newP, reservedStr := extractProtoFields(newText)
				for fname, pf := range oldP {
					np, exists := newP[fname]
					if !exists {
						schemaSymbolsTouched++
						if !strings.Contains(reservedStr, pf.num) && !strings.Contains(reservedStr, fname) {
							breakingCount++
							fileHasBreaking = true
							apiDeductions += 12
							surfaces = append(surfaces, ContractSurfaceItem{
								Surface:       fmt.Sprintf("proto:%s (=%s)", fname, pf.num),
								Kind:          "Protobuf",
								Change:        "removed",
								Compatibility: "breaking",
								File:          ed.file,
								Detail:        fmt.Sprintf("Protobuf field `%s = %s` removed without `reserved %s;`.", fname, pf.num, pf.num),
								StepRef:       stepRef,
							})
							findings = append(findings, ContractFinding{
								ID:             nextFindingID(),
								Severity:       "high",
								Category:       "Schema Spec",
								Surface:        fmt.Sprintf("%s = %s", fname, pf.num),
								Title:          fmt.Sprintf("Protobuf field `%s` removed without `reserved` tag guard", fname),
								Evidence:       fmt.Sprintf("`%s` deleted field `%s = %s` without reserving tag `%s` or field name.", ed.file, fname, pf.num, pf.num),
								ConsumerImpact: "Reusing wire tag `" + pf.num + "` in future revisions corrupts binary/JSON deserialization across rolling services.",
								SafeRollout:    fmt.Sprintf("Add `reserved %s; reserved %q;` to the message definition in `%s`.", pf.num, fname, ed.file),
								StepRefs:       []StepRef{stepRef},
							})
						} else {
							reviewCount++
							surfaces = append(surfaces, ContractSurfaceItem{
								Surface:       fmt.Sprintf("proto:%s (=%s)", fname, pf.num),
								Kind:          "Protobuf",
								Change:        "removed",
								Compatibility: "review",
								File:          ed.file,
								Detail:        "Protobuf field retired with `reserved` tag protection.",
								StepRef:       stepRef,
							})
						}
					} else if np.num != pf.num || np.typ != pf.typ {
						schemaSymbolsTouched++
						breakingCount++
						fileHasBreaking = true
						apiDeductions += 14
						surfaces = append(surfaces, ContractSurfaceItem{
							Surface:       fmt.Sprintf("proto:%s", fname),
							Kind:          "Protobuf",
							Change:        "modified",
							Compatibility: "breaking",
							File:          ed.file,
							Detail:        fmt.Sprintf("Wire type/tag changed from `%s = %s` to `%s = %s`.", pf.typ, pf.num, np.typ, np.num),
							StepRef:       stepRef,
						})
						findings = append(findings, ContractFinding{
							ID:             nextFindingID(),
							Severity:       "critical",
							Category:       "Schema Spec",
							Surface:        fmt.Sprintf("proto:%s", fname),
							Title:          fmt.Sprintf("Breaking Protobuf wire type/number mutation on `%s`", fname),
							Evidence:       fmt.Sprintf("`%s` changed `%s` from `%s = %s` to `%s = %s`.", ed.file, fname, pf.typ, pf.num, np.typ, np.num),
							ConsumerImpact: "Wire-level incompatibility for all un-upgraded gRPC/Connect clients and persisted payloads.",
							SafeRollout:    "Introduce a new field number for the new type and keep the original tag intact.",
							StepRefs:       []StepRef{stepRef},
						})
					}
				}
				for fname, np := range newP {
					if _, exists := oldP[fname]; !exists {
						schemaSymbolsTouched++
						additiveCount++
						surfaces = append(surfaces, ContractSurfaceItem{
							Surface:       fmt.Sprintf("proto:%s (=%s)", fname, np.num),
							Kind:          "Protobuf",
							Change:        "added",
							Compatibility: "compatible",
							File:          ed.file,
							Detail:        fmt.Sprintf("Additive Protobuf field `%s %s = %s`.", np.typ, fname, np.num),
							StepRef:       stepRef,
						})
					}
				}
			}

			if strings.HasSuffix(strings.ToLower(ed.file), ".graphql") || strings.HasSuffix(strings.ToLower(ed.file), ".gql") {
				oldG := map[string]string{}
				for _, m := range gqlFieldRe.FindAllStringSubmatch(oldText, -1) {
					oldG[m[1]] = m[2]
				}
				newG := map[string]string{}
				for _, m := range gqlFieldRe.FindAllStringSubmatch(newText, -1) {
					newG[m[1]] = m[2]
				}
				for f, oTyp := range oldG {
					if _, ok := newG[f]; !ok {
						schemaSymbolsTouched++
						breakingCount++
						fileHasBreaking = true
						apiDeductions += 12
						surfaces = append(surfaces, ContractSurfaceItem{
							Surface:       "graphql:" + f,
							Kind:          "GraphQL",
							Change:        "removed",
							Compatibility: "breaking",
							File:          ed.file,
							Detail:        fmt.Sprintf("GraphQL field `%s: %s` removed without `@deprecated`.", f, oTyp),
							StepRef:       stepRef,
						})
						findings = append(findings, ContractFinding{
							ID:             nextFindingID(),
							Severity:       "high",
							Category:       "Schema Spec",
							Surface:        "graphql:" + f,
							Title:          fmt.Sprintf("GraphQL schema field `%s` removed", f),
							Evidence:       fmt.Sprintf("`%s` removed `%s: %s`.", ed.file, f, oTyp),
							ConsumerImpact: "Active GraphQL queries selecting `" + f + "` will fail validation immediately.",
							SafeRollout:    "Mark `" + f + "` with `@deprecated(reason: ...)` until client query telemetry reaches zero.",
							StepRefs:       []StepRef{stepRef},
						})
					}
				}
			}

			if strings.HasSuffix(strings.ToLower(ed.file), ".ts") && (strings.Contains(oldText, "export interface") || strings.Contains(oldText, "export type")) {
				oldTS := map[string]bool{}
				for _, m := range tsPropRe.FindAllStringSubmatch(oldText, -1) {
					oldTS[m[1]] = m[2] == "?"
				}
				newTS := map[string]bool{}
				for _, m := range tsPropRe.FindAllStringSubmatch(newText, -1) {
					newTS[m[1]] = m[2] == "?"
				}
				for prop := range oldTS {
					if _, ok := newTS[prop]; !ok {
						schemaSymbolsTouched++
						breakingCount++
						fileHasBreaking = true
						apiDeductions += 8
						surfaces = append(surfaces, ContractSurfaceItem{
							Surface:       "ts:" + prop,
							Kind:          "TypeScript Type",
							Change:        "removed",
							Compatibility: "breaking",
							File:          ed.file,
							Detail:        fmt.Sprintf("Exported TypeScript contract property `%s` removed in `%s`.", prop, path.Base(ed.file)),
							StepRef:       stepRef,
						})
					}
				}
			}

			// 4. Database Schema & Migration Analysis
			lowNew := strings.ToLower(newText)
			if sqlDropTableRe.MatchString(newText) && !sqlDropTableRe.MatchString(oldText) {
				for _, m := range sqlDropTableRe.FindAllStringSubmatch(newText, -1) {
					tbl := m[1]
					fileHasMigration = true
					fileHasBreaking = true
					breakingCount++
					destructiveMigs++
					migDeductions += 16
					migrations = append(migrations, MigrationAuditItem{
						Target:         tbl,
						File:           ed.file,
						Operation:      "DROP TABLE " + tbl,
						LockRisk:       "high",
						RollbackStatus: "missing-down",
						RLSStatus:      "n/a",
						VerifiedByTest: sig.passedTestRuns > 0,
						Detail:         "Destructive table drop breaks running application replicas during rolling deploys and causes irreversible data loss.",
						RollbackSQL:    fmt.Sprintf("-- Expand-contract: stop reading/writing %s in release N, snapshot backup, then DROP TABLE IF EXISTS %s in release N+1.", tbl, tbl),
						StepRef:        stepRef,
					})
					surfaces = append(surfaces, ContractSurfaceItem{
						Surface:       "table:" + tbl,
						Kind:          "SQL DDL",
						Change:        "removed",
						Compatibility: "breaking",
						File:          ed.file,
						Detail:        "Destructive `DROP TABLE " + tbl + "` migration.",
						StepRef:       stepRef,
					})
					findings = append(findings, ContractFinding{
						ID:             nextFindingID(),
						Severity:       "critical",
						Category:       "Database Migration",
						Surface:        "DROP TABLE " + tbl,
						Title:          fmt.Sprintf("Destructive `DROP TABLE %s` detected in migration", tbl),
						Evidence:       fmt.Sprintf("`%s` executes `DROP TABLE %s`.", ed.file, tbl),
						ConsumerImpact: "In-flight pods on the previous revision will error immediately while traffic shifts, and table rows cannot be recovered on rollback.",
						SafeRollout:    "Decouple code removal (deploy N) from `DROP TABLE` (deploy N+1) after verifying zero queries and taking a snapshot.",
						StepRefs:       []StepRef{stepRef},
					})
				}
			}

			if sqlAlterTableRe.MatchString(newText) {
				for _, m := range sqlAlterTableRe.FindAllStringSubmatch(newText, -1) {
					tbl := m[1]
					if strings.EqualFold(tbl, "ENABLE") || strings.EqualFold(tbl, "FORCE") {
						continue
					}
					// Skip pure RLS policy statements on newly created tables (handled under CREATE TABLE).
					if strings.Contains(lowNew, "alter table "+strings.ToLower(tbl)+" enable row level security") &&
						!sqlDropColRe.MatchString(newText) && !sqlAlterColRe.MatchString(newText) && !sqlAddColRe.MatchString(newText) {
						continue
					}
					fileHasMigration = true
					hasDropCol := sqlDropColRe.MatchString(newText) && !sqlDropColRe.MatchString(oldText)
					hasAlterCol := sqlAlterColRe.MatchString(newText) && !sqlAlterColRe.MatchString(oldText)
					addCols := sqlAddColRe.FindAllStringSubmatch(newText, -1)
					nonNullNoDefault := ""
					for _, ac := range addCols {
						colDefLow := strings.ToLower(ac[2])
						if strings.Contains(colDefLow, "not null") && !strings.Contains(colDefLow, "default") {
							nonNullNoDefault = ac[1]
						}
					}

					op := "ALTER TABLE " + tbl
					lockRisk := "low"
					rbStatus := "reversible"
					compat := "compatible"
					detail := "Additive backward-compatible schema alteration."
					rbSQL := fmt.Sprintf("-- Rollback: column additions on %s are backward-compatible with prior app revisions.", tbl)

					switch {
					case hasDropCol:
						col := sqlDropColRe.FindStringSubmatch(newText)[1]
						op = fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", tbl, col)
						lockRisk = "high"
						rbStatus = ternaryStr(hasDownMigrationFile, "expand-contract", "missing-down")
						compat = "breaking"
						fileHasBreaking = true
						breakingCount++
						destructiveMigs++
						migDeductions += 15
						detail = fmt.Sprintf("Dropping column `%s.%s` breaks live replicas still selecting `%s` during gradual rollout.", tbl, col, col)
						rbSQL = fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s TEXT;", tbl, col)
						findings = append(findings, ContractFinding{
							ID:             nextFindingID(),
							Severity:       "critical",
							Category:       "Database Migration",
							Surface:        fmt.Sprintf("%s.%s", tbl, col),
							Title:          fmt.Sprintf("Destructive `DROP COLUMN %s` on `%s` without expand-contract guard", col, tbl),
							Evidence:       fmt.Sprintf("`%s` drops column `%s` on table `%s`.", ed.file, col, tbl),
							ConsumerImpact: "Previous Cloud Run / app revisions running concurrently during rollout will fail `SELECT` / `INSERT` queries referencing `" + col + "`.",
							SafeRollout:    "Stop referencing `" + col + "` in application queries first, deploy to 100%, then drop the column in a follow-up migration.",
							StepRefs:       []StepRef{stepRef},
						})
					case hasAlterCol:
						col := sqlAlterColRe.FindStringSubmatch(newText)[1]
						op = fmt.Sprintf("ALTER TABLE %s ALTER/RENAME COLUMN %s", tbl, col)
						lockRisk = "high"
						rbStatus = ternaryStr(hasDownMigrationFile, "expand-contract", "missing-down")
						compat = "breaking"
						fileHasBreaking = true
						breakingCount++
						destructiveMigs++
						migDeductions += 12
						detail = fmt.Sprintf("In-place column type mutation or rename on `%s.%s` acquires `ACCESS EXCLUSIVE` lock and breaks active readers.", tbl, col)
						rbSQL = fmt.Sprintf("-- Add shadow column on %s, dual-write + backfill, cut over readers, then retire %s.", tbl, col)
						findings = append(findings, ContractFinding{
							ID:             nextFindingID(),
							Severity:       "high",
							Category:       "Database Migration",
							Surface:        fmt.Sprintf("%s.%s", tbl, col),
							Title:          fmt.Sprintf("In-place column mutation on `%s.%s` risks table lock & version skew", tbl, col),
							Evidence:       fmt.Sprintf("`%s` alters or renames `%s.%s` in place.", ed.file, tbl, col),
							ConsumerImpact: "Rewrites table under `ACCESS EXCLUSIVE` lock on Postgres and breaks older app instances during rollout.",
							SafeRollout:    "Use an expand-contract dual-column migration instead of mutating or renaming in place.",
							StepRefs:       []StepRef{stepRef},
						})
					case nonNullNoDefault != "":
						op = fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s NOT NULL", tbl, nonNullNoDefault)
						lockRisk = "medium"
						rbStatus = ternaryStr(hasDownMigrationFile, "expand-contract", "missing-down")
						compat = "breaking"
						fileHasBreaking = true
						breakingCount++
						migDeductions += 11
						detail = fmt.Sprintf("Adding `NOT NULL` column `%s.%s` without a `DEFAULT` fails on non-empty tables and breaks older writers.", tbl, nonNullNoDefault)
						rbSQL = fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s TEXT NOT NULL DEFAULT '';", tbl, nonNullNoDefault)
						findings = append(findings, ContractFinding{
							ID:             nextFindingID(),
							Severity:       "high",
							Category:       "Database Migration",
							Surface:        fmt.Sprintf("%s.%s", tbl, nonNullNoDefault),
							Title:          fmt.Sprintf("`ADD COLUMN %s NOT NULL` without `DEFAULT` on `%s`", nonNullNoDefault, tbl),
							Evidence:       fmt.Sprintf("`%s` adds `%s` as `NOT NULL` with no default value.", ed.file, nonNullNoDefault),
							ConsumerImpact: "Migration fails if `" + tbl + "` already holds rows, and prior app revisions omitting `" + nonNullNoDefault + "` on `INSERT` will fail.",
							SafeRollout:    fmt.Sprintf("Add `DEFAULT ''` (or nullable + backfill + `NOT VALID` check constraint) on `%s.%s`.", tbl, nonNullNoDefault),
							StepRefs:       []StepRef{stepRef},
						})
					default:
						additiveCount++
						rollbackReady++
					}

					migrations = append(migrations, MigrationAuditItem{
						Target:         tbl,
						File:           ed.file,
						Operation:      op,
						LockRisk:       lockRisk,
						RollbackStatus: rbStatus,
						RLSStatus:      ternaryStr(strings.Contains(lowNew, "row level security"), "enforced", "n/a"),
						VerifiedByTest: sig.passedTestRuns > 0,
						Detail:         detail,
						RollbackSQL:    rbSQL,
						StepRef:        stepRef,
					})
					surfaces = append(surfaces, ContractSurfaceItem{
						Surface:       "ddl:" + tbl,
						Kind:          "SQL DDL",
						Change:        "modified",
						Compatibility: compat,
						File:          ed.file,
						Detail:        detail,
						StepRef:       stepRef,
					})
					break // one consolidated entry per ALTER block unless distinct CREATEs
				}
			}

			if sqlCreateTableRe.MatchString(newText) {
				seenTbl := map[string]bool{}
				oldCreateSet := map[string]bool{}
				for _, om := range sqlCreateTableRe.FindAllStringSubmatch(oldText, -1) {
					oldCreateSet[strings.ToLower(om[1])] = true
				}
				for _, m := range sqlCreateTableRe.FindAllStringSubmatch(newText, -1) {
					tbl := m[1]
					lowTbl := strings.ToLower(tbl)
					if seenTbl[lowTbl] || oldCreateSet[lowTbl] {
						continue
					}
					seenTbl[lowTbl] = true
					fileHasMigration = true
					hasOrgCol := strings.Contains(lowNew, "org_id")
					hasRLS := strings.Contains(lowNew, "alter table "+lowTbl+" enable row level security") &&
						strings.Contains(lowNew, "alter table "+lowTbl+" force row level security")
					isSQLiteOnly := strings.Contains(ed.file, "schema.go") && !strings.Contains(lowNew, "enable row level security") && strings.Contains(oldText, "CREATE INDEX")

					rlsStat := "n/a"
					compat := "compatible"
					detail := fmt.Sprintf("Additive table `%s` created with `IF NOT EXISTS` — safe for zero-downtime rollout.", tbl)
					if hasOrgCol && !isSQLiteOnly {
						if hasRLS {
							rlsStat = "enforced"
							rlsCovered++
							detail = fmt.Sprintf("Additive tenant table `%s` created with forced Row-Level Security policies.", tbl)
						} else if strings.HasSuffix(strings.ToLower(ed.file), ".sql") || strings.Contains(newText, "postgresV") {
							rlsStat = "missing-rls"
							compat = "review"
							reviewCount++
							migDeductions += 8
							detail = fmt.Sprintf("Tenant table `%s` includes `org_id` without `ENABLE/FORCE ROW LEVEL SECURITY` in Postgres DDL.", tbl)
							findings = append(findings, ContractFinding{
								ID:             nextFindingID(),
								Severity:       "medium",
								Category:       "Database Migration",
								Surface:        "table:" + tbl,
								Title:          fmt.Sprintf("New tenant table `%s` missing forced Row-Level Security policy", tbl),
								Evidence:       fmt.Sprintf("`%s` defines `CREATE TABLE %s` with `org_id` but no `FORCE ROW LEVEL SECURITY` statement.", ed.file, tbl),
								ConsumerImpact: "Queries omitting tenant predicates could leak cross-org rows unless Postgres RLS is enforced.",
								SafeRollout:    fmt.Sprintf("Add `ALTER TABLE %s ENABLE ROW LEVEL SECURITY; ALTER TABLE %s FORCE ROW LEVEL SECURITY;` and tenant policies.", tbl, tbl),
								StepRefs:       []StepRef{stepRef},
							})
						}
					}
					if compat == "compatible" {
						additiveCount++
					}
					rollbackReady++
					migrations = append(migrations, MigrationAuditItem{
						Target:         tbl,
						File:           ed.file,
						Operation:      "CREATE TABLE " + tbl,
						LockRisk:       "low",
						RollbackStatus: "reversible",
						RLSStatus:      rlsStat,
						VerifiedByTest: sig.passedTestRuns > 0,
						Detail:         detail,
						RollbackSQL:    fmt.Sprintf("DROP TABLE IF EXISTS %s;", tbl),
						StepRef:        stepRef,
					})
					surfaces = append(surfaces, ContractSurfaceItem{
						Surface:       "table:" + tbl,
						Kind:          "SQL DDL",
						Change:        "added",
						Compatibility: compat,
						File:          ed.file,
						Detail:        detail,
						StepRef:       stepRef,
					})
				}
			}

			// Check non-concurrent index creation on existing tables (when no CREATE TABLE in hunk).
			if !sqlCreateTableRe.MatchString(newText) && sqlCreateIdxRe.MatchString(newText) && !sqlCreateIdxRe.MatchString(oldText) {
				for _, im := range sqlCreateIdxRe.FindAllStringSubmatch(newText, -1) {
					if strings.TrimSpace(im[1]) == "" && strings.HasSuffix(strings.ToLower(ed.file), ".sql") {
						idxName := im[2]
						reviewCount++
						migDeductions += 4
						findings = append(findings, ContractFinding{
							ID:             nextFindingID(),
							Severity:       "low",
							Category:       "Database Migration",
							Surface:        "index:" + idxName,
							Title:          fmt.Sprintf("Index `%s` created without `CONCURRENTLY` on existing table", idxName),
							Evidence:       fmt.Sprintf("`%s` runs `CREATE INDEX %s` without `CONCURRENTLY`.", ed.file, idxName),
							ConsumerImpact: "Blocks concurrent `INSERT`/`UPDATE`/`DELETE` writes while building the index on large production tables.",
							SafeRollout:    fmt.Sprintf("Consider `CREATE INDEX CONCURRENTLY IF NOT EXISTS %s ...` outside a transaction block for large tables.", idxName),
							StepRefs:       []StepRef{stepRef},
						})
					}
				}
			}

			// 5. Environment Variable & CLI Flag Extraction
			if !isDeployOrDocFile(ed.file) {
				oldEnvs := extractEnvVars(oldText)
				newEnvs := extractEnvVars(newText)
				for ev := range newEnvs {
					if !oldEnvs[ev] {
						if _, seen := envAddedByCode[ev]; !seen {
							envAddedByCode[ev] = ed
						}
					}
				}
				for ev := range oldEnvs {
					if !newEnvs[ev] {
						if _, seen := envRemovedByCode[ev]; !seen {
							envRemovedByCode[ev] = ed
						}
					}
				}

				oldFlags := extractCLIFlags(oldText)
				newFlags := extractCLIFlags(newText)
				for fl := range oldFlags {
					if !newFlags[fl] {
						breakingCount++
						fileHasBreaking = true
						cfgDeductions += 10
						driftItems = append(driftItems, ConfigDriftItem{
							Name:           fl,
							Kind:           "CLI Flag",
							Change:         "removed",
							CodeFile:       ed.file,
							MissingTargets: []string{"CLI backward-compat alias"},
							Status:         "breaking",
							Note:           fmt.Sprintf("CLI flag `%s` was removed from `%s`; existing scripts or service args passing `%s` will fail.", fl, path.Base(ed.file), fl),
							StepRef:        stepRef,
						})
						surfaces = append(surfaces, ContractSurfaceItem{
							Surface:       fl,
							Kind:          "CLI Flag",
							Change:        "removed",
							Compatibility: "breaking",
							File:          ed.file,
							Detail:        "CLI flag removed without deprecated no-op alias.",
							StepRef:       stepRef,
						})
						findings = append(findings, ContractFinding{
							ID:             nextFindingID(),
							Severity:       "high",
							Category:       "Config & CLI Drift",
							Surface:        fl,
							Title:          fmt.Sprintf("Breaking CLI flag removal: `%s`", fl),
							Evidence:       fmt.Sprintf("`%s` removed CLI flag `%s`.", ed.file, fl),
							ConsumerImpact: "CI workflows, systemd/Cloud Run entrypoints, or local scripts passing `" + fl + "` will exit with unknown-flag errors.",
							SafeRollout:    "Retain `" + fl + "` as a deprecated alias for one release cycle before removing.",
							StepRefs:       []StepRef{stepRef},
						})
					}
				}
				for fl := range newFlags {
					if !oldFlags[fl] {
						synced := append([]string(nil), sig.docsFilesEdited...)
						status := "synced"
						var missing []string
						note := fmt.Sprintf("New CLI flag `%s` added and documented.", fl)
						if len(synced) == 0 {
							status = "drift"
							missing = []string{"README / CLI docs"}
							reviewCount++
							cfgDeductions += 4
							note = fmt.Sprintf("New CLI flag `%s` added in `%s` without documentation updates in this session.", fl, path.Base(ed.file))
						} else {
							additiveCount++
						}
						driftItems = append(driftItems, ConfigDriftItem{
							Name:           fl,
							Kind:           "CLI Flag",
							Change:         "added",
							CodeFile:       ed.file,
							SyncedTargets:  synced,
							MissingTargets: missing,
							Status:         status,
							Note:           note,
							StepRef:        stepRef,
						})
						surfaces = append(surfaces, ContractSurfaceItem{
							Surface:       fl,
							Kind:          "CLI Flag",
							Change:        "added",
							Compatibility: ternaryStr(status == "synced", "compatible", "review"),
							File:          ed.file,
							Detail:        note,
							StepRef:       stepRef,
						})
					}
				}
			}
		}

		// Build syntax-ready unified diff hunk & triage tier for Section 7.
		tier := TierContract
		badge := "Contract / Handler"
		switch {
		case isTest || isDeployOrDocFile(ed.file):
			tier = TierTests
			if isTest {
				badge = "Verification Test"
			} else {
				badge = "Deploy / Docs"
			}
		case fileHasBreaking:
			tier = TierBreaking
			badge = "Breaking Surface"
		case fileHasMigration:
			tier = TierMigration
			badge = "Schema / Migration"
		}
		codeChanges = append(codeChanges, ContractDiffItem{
			Tier:         tier,
			File:         ed.file,
			Action:       ed.action,
			Badge:        badge,
			Summary:      fmt.Sprintf("%s %s (+%d/-%d lines)", capitalize(ed.action), path.Base(ed.file), ed.added, ed.removed),
			LinesAdded:   ed.added,
			LinesRemoved: ed.removed,
			DiffHunk:     buildUnifiedHunk(ed.file, oldText, newText),
			StepHref:     ed.stepHref,
		})
	}

	// Evaluate Env Var Drift across code vs deploy scripts / docs
	var addedEnvNames []string
	for ev := range envAddedByCode {
		addedEnvNames = append(addedEnvNames, ev)
	}
	sort.Strings(addedEnvNames)
	for _, ev := range addedEnvNames {
		ed := envAddedByCode[ev]
		stepRef := StepRef{Label: ed.runLabel, Href: ed.stepHref}
		var synced []string
		for _, f := range sig.deployEnvMentions[ev] {
			if f != ed.file && isDeployOrDocFile(f) {
				synced = append(synced, f)
			}
		}
		status := "synced"
		var missing []string
		note := fmt.Sprintf("Environment variable `%s` is wired across code and deployment/config files (%s).", ev, strings.Join(synced, ", "))
		if len(synced) == 0 {
			status = "drift"
			missing = []string{"deploy scripts / .env.example / docs"}
			reviewCount++
			cfgDeductions += 5
			note = fmt.Sprintf("New environment variable `%s` read in `%s`, but no deploy script, `.env.example`, or documentation file was updated in this session.", ev, path.Base(ed.file))
			findings = append(findings, ContractFinding{
				ID:             nextFindingID(),
				Severity:       "medium",
				Category:       "Config & CLI Drift",
				Surface:        ev,
				Title:          fmt.Sprintf("New environment variable `%s` not propagated to deploy/docs", ev),
				Evidence:       note,
				ConsumerImpact: "Production or staging deploys may silently run with empty `" + ev + "` unless deployment manifests and operator docs are updated.",
				SafeRollout:    fmt.Sprintf("Pass `%s` in `deploy-env.sh` / Cloud Run env config (with a safe fallback default) and document it.", ev),
				StepRefs:       []StepRef{stepRef},
			})
		} else {
			additiveCount++
		}
		driftItems = append(driftItems, ConfigDriftItem{
			Name:           ev,
			Kind:           "Env Var",
			Change:         "added",
			CodeFile:       ed.file,
			SyncedTargets:  synced,
			MissingTargets: missing,
			Status:         status,
			Note:           note,
			StepRef:        stepRef,
		})
		surfaces = append(surfaces, ContractSurfaceItem{
			Surface:       "env:" + ev,
			Kind:          "Env Var",
			Change:        "added",
			Compatibility: ternaryStr(status == "synced", "compatible", "review"),
			File:          ed.file,
			Detail:        note,
			StepRef:       stepRef,
		})
	}

	var removedEnvNames []string
	for ev := range envRemovedByCode {
		if _, reAdded := envAddedByCode[ev]; !reAdded {
			removedEnvNames = append(removedEnvNames, ev)
		}
	}
	sort.Strings(removedEnvNames)
	for _, ev := range removedEnvNames {
		ed := envRemovedByCode[ev]
		stepRef := StepRef{Label: ed.runLabel, Href: ed.stepHref}
		reviewCount++
		cfgDeductions += 6
		note := fmt.Sprintf("Environment variable `%s` was removed from `%s` — verify deploy scripts and secrets clean up stale bindings.", ev, path.Base(ed.file))
		driftItems = append(driftItems, ConfigDriftItem{
			Name:           ev,
			Kind:           "Env Var",
			Change:         "removed",
			CodeFile:       ed.file,
			MissingTargets: []string{"Verify deploy secret/env cleanup"},
			Status:         "drift",
			Note:           note,
			StepRef:        stepRef,
		})
		surfaces = append(surfaces, ContractSurfaceItem{
			Surface:       "env:" + ev,
			Kind:          "Env Var",
			Change:        "removed",
			Compatibility: "review",
			File:          ed.file,
			Detail:        note,
			StepRef:       stepRef,
		})
	}

	// Verification pillar checks: were contract/migration changes tested?
	contractFileCnt := 0
	for _, cc := range codeChanges {
		if cc.Tier != TierTests {
			contractFileCnt++
		}
	}
	if (len(surfaces) > 0 || len(migrations) > 0) && sig.passedTestRuns == 0 {
		verDeductions += 12
		reviewCount++
		findings = append(findings, ContractFinding{
			ID:             nextFindingID(),
			Severity:       "medium",
			Category:       "Verification",
			Surface:        "Test & Migration Suite",
			Title:          "Contract or schema edits were not verified by a passing test command",
			Evidence:       fmt.Sprintf("%d contract surface(s) changed across %d file(s), with 0 passing test or migration commands recorded.", len(surfaces), contractFileCnt),
			ConsumerImpact: "Serialization mismatches, SQL syntax errors, or route regressions may reach CI or staging undetected.",
			SafeRollout:    "Run `go test ./...` / `npm test` and execute migration up/down checks locally before merging.",
		})
	}
	if sig.failedCommands > 0 && sig.passedTestRuns == 0 {
		verDeductions += 8
	}
	if httpRoutesTouched > 0 && breakingCount > 0 && len(sig.clientFilesEdited) == 0 {
		verDeductions += 5
	}

	if len(findings) == 0 {
		findings = append(findings, ContractFinding{
			ID:             "SW-01",
			Severity:       "verified",
			Category:       "Verification",
			Surface:        nonEmpty(snap.GitRepo, "Session Contracts"),
			Title:          "No breaking API, wire schema, or destructive migration changes detected",
			Evidence:       fmt.Sprintf("Audited %d edited file(s), %d contract surface(s), and %d command(s) in session `%s`.", len(codeChanges), len(surfaces), len(sig.commands), snap.SessionID),
			ConsumerImpact: "Existing API clients, database replicas, and deployment configurations remain backward-compatible.",
			SafeRollout:    "Safe for standard rolling deployment.",
		})
	}

	pAPI := clampInt(25-apiDeductions, 0, 25)
	pMig := clampInt(25-migDeductions, 0, 25)
	pCfg := clampInt(25-cfgDeductions, 0, 25)
	pVer := clampInt(25-verDeductions, 0, 25)
	score := clampInt(pAPI+pMig+pCfg+pVer, 0, 100)

	verdict := VerdictBackwardCompatible
	verdictReason := "All detected API, schema, database, and configuration changes are additive and backward-compatible."
	switch {
	case breakingCount > 0 || score < 60:
		verdict = VerdictBreakingChange
		verdictReason = fmt.Sprintf("%d breaking contract or destructive migration change(s) detected — expand-contract rollout or version bump required before shipping.", breakingCount)
	case reviewCount > 0 || score < 85 || (len(migrations) > 0 && sig.passedTestRuns == 0):
		verdict = VerdictMigrationReview
		verdictReason = fmt.Sprintf("No hard wire breaks, but %d migration/config drift advisory item(s) require rollout verification before deploy.", maxInt(1, reviewCount))
	}

	driftCount := 0
	for _, d := range driftItems {
		if d.Status != "synced" {
			driftCount++
		}
	}

	metrics := SummaryMetrics{
		TotalSurfaces:         len(surfaces),
		BreakingChanges:       breakingCount,
		ReviewAdvisories:      reviewCount,
		AdditiveChanges:       additiveCount,
		HTTPRoutesTouched:     httpRoutesTouched,
		SchemaSymbolsTouched:  schemaSymbolsTouched,
		MigrationCount:        len(migrations),
		DestructiveMigrations: destructiveMigs,
		RollbackReadyCount:    rollbackReady,
		RLSCoveredTables:      rlsCovered,
		EnvAndCLIChanges:      len(driftItems),
		ConfigDriftCount:      driftCount,
		ContractFilesTouched:  contractFileCnt,
		VerifiedTestRuns:      sig.passedTestRuns,
		FailedCommands:        sig.failedCommands,
	}

	pillars := []PillarScore{
		{
			Name:   "API & Wire Compatibility",
			Score:  pAPI,
			Max:    25,
			Detail: fmt.Sprintf("%d route(s), %d schema/JSON symbol(s) checked (%d breaking)", httpRoutesTouched, schemaSymbolsTouched, breakingCount-destructiveMigs),
		},
		{
			Name:   "Migration & Rollback Safety",
			Score:  pMig,
			Max:    25,
			Detail: fmt.Sprintf("%d migration(s), %d destructive, %d rollback-ready", len(migrations), destructiveMigs, rollbackReady),
		},
		{
			Name:   "Config, Env & CLI Parity",
			Score:  pCfg,
			Max:    25,
			Detail: fmt.Sprintf("%d env/CLI surface(s), %d drift warning(s)", len(driftItems), driftCount),
		},
		{
			Name:   "Client, SDK & Test Proof",
			Score:  pVer,
			Max:    25,
			Detail: fmt.Sprintf("%d passing verification run(s), %d test file(s) updated", sig.passedTestRuns, len(sig.testFilesEdited)),
		},
	}

	tldr := fmt.Sprintf(
		"SchemaWatch scored session %s at %d/100 (%s): audited %d contract surface(s) across %d file(s) (%d breaking, %d database migration(s), %d config/CLI drift item(s), and %d passing verification command(s)).",
		snap.SessionID, score, verdict, len(surfaces), len(codeChanges), breakingCount, len(migrations), driftCount, sig.passedTestRuns,
	)

	diagram := buildContractDiagram(snap, metrics, verdict, surfaces, migrations, driftItems, sig)
	out := StructuredSchemaWatch{
		Score:         score,
		Verdict:       verdict,
		VerdictReason: verdictReason,
		TLDR:          tldr,
		Pillars:       pillars,
		Metrics:       metrics,
		Findings:      findings,
		Surfaces:      surfaces,
		Migrations:    migrations,
		DriftItems:    driftItems,
		Diagram:       diagram,
		CodeChanges:   codeChanges,
		Commands:      sig.commands,
	}
	out.UpgradeNotes = CompileUpgradeNotes(snap, out)
	return out
}

func buildContractDiagram(
	snap marketplace.SessionSnapshotV1,
	m SummaryMetrics,
	verdict string,
	surfaces []ContractSurfaceItem,
	migrations []MigrationAuditItem,
	drift []ConfigDriftItem,
	sig extractedSignals,
) ContractDiagram {
	var left []DiagramNode
	if m.HTTPRoutesTouched > 0 {
		kind := "compatible"
		for _, s := range surfaces {
			if s.Kind == "HTTP Route" && s.Compatibility == "breaking" {
				kind = "breaking"
			}
		}
		left = append(left, DiagramNode{
			ID:       "S_API",
			Label:    "HTTP & REST Routes",
			Sublabel: fmt.Sprintf("%d endpoint surface(s)", m.HTTPRoutesTouched),
			Kind:     kind,
		})
	}
	if m.SchemaSymbolsTouched > 0 {
		kind := "compatible"
		for _, s := range surfaces {
			if (s.Kind == "JSON Field" || s.Kind == "Protobuf" || s.Kind == "GraphQL" || s.Kind == "TypeScript Type") && s.Compatibility == "breaking" {
				kind = "breaking"
			}
		}
		left = append(left, DiagramNode{
			ID:       "S_WIRE",
			Label:    "Wire Schemas & Types",
			Sublabel: fmt.Sprintf("%d JSON / Proto / GQL symbol(s)", m.SchemaSymbolsTouched),
			Kind:     kind,
		})
	}
	if len(migrations) > 0 {
		kind := "compatible"
		if m.DestructiveMigrations > 0 {
			kind = "breaking"
		} else {
			for _, mg := range migrations {
				if mg.RLSStatus == "missing-rls" || mg.LockRisk == "high" {
					kind = "review"
				}
			}
		}
		left = append(left, DiagramNode{
			ID:       "S_DB",
			Label:    "DB Schema & Migrations",
			Sublabel: fmt.Sprintf("%d DDL op(s) · %d RLS", len(migrations), m.RLSCoveredTables),
			Kind:     kind,
		})
	}
	if len(drift) > 0 {
		kind := "compatible"
		if m.ConfigDriftCount > 0 {
			kind = "review"
		}
		for _, d := range drift {
			if d.Status == "breaking" {
				kind = "breaking"
			}
		}
		left = append(left, DiagramNode{
			ID:       "S_CFG",
			Label:    "Env Vars & CLI Flags",
			Sublabel: fmt.Sprintf("%d config surface(s) (%d drift)", len(drift), m.ConfigDriftCount),
			Kind:     kind,
		})
	}
	if len(left) == 0 {
		left = append(left, DiagramNode{
			ID:       "S_CODE",
			Label:    "Internal Code Edits",
			Sublabel: fmt.Sprintf("%d file(s) · 0 wire changes", len(sig.edits)),
			Kind:     "compatible",
		})
	}

	gateKind := "compatible"
	switch verdict {
	case VerdictBreakingChange:
		gateKind = "breaking"
	case VerdictMigrationReview:
		gateKind = "review"
	}
	gate := DiagramNode{
		ID:       "GATE",
		Label:    fmt.Sprintf("SchemaWatch · %s", ternaryStr(gateKind == "breaking", "BLOCK", ternaryStr(gateKind == "review", "REVIEW", "PASS"))),
		Sublabel: fmt.Sprintf("%d breaking · %d advisory", m.BreakingChanges, m.ReviewAdvisories),
		Kind:     gateKind,
	}

	var right []DiagramNode
	clientKind := "compatible"
	if m.BreakingChanges > 0 && (m.HTTPRoutesTouched > 0 || m.SchemaSymbolsTouched > 0) {
		clientKind = "breaking"
	}
	right = append(right, DiagramNode{
		ID:       "C_CLIENTS",
		Label:    "API & SDK Consumers",
		Sublabel: ternaryStr(len(sig.clientFilesEdited) > 0, fmt.Sprintf("%d client file(s) synced", len(sig.clientFilesEdited)), "Web, CLI & external callers"),
		Kind:     clientKind,
	})
	if len(migrations) > 0 {
		dbKind := "compatible"
		if m.DestructiveMigrations > 0 {
			dbKind = "breaking"
		} else if m.VerifiedTestRuns == 0 {
			dbKind = "review"
		}
		right = append(right, DiagramNode{
			ID:       "C_DB",
			Label:    "Rolling Replicas & Postgres",
			Sublabel: ternaryStr(m.DestructiveMigrations > 0, "Expand-contract required", "Zero-downtime compatible"),
			Kind:     dbKind,
		})
	}
	deployKind := "compatible"
	if m.ConfigDriftCount > 0 {
		deployKind = "review"
	}
	right = append(right, DiagramNode{
		ID:       "C_DEPLOY",
		Label:    "Deploy Env & Docs",
		Sublabel: ternaryStr(m.ConfigDriftCount > 0, fmt.Sprintf("%d env/flag drift item(s)", m.ConfigDriftCount), "Env & docs aligned"),
		Kind:     deployKind,
	})
	testKind := "compatible"
	if m.VerifiedTestRuns == 0 && (len(surfaces) > 0 || len(migrations) > 0) {
		testKind = "review"
	}
	right = append(right, DiagramNode{
		ID:       "C_TESTS",
		Label:    "Contract & Schema Tests",
		Sublabel: fmt.Sprintf("%d passing verification cmd(s)", m.VerifiedTestRuns),
		Kind:     testKind,
	})

	var mm strings.Builder
	mm.WriteString("flowchart LR\n")
	for _, n := range left {
		fmt.Fprintf(&mm, "  %s[\"%s (%s)\"] --> %s[\"%s (%s)\"]\n",
			n.ID, cleanMermaid(n.Label), cleanMermaid(n.Sublabel),
			gate.ID, cleanMermaid(gate.Label), cleanMermaid(gate.Sublabel))
	}
	for _, c := range right {
		fmt.Fprintf(&mm, "  %s --> %s[\"%s (%s)\"]\n",
			gate.ID, c.ID, cleanMermaid(c.Label), cleanMermaid(c.Sublabel))
	}

	return ContractDiagram{
		Title:         "Contract Compatibility & Blast-Radius Map",
		Caption:       fmt.Sprintf("Maps contract surfaces modified in %s to downstream API callers, rolling database replicas, and deployment manifests.", nonEmpty(snap.GitRepo, snap.SessionID)),
		Mermaid:       strings.TrimRight(mm.String(), "\n"),
		SurfaceNodes:  left,
		GateNode:      gate,
		ConsumerNodes: right,
	}
}

// Generate computes deterministic contract, API, migration, and config drift checks, and
// optionally enriches findings and rollout notes via Vertex AI Gemini.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1) (GenerationResult, error) {
	sig := collectSessionSignals(snap)
	base := synthesizeBaseline(snap, sig)

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if vertexRes, err := g.callVertexGemini(ctx, snap, base); err == nil {
			merged := mergeVertexSchemaWatch(vertexRes.Structured, base, snap)
			md := CompileMarkdown(snap, merged)
			return GenerationResult{
				Structured:   merged,
				Markdown:     md,
				UpgradeNotes: merged.UpgradeNotes,
				VertexModel:  vertexRes.VertexModel,
				InputTokens:  vertexRes.InputTokens,
				OutputTokens: vertexRes.OutputTokens,
			}, nil
		} else if strings.TrimSpace(g.cfg.Endpoint) != "" && ctx.Err() != nil {
			return GenerationResult{}, err
		}
	}

	md := CompileMarkdown(snap, base)
	return GenerationResult{
		Structured:   base,
		Markdown:     md,
		UpgradeNotes: base.UpgradeNotes,
		VertexModel:  g.cfg.Model + " (schemawatch-synthesizer)",
	}, nil
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	baseline StructuredSchemaWatch,
) (GenerationResult, error) {
	httpClient := g.cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(g.cfg.Endpoint), "/")
	if endpoint == "" {
		if strings.EqualFold(g.cfg.Location, "global") {
			endpoint = "https://aiplatform.googleapis.com"
		} else {
			endpoint = fmt.Sprintf("https://%s-aiplatform.googleapis.com", g.cfg.Location)
		}
	}
	project := nonEmpty(g.cfg.ProjectID, "step23-local")
	url := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
		endpoint, project, g.cfg.Location, g.cfg.Model)

	authHeader := ""
	if strings.TrimSpace(g.cfg.APIKey) != "" {
		authHeader = "Bearer " + strings.TrimSpace(g.cfg.APIKey)
	} else if strings.HasPrefix(endpoint, "https://") {
		ts, err := google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return GenerationResult{}, err
		}
		tok, err := ts.Token()
		if err != nil {
			return GenerationResult{}, err
		}
		authHeader = "Bearer " + tok.AccessToken
	}

	digestBytes, _ := json.Marshal(map[string]any{
		"session_id":  snap.SessionID,
		"title":       snap.Title,
		"git_repo":    snap.GitRepo,
		"git_branch":  snap.GitBranch,
		"score":       baseline.Score,
		"verdict":     baseline.Verdict,
		"metrics":     baseline.Metrics,
		"pillars":     baseline.Pillars,
		"findings":    baseline.Findings,
		"surfaces":    baseline.Surfaces[:minInt(20, len(baseline.Surfaces))],
		"migrations":  baseline.Migrations,
		"drift_items": baseline.DriftItems,
	})

	sysPrompt := `You are SchemaWatch, an API contract, schema compatibility, and database migration safety auditor built by 23step.
Using ONLY the provided 23step session contract digest (never invent unrecorded endpoints, tables, or files), refine StructuredSchemaWatch JSON:
1. Keep numeric score, verdict, metrics, surfaces, migrations, and drift_items grounded in the baseline.
2. Sharpen verdict_reason, tldr, findings[].consumer_impact, findings[].safe_rollout, and upgrade_notes (concise PR release & migration checklist in Markdown).
3. Return strict JSON matching StructuredSchemaWatch.`

	genCfg := map[string]any{
		"responseMimeType": "application/json",
		"maxOutputTokens":  4096,
	}
	if g.cfg.ThinkingLevel != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": g.cfg.ThinkingLevel}
	} else {
		genCfg["temperature"] = 0.15
	}

	reqPayload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]any{{"text": "23step Session Contract Digest:\n" + string(digestBytes)}},
			},
		},
		"generationConfig": genCfg,
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return GenerationResult{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return GenerationResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return GenerationResult{}, err
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return GenerationResult{}, fmt.Errorf("vertex http %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return GenerationResult{}, err
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return GenerationResult{}, fmt.Errorf("vertex returned empty candidates")
	}
	var jsonText string
	for _, pt := range parsed.Candidates[0].Content.Parts {
		if !pt.Thought && strings.TrimSpace(pt.Text) != "" {
			jsonText = strings.TrimSpace(pt.Text)
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	jsonText = strings.TrimSpace(jsonText)

	var sw StructuredSchemaWatch
	if err := json.Unmarshal([]byte(jsonText), &sw); err != nil {
		return GenerationResult{}, err
	}
	return GenerationResult{
		Structured:   sw,
		VertexModel:  g.cfg.Model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount,
	}, nil
}

func mergeVertexSchemaWatch(v StructuredSchemaWatch, base StructuredSchemaWatch, snap marketplace.SessionSnapshotV1) StructuredSchemaWatch {
	out := base
	if strings.TrimSpace(v.VerdictReason) != "" {
		out.VerdictReason = strings.TrimSpace(v.VerdictReason)
	}
	if strings.TrimSpace(v.TLDR) != "" {
		out.TLDR = strings.TrimSpace(v.TLDR)
	}
	if len(v.Findings) == len(base.Findings) {
		for i := range out.Findings {
			if strings.TrimSpace(v.Findings[i].ConsumerImpact) != "" {
				out.Findings[i].ConsumerImpact = strings.TrimSpace(v.Findings[i].ConsumerImpact)
			}
			if strings.TrimSpace(v.Findings[i].SafeRollout) != "" {
				out.Findings[i].SafeRollout = strings.TrimSpace(v.Findings[i].SafeRollout)
			}
		}
	}
	if strings.TrimSpace(v.UpgradeNotes) != "" {
		out.UpgradeNotes = strings.TrimSpace(v.UpgradeNotes)
	} else {
		out.UpgradeNotes = CompileUpgradeNotes(snap, out)
	}
	return out
}

// CompileUpgradeNotes formats a copy-ready PR Contract Checklist & Release Upgrade Guide.
func CompileUpgradeNotes(snap marketplace.SessionSnapshotV1, sw StructuredSchemaWatch) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### SchemaWatch Contract & Rollout Checklist (`%s`)\n\n", nonEmpty(snap.GitRepo, snap.SessionID))
	fmt.Fprintf(&b, "- **Verdict:** **%s** (%d/100) — %s\n", sw.Verdict, sw.Score, sw.VerdictReason)

	if sw.Metrics.BreakingChanges > 0 {
		b.WriteString("\n#### Breaking Changes Requiring Coordination\n")
		for _, f := range sw.Findings {
			if f.Severity == "critical" || f.Severity == "high" {
				fmt.Fprintf(&b, "- [ ] **%s** (`%s`): %s\n", f.Title, f.Surface, f.SafeRollout)
			}
		}
	}
	if len(sw.Migrations) > 0 {
		b.WriteString("\n#### Database Migration Rollout\n")
		for _, m := range sw.Migrations {
			fmt.Fprintf(&b, "- [ ] `%s` (`%s` · lock risk: `%s` · rollback: `%s` · RLS: `%s`)\n",
				m.Operation, m.File, m.LockRisk, m.RollbackStatus, m.RLSStatus)
		}
	}
	if len(sw.DriftItems) > 0 {
		b.WriteString("\n#### Environment Variables & CLI Flags\n")
		for _, d := range sw.DriftItems {
			check := " "
			if d.Status == "synced" {
				check = "x"
			}
			fmt.Fprintf(&b, "- [%s] `%s` (%s · %s): %s\n", check, d.Name, d.Kind, d.Change, d.Note)
		}
	}
	if sw.Metrics.BreakingChanges == 0 && len(sw.Migrations) == 0 && len(sw.DriftItems) == 0 {
		b.WriteString("- [x] Zero breaking API, schema, database, or configuration changes detected.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// CompileMarkdown renders the portable 8-section SchemaWatch report in GitHub-Flavored Markdown.
func CompileMarkdown(snap marketplace.SessionSnapshotV1, sw StructuredSchemaWatch) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# SchemaWatch Contract & Migration Report: %s\n\n", nonEmpty(snap.Title, snap.SessionID))
	fmt.Fprintf(&b, "**Compatibility Score:** %d/100 (%s) — %s  \n", sw.Score, sw.Verdict, sw.VerdictReason)
	fmt.Fprintf(&b, "**Session:** `%s` (r%d) · **Repo:** `%s` · **Surfaces:** %d (%d breaking, %d additive) · **Migrations:** %d · **Config Drift:** %d\n\n",
		snap.SessionID, maxInt(1, snap.SessionRevision), nonEmpty(snap.GitRepo, "workspace"),
		sw.Metrics.TotalSurfaces, sw.Metrics.BreakingChanges, sw.Metrics.AdditiveChanges,
		sw.Metrics.MigrationCount, sw.Metrics.ConfigDriftCount)

	b.WriteString("## 1. Compatibility Summary & Pillar Breakdown\n\n")
	b.WriteString(strings.TrimSpace(sw.TLDR) + "\n\n")
	if len(sw.Pillars) > 0 {
		b.WriteString("| Pillar | Score | Summary |\n| --- | --- | --- |\n")
		for _, p := range sw.Pillars {
			fmt.Fprintf(&b, "| **%s** | %d / %d | %s |\n", escapePipe(p.Name), p.Score, p.Max, escapePipe(p.Detail))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 2. Breaking Changes & Contract Risks\n\n")
	for _, f := range sw.Findings {
		fmt.Fprintf(&b, "- **[%s · %s] %s** (`%s`)\n  - *Evidence:* %s\n  - *Consumer Impact:* %s\n  - *Safe Rollout:* %s\n",
			strings.ToUpper(f.Severity), f.Category, f.Title, f.Surface, f.Evidence, f.ConsumerImpact, f.SafeRollout)
	}
	b.WriteString("\n")

	b.WriteString("## 3. API, Schema & Wire Contract Inventory\n\n")
	if len(sw.Surfaces) == 0 {
		b.WriteString("_No HTTP route, schema spec, SQL DDL, or config contract surfaces modified._\n\n")
	} else {
		b.WriteString("| Compatibility | Kind | Surface | Change | File | Details |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, s := range sw.Surfaces {
			fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s | `%s` | %s |\n",
				s.Compatibility, escapePipe(s.Kind), escapePipe(s.Surface), s.Change, escapePipe(s.File), escapePipe(s.Detail))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 4. Database Migration & Rollback Safety\n\n")
	if len(sw.Migrations) == 0 {
		b.WriteString("_No database schema or migration files modified in this session._\n\n")
	} else {
		b.WriteString("| Target | Operation | Lock Risk | Rollback | RLS | Details |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, m := range sw.Migrations {
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | `%s` | %s |\n",
				escapePipe(m.Target), escapePipe(m.Operation), m.LockRisk, m.RollbackStatus, m.RLSStatus, escapePipe(m.Detail))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 5. Contract Dependency & Blast-Radius Diagram\n\n")
	if strings.TrimSpace(sw.Diagram.Mermaid) != "" {
		b.WriteString("```mermaid\n" + strings.TrimSpace(sw.Diagram.Mermaid) + "\n```\n\n")
	}

	b.WriteString("## 6. Config, Environment Variable & CLI Flag Drift\n\n")
	if len(sw.DriftItems) == 0 {
		b.WriteString("_No environment variable or CLI flag additions/removals detected._\n\n")
	} else {
		b.WriteString("| Status | Kind | Name | Change | Source File | Notes |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, d := range sw.DriftItems {
			fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s | `%s` | %s |\n",
				d.Status, d.Kind, escapePipe(d.Name), d.Change, escapePipe(d.CodeFile), escapePipe(d.Note))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 7. Triaged Contract Files & Verification Commands\n\n")
	for _, cc := range sw.CodeChanges {
		fmt.Fprintf(&b, "- **[%s]** `%s` — %s\n", cc.Badge, cc.File, cc.Summary)
	}
	b.WriteString("\n")

	b.WriteString("## 8. PR Contract Checklist & Release Upgrade Notes\n\n")
	b.WriteString(strings.TrimSpace(sw.UpgradeNotes) + "\n")
	return b.String()
}

func extractEnvVars(text string) map[string]bool {
	out := map[string]bool{}
	for _, m := range envReadRe.FindAllStringSubmatch(text, -1) {
		v := nonEmpty(m[1], m[2])
		if v != "" && v != "PATH" && v != "HOME" && v != "TMPDIR" && v != "USER" {
			out[v] = true
		}
	}
	return out
}

func extractCLIFlags(text string) map[string]bool {
	out := map[string]bool{}
	for _, m := range goFlagDeclRe.FindAllStringSubmatch(text, -1) {
		out["--"+m[1]] = true
	}
	for _, m := range cliSwitchRe.FindAllStringSubmatch(text, -1) {
		out[m[1]] = true
	}
	return out
}

func buildUnifiedHunk(file, oldStr, newStr string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", file, file)
	if strings.TrimSpace(oldStr) != "" {
		lines := strings.Split(oldStr, "\n")
		for i, ln := range lines {
			if i >= 18 {
				fmt.Fprintf(&b, "-... (%d more removed lines)\n", len(lines)-i)
				break
			}
			fmt.Fprintf(&b, "-%s\n", ln)
		}
	}
	if strings.TrimSpace(newStr) != "" {
		lines := strings.Split(newStr, "\n")
		for i, ln := range lines {
			if i >= 26 {
				fmt.Fprintf(&b, "+... (%d more added lines)\n", len(lines)-i)
				break
			}
			fmt.Fprintf(&b, "+%s\n", ln)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func countNonEmptyLines(s string) int {
	if strings.TrimSpace(s) == "" {
		return 0
	}
	return len(strings.Split(strings.TrimRight(s, "\n"), "\n"))
}

func sliceToSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

func capitalize(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func cleanMermaid(s string) string {
	s = strings.ReplaceAll(s, `"`, `'`)
	s = strings.ReplaceAll(s, "|", "/")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func escapePipe(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ")
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func ternaryStr(cond bool, t, f string) string {
	if cond {
		return t
	}
	return f
}
