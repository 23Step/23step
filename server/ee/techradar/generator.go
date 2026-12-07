//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package techradar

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

	"github.com/23Step/23step/server/internal/lastlook"
	"github.com/23Step/23step/server/internal/marketplace"
	"github.com/23Step/23step/server/internal/tenant"
)

// Generator synthesizes cumulative TechRadar blips and migration vectors strictly from
// 23step SessionSnapshotV1 payloads and existing organization radar hints via Vertex AI Gemini
// (with deterministic multi-channel telemetry synthesis when Vertex credentials are unconfigured).
type Generator struct {
	cfg lastlook.VertexConfig
}

func NewGenerator(cfg lastlook.VertexConfig) *Generator {
	if strings.TrimSpace(cfg.Location) == "" {
		cfg.Location = "global"
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = lastlook.DefaultVertexModel
	}
	if strings.TrimSpace(cfg.ThinkingLevel) == "" {
		cfg.ThinkingLevel = lastlook.DefaultThinkingLevel
	}
	return &Generator{cfg: cfg}
}

var nonKeyRe = regexp.MustCompile(`[^a-z0-9]+`)

// NormalizeTechKey normalizes a technology identifier into a stable radar key.
func NormalizeTechKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "golang", "go-lang":
		return "go"
	case "postgres", "pg", "pgx", "cloud-sql-postgres":
		return "postgresql"
	case "ts":
		return "typescript"
	case "js", "nodejs", "node-js", "node":
		return "nodejs"
	case "apache-kafka", "kafka-smt", "confluent-kafka":
		return "kafka"
	case "temporal-io", "temporal-cloud", "temporal-sdk":
		return "temporal"
	case "google-cloud-run", "cloudrun":
		return "cloud-run"
	case "google-cloud-storage":
		return "gcs"
	case "vertex", "gemini", "vertex-ai-gemini":
		return "vertex-ai"
	case "otel", "open-telemetry":
		return "opentelemetry"
	case "tailwind", "tailwind-css":
		return "tailwindcss"
	}
	s = nonKeyRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	if s == "" {
		return "unknown-tech"
	}
	return s
}

type techSignature struct {
	key      string
	name     string
	quadrant string
	exts     []string
	paths    []string
	tokens   []string
	cmds     []string
}

var catalogSignatures = []techSignature{
	// Languages & Frameworks
	{key: "go", name: "Go", quadrant: QuadLanguages, exts: []string{".go"}, paths: []string{"go.mod", "go.sum"}, tokens: []string{"package ", "func ", "go 1."}, cmds: []string{"go test", "go build", "go run", "go mod"}},
	{key: "typescript", name: "TypeScript", quadrant: QuadLanguages, exts: []string{".ts", ".tsx"}, paths: []string{"tsconfig.json"}, tokens: []string{"interface ", "export type ", "typescript"}, cmds: []string{"tsc", "tsx "}},
	{key: "astro", name: "Astro", quadrant: QuadLanguages, exts: []string{".astro"}, paths: []string{"astro.config"}, tokens: []string{"astro", "@astrojs/"}, cmds: []string{"astro build", "astro check", "astro dev"}},
	{key: "react", name: "React", quadrant: QuadLanguages, exts: []string{".tsx", ".jsx"}, tokens: []string{`from "react"`, `from 'react'`, `"react":`, "useState(", "useEffect("}},
	{key: "nextjs", name: "Next.js", quadrant: QuadLanguages, paths: []string{"next.config"}, tokens: []string{`"next":`, "next/navigation", "next/server"}, cmds: []string{"next build", "next dev"}},
	{key: "python", name: "Python", quadrant: QuadLanguages, exts: []string{".py"}, paths: []string{"pyproject.toml", "requirements.txt"}, tokens: []string{"import ", "def "}, cmds: []string{"python3 ", "python ", "pip install", "uv run"}},
	{key: "rust", name: "Rust", quadrant: QuadLanguages, exts: []string{".rs"}, paths: []string{"cargo.toml"}, tokens: []string{"fn ", "impl ", "tokio::"}, cmds: []string{"cargo test", "cargo build", "cargo check"}},
	{key: "java", name: "Java", quadrant: QuadLanguages, exts: []string{".java"}, paths: []string{"pom.xml", "build.gradle"}, tokens: []string{"public class ", "<artifactId>"}, cmds: []string{"mvn ", "gradle ", "./gradlew"}},
	{key: "electron", name: "Electron", quadrant: QuadLanguages, paths: []string{"desktop/main.js", "preload.js"}, tokens: []string{`"electron"`, "BrowserWindow", "ipcMain", "contextBridge"}, cmds: []string{"electron ", "electron-builder"}},
	{key: "nodejs", name: "Node.js", quadrant: QuadLanguages, exts: []string{".mjs", ".cjs"}, paths: []string{"package.json"}, tokens: []string{"node:fs", "node:path", "node:http", `"type": "module"`}, cmds: []string{"node ", "npm run", "npm install"}},
	{key: "tailwindcss", name: "Tailwind CSS", quadrant: QuadLanguages, paths: []string{"tailwind.config"}, tokens: []string{"tailwindcss", "@tailwindcss/"}},
	{key: "grpc", name: "gRPC & Protobuf", quadrant: QuadLanguages, exts: []string{".proto"}, tokens: []string{"google.golang.org/grpc", "protobuf"}, cmds: []string{"protoc", "buf generate"}},
	{key: "graphql", name: "GraphQL", quadrant: QuadLanguages, exts: []string{".graphql", ".gql"}, tokens: []string{"@apollo/", "graphql-tag", "gqlgen"}},

	// Data, Messaging & Storage
	{key: "postgresql", name: "PostgreSQL", quadrant: QuadData, tokens: []string{"jackc/pgx", "postgres://", "postgresql://", "ROW LEVEL SECURITY", "tsvector", "pg_advisory"}, cmds: []string{"psql "}},
	{key: "sqlite", name: "SQLite", quadrant: QuadData, exts: []string{".sqlite", ".db"}, tokens: []string{"modernc.org/sqlite", "mattn/go-sqlite3", "sqlite3"}, cmds: []string{"sqlite3 "}},
	{key: "temporal", name: "Temporal", quadrant: QuadData, paths: []string{"setup-temporal.sh"}, tokens: []string{"go.temporal.io/sdk", "@temporalio/", "TemporalWorkflow", "SignalWithStartWorkflow", "temporal-worker"}, cmds: []string{"temporal "}},
	{key: "kafka", name: "Apache Kafka", quadrant: QuadData, paths: []string{"kafka-smt/", "setup-kafka.sh", "connector-"}, tokens: []string{"org.apache.kafka", "confluent", "sarama", "franz-go", "kafka-smt"}, cmds: []string{"kafka-topics", "confluent "}},
	{key: "redis", name: "Redis", quadrant: QuadData, tokens: []string{"go-redis", "ioredis", "redis://"}, cmds: []string{"redis-cli"}},
	{key: "gcs", name: "Google Cloud Storage", quadrant: QuadData, tokens: []string{"cloud.google.com/go/storage", "gs://", "STEP23_BUCKET"}, cmds: []string{"gcloud storage", "gsutil "}},
	{key: "s3", name: "Amazon S3", quadrant: QuadData, tokens: []string{"@aws-sdk/client-s3", "aws-sdk-go-v2/service/s3", "s3://"}, cmds: []string{"aws s3"}},
	{key: "duckdb", name: "DuckDB", quadrant: QuadData, tokens: []string{"duckdb"}, cmds: []string{"duckdb "}},
	{key: "clickhouse", name: "ClickHouse", quadrant: QuadData, tokens: []string{"clickhouse-go", "@clickhouse/client"}},

	// Platforms, Cloud & AI
	{key: "vertex-ai", name: "Vertex AI Gemini", quadrant: QuadPlatforms, tokens: []string{"aiplatform.googleapis.com", "STEP23_VERTEX", ":generateContent", "VertexConfig"}},
	{key: "cloud-run", name: "Google Cloud Run", quadrant: QuadPlatforms, paths: []string{"deploy-env.sh", "cloudbuild.yaml"}, tokens: []string{"run.googleapis.com", "--set-cloudsql-instances"}, cmds: []string{"gcloud run", "gcloud builds"}},
	{key: "docker", name: "Docker", quadrant: QuadPlatforms, paths: []string{"dockerfile", ".dockerignore", "docker-compose"}, tokens: []string{"FROM golang:", "FROM node:", "FROM gcr.io/distroless"}, cmds: []string{"docker build", "docker run", "docker compose"}},
	{key: "kubernetes", name: "Kubernetes", quadrant: QuadPlatforms, paths: []string{"k8s/", "helm/", "chart.yaml"}, tokens: []string{"apiVersion: apps/v1", "kind: Deployment"}, cmds: []string{"kubectl ", "helm "}},
	{key: "terraform", name: "Terraform", quadrant: QuadPlatforms, exts: []string{".tf"}, tokens: []string{`resource "google_`, `resource "aws_`, "terraform {"}, cmds: []string{"terraform plan", "terraform apply"}},
	{key: "github-actions", name: "GitHub Actions", quadrant: QuadPlatforms, paths: []string{".github/workflows/"}, tokens: []string{"runs-on: ubuntu", "uses: actions/"}, cmds: []string{"gh pr", "gh run", "gh workflow"}},
	{key: "opentelemetry", name: "OpenTelemetry", quadrant: QuadPlatforms, paths: []string{"internal/otel", "step23_otel"}, tokens: []string{"go.opentelemetry.io", "@opentelemetry/", "OTLP", "ExportTraceServiceRequest"}},
	{key: "stripe", name: "Stripe Billing", quadrant: QuadPlatforms, paths: []string{"setup-stripe.sh", "internal/billing"}, tokens: []string{"api.stripe.com", "/v1/checkout/sessions", "/v1/billing/meters", "STRIPE_SECRET_KEY"}},
	{key: "mcp", name: "Model Context Protocol", quadrant: QuadPlatforms, paths: []string{"internal/mcp", "mcp_config.json"}, tokens: []string{"@modelcontextprotocol/", "jsonrpc", "tools/call", "23step-mcp"}},
	{key: "oauth2", name: "OAuth 2.0 / OIDC", quadrant: QuadPlatforms, tokens: []string{"golang.org/x/oauth2", "openid-configuration", "oauth2.googleapis.com"}},

	// Tooling, Testing & QA
	{key: "playwright", name: "Playwright", quadrant: QuadTools, paths: []string{"playwright.config"}, tokens: []string{"@playwright/test", `from "playwright"`, `from 'playwright'`}, cmds: []string{"playwright test", "npx playwright"}},
	{key: "puppeteer", name: "Chrome DevTools / CDP", quadrant: QuadTools, paths: []string{"internal/cdpinput"}, tokens: []string{"puppeteer", "--remote-debugging-port", "chromedp"}, cmds: []string{"--remote-debugging-port"}},
	{key: "cypress", name: "Cypress", quadrant: QuadTools, paths: []string{"cypress.config"}, tokens: []string{"cy.visit(", "cypress"}, cmds: []string{"cypress run"}},
	{key: "vitest", name: "Vitest", quadrant: QuadTools, paths: []string{"vitest.config"}, tokens: []string{`from "vitest"`, `from 'vitest'`}, cmds: []string{"vitest "}},
	{key: "node-test", name: "Node.js Test Runner", quadrant: QuadTools, exts: []string{".test.js", ".test.mjs"}, tokens: []string{`from "node:test"`, `from 'node:test'`, "node:assert/strict"}, cmds: []string{"node --test", "npm test"}},
	{key: "go-test", name: "Go Test Suite", quadrant: QuadTools, paths: []string{"_test.go"}, tokens: []string{"*testing.T", "httptest.NewRecorder", "t.Fatalf("}, cmds: []string{"go test"}},
	{key: "pytest", name: "Pytest", quadrant: QuadTools, paths: []string{"conftest.py"}, tokens: []string{"import pytest", "@pytest.fixture"}, cmds: []string{"pytest"}},
	{key: "vite", name: "Vite", quadrant: QuadTools, paths: []string{"vite.config"}, tokens: []string{`"vite":`, "defineConfig("}, cmds: []string{"vite build"}},
	{key: "esbuild", name: "esbuild", quadrant: QuadTools, tokens: []string{"esbuild"}, cmds: []string{"esbuild "}},
}

type techObservation struct {
	key           string
	name          string
	quadrant      string
	addedHits     int
	removedHits   int
	fileTouches   int
	protoTouches  int
	testTouches   int
	cmdTouches    int
	cmdPassed     int
	promptMention bool
	versionHint   string
	signals       []string
	citeIDs       []string
	firstRunIdx   int
}

type radarSignals struct {
	repoKey       string
	evidence      []RadarEvidenceItem
	evidenceByID  map[string]RadarEvidenceItem
	runs          []RadarRunSummary
	visualProof   []lastlook.VisualProofItem
	observations  map[string]*techObservation
	promptsText   string
	thoughtsText  string
	hasProtoPaths bool
}

func shortRunTag(runID string, idx int) string {
	r := strings.TrimSpace(runID)
	if len(r) > 8 {
		return r[:8]
	}
	if r != "" {
		return r
	}
	return fmt.Sprintf("run%d", idx)
}

func formatDurMS(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm %02ds", sec/60, sec%60)
}

func clipRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n >= max {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

func nonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func appendUnique(list []string, val string, max int) []string {
	val = strings.TrimSpace(val)
	if val == "" {
		return list
	}
	for _, existing := range list {
		if strings.EqualFold(existing, val) {
			return list
		}
	}
	if max > 0 && len(list) >= max {
		return list
	}
	return append(list, val)
}

var (
	goModVerRe   = regexp.MustCompile(`(?m)^\s*([a-zA-Z0-9._\-]+/[a-zA-Z0-9._\-/]+)\s+(v[0-9]+\.[0-9]+(?:\.[0-9]+)?)`)
	pkgJSONDepRe = regexp.MustCompile(`"(@?[a-z0-9][a-z0-9._\-/]*)":\s*"[\^~]?([0-9]+\.[0-9]+(?:\.[0-9]+)?)"`)
	goDirective  = regexp.MustCompile(`(?m)^go\s+(1\.[0-9]+(?:\.[0-9]+)?)`)
)

func isPrototypePath(p string) bool {
	lp := strings.ToLower(p)
	return strings.Contains(lp, "prototype") || strings.Contains(lp, "poc/") ||
		strings.Contains(lp, "spike/") || strings.Contains(lp, "experiment") ||
		strings.Contains(lp, "sandbox/")
}

func isTestPath(p string) bool {
	lp := strings.ToLower(p)
	return strings.HasSuffix(lp, "_test.go") || strings.Contains(lp, ".test.") ||
		strings.Contains(lp, ".spec.") || strings.Contains(lp, "/test/") || strings.Contains(lp, "/tests/")
}

func extractRadarSignals(snap marketplace.SessionSnapshotV1) radarSignals {
	sig := radarSignals{
		repoKey:      tenant.NormalizeLoreRepoKey(snap.GitRepo, snap.Workspace),
		evidenceByID: make(map[string]RadarEvidenceItem),
		observations: make(map[string]*techObservation),
	}
	addEv := func(ev RadarEvidenceItem) string {
		sig.evidence = append(sig.evidence, ev)
		sig.evidenceByID[ev.ID] = ev
		return ev.ID
	}
	ensureObs := func(key, name, quad string, runIdx int) *techObservation {
		k := NormalizeTechKey(key)
		if obs, ok := sig.observations[k]; ok {
			return obs
		}
		if runIdx < 1 {
			runIdx = 1
		}
		obs := &techObservation{
			key:         k,
			name:        nonEmpty(name, k),
			quadrant:    tenant.NormalizeRadarQuadrant(quad),
			firstRunIdx: runIdx,
		}
		sig.observations[k] = obs
		return obs
	}

	for i, kf := range snap.Keyframes {
		rIdx := 1
		stepHref := "/app/runs/" + kf.RunID
		for ri, r := range snap.Runs {
			if r.RunID == kf.RunID {
				rIdx = ri + 1
				if r.ShareID != "" {
					stepHref = "/s/" + r.ShareID
				}
				break
			}
		}
		lbl := nonEmpty(kf.Caption, kf.Window, fmt.Sprintf("Captured Frame #%d", kf.Seq))
		obs := fmt.Sprintf("Captured in %s", nonEmpty(kf.App, "session"))
		if kf.URL != "" {
			obs += " (" + kf.URL + ")"
		}
		sig.visualProof = append(sig.visualProof, lastlook.VisualProofItem{
			RunID:       kf.RunID,
			Seq:         kf.Seq,
			ThumbPath:   kf.ThumbPath,
			FullPath:    kf.FullPath,
			Label:       clipRunes(lbl, 72),
			Observation: clipRunes(obs, 140),
		})
		addEv(RadarEvidenceItem{
			ID:        fmt.Sprintf("%s-kf-%d", shortRunTag(kf.RunID, rIdx), i+1),
			Badge:     fmt.Sprintf("%s · s%d · frame", shortRunTag(kf.RunID, rIdx), kf.Seq),
			RunIndex:  rIdx,
			RunID:     kf.RunID,
			Kind:      "frame",
			Title:     "Visual State — " + clipRunes(lbl, 70),
			Meta:      fmt.Sprintf("Run %d (%s) · Frame #%d", rIdx, shortRunTag(kf.RunID, rIdx), kf.Seq),
			Snippet:   obs,
			ThumbPath: kf.ThumbPath,
			FullPath:  kf.FullPath,
			Seq:       kf.Seq,
			StepHref:  stepHref,
		})
	}

	var promptBuf, thoughtBuf strings.Builder
	if snap.Title != "" {
		promptBuf.WriteString(snap.Title + "\n")
	}
	if snap.GitBranch != "" {
		promptBuf.WriteString(snap.GitBranch + "\n")
	}

	for ri, r := range snap.Runs {
		rIdx := ri + 1
		stepHref := "/app/runs/" + r.RunID
		if r.ShareID != "" {
			stepHref = "/s/" + r.ShareID
		}
		rTag := shortRunTag(r.RunID, rIdx)
		stepTotal := len(r.Traces) + len(r.Commands) + len(r.Frames)
		sig.runs = append(sig.runs, RadarRunSummary{
			RunIndex: rIdx,
			RunID:    r.RunID,
			Title:    nonEmpty(r.Name, fmt.Sprintf("Run %d", rIdx)),
			Prompt:   clipRunes(r.Prompt, 180),
			Duration: formatDurMS(r.DurationMS),
			Steps:    stepTotal,
			Frames:   len(r.Frames),
			Outcome:  nonEmpty(r.Outcome, "completed"),
			StepHref: stepHref,
		})

		var promptCiteID string
		if p := strings.TrimSpace(r.Prompt); p != "" && !r.IsBackground {
			promptBuf.WriteString(p + "\n")
			promptCiteID = addEv(RadarEvidenceItem{
				ID:       fmt.Sprintf("%s-r%d-prompt", rTag, rIdx),
				Badge:    fmt.Sprintf("%s · s1", rTag),
				RunIndex: rIdx,
				RunID:    r.RunID,
				Kind:     "prompt",
				Title:    fmt.Sprintf("Run %d Prompt — %s", rIdx, clipRunes(nonEmpty(r.Name, p), 56)),
				Meta:     fmt.Sprintf("Run %d (%s) · user prompt", rIdx, rTag),
				Snippet:  clipRunes(p, 560),
				StepHref: stepHref,
			})
			lp := strings.ToLower(p)
			for _, cs := range catalogSignatures {
				if strings.Contains(lp, strings.ToLower(cs.name)) || strings.Contains(lp, " "+cs.key+" ") {
					obs := ensureObs(cs.key, cs.name, cs.quadrant, rIdx)
					obs.promptMention = true
					obs.citeIDs = appendUnique(obs.citeIDs, promptCiteID, 5)
					obs.signals = appendUnique(obs.signals, "Referenced in session prompt", 5)
				}
			}
		}

		for ti, te := range r.Traces {
			stepNum := ti + 1
			kind := strings.ToLower(strings.TrimSpace(te.Kind))
			if kind == "thought" && len(strings.TrimSpace(te.Text)) > 25 {
				thoughtBuf.WriteString(te.Text + "\n")
			}

			if filePath, action, oldStr, newStr, hunk, ok := parseRadarTraceFile(r.Workspace, te); ok {
				isEdit := action == "added" || action == "modified" || action == "deleted"
				var diffCite string
				if isEdit {
					diffCite = addEv(RadarEvidenceItem{
						ID:       fmt.Sprintf("%s-r%d-diff-%d", rTag, rIdx, stepNum),
						Badge:    fmt.Sprintf("%s · s%d", rTag, stepNum),
						RunIndex: rIdx,
						RunID:    r.RunID,
						Kind:     "diff",
						Title:    fmt.Sprintf("File %s — %s", action, filePath),
						Meta:     fmt.Sprintf("Run %d (%s) · Step %d · %s", rIdx, rTag, stepNum, nonEmpty(te.ToolName, "file")),
						Snippet:  hunk,
						StepHref: stepHref,
					})
				}
				lowerFile := strings.ToLower(filePath)
				lowerNew := strings.ToLower(newStr)
				lowerOld := strings.ToLower(oldStr)
				protoFile := isPrototypePath(filePath)
				if protoFile {
					sig.hasProtoPaths = true
				}
				testFile := isTestPath(filePath)

				for _, cs := range catalogSignatures {
					matchedPath := false
					for _, ext := range cs.exts {
						if strings.HasSuffix(lowerFile, ext) {
							matchedPath = true
							break
						}
					}
					if !matchedPath {
						for _, pp := range cs.paths {
							if strings.Contains(lowerFile, strings.ToLower(pp)) {
								matchedPath = true
								break
							}
						}
					}
					inNew := false
					inOld := false
					for _, tok := range cs.tokens {
						lt := strings.ToLower(tok)
						if strings.Contains(lowerNew, lt) {
							inNew = true
						}
						if strings.Contains(lowerOld, lt) {
							inOld = true
						}
					}
					if !matchedPath && !inNew && !inOld {
						continue
					}
					obs := ensureObs(cs.key, cs.name, cs.quadrant, rIdx)
					obs.fileTouches++
					if protoFile {
						obs.protoTouches++
						obs.signals = appendUnique(obs.signals, "Touched prototype path "+filePath, 5)
					} else {
						obs.signals = appendUnique(obs.signals, fmt.Sprintf("%s %s", strings.Title(action), filePath), 5)
					}
					if testFile {
						obs.testTouches++
					}
					if action == "deleted" || (inOld && !inNew && oldStr != "" && newStr != "") {
						obs.removedHits++
					} else if isEdit {
						obs.addedHits++
					}
					if diffCite != "" {
						obs.citeIDs = appendUnique(obs.citeIDs, diffCite, 5)
					}
				}

				// Extract explicit dependency versions from go.mod / package.json edits or reads.
				base := strings.ToLower(path.Base(filePath))
				if base == "go.mod" {
					if m := goDirective.FindStringSubmatch(newStr); len(m) == 2 {
						obs := ensureObs("go", "Go", QuadLanguages, rIdx)
						obs.versionHint = "Go " + m[1]
					}
					scanGoModDeps(newStr, oldStr, rIdx, diffCite, ensureObs)
				} else if base == "package.json" {
					scanPackageJSONDeps(newStr, oldStr, rIdx, diffCite, ensureObs)
				}
			}
		}

		for ci, c := range r.Commands {
			cmdStr := strings.TrimSpace(c.Command)
			if cmdStr == "" {
				continue
			}
			exitCode := 0
			exitStr := "exit 0"
			if c.ExitCode != nil {
				exitCode = *c.ExitCode
				exitStr = fmt.Sprintf("exit %d", exitCode)
			}
			var cmdCite string
			if ci < 16 {
				cmdCite = addEv(RadarEvidenceItem{
					ID:       fmt.Sprintf("%s-r%d-cmd-%d", rTag, rIdx, ci+1),
					Badge:    fmt.Sprintf("%s · cmd%d", rTag, c.Seq),
					RunIndex: rIdx,
					RunID:    r.RunID,
					Kind:     "command",
					Title:    fmt.Sprintf("Command — %s", clipRunes(cmdStr, 54)),
					Meta:     fmt.Sprintf("Run %d (%s) · Command #%d · %s", rIdx, rTag, c.Seq, exitStr),
					Snippet:  fmt.Sprintf("$ %s\n# %s (cwd: %s)", clipRunes(cmdStr, 460), exitStr, nonEmpty(c.Cwd, ".")),
					StepHref: stepHref,
				})
			}
			lowerCmd := strings.ToLower(cmdStr)
			for _, cs := range catalogSignatures {
				matched := false
				for _, pat := range cs.cmds {
					if strings.Contains(lowerCmd, strings.ToLower(pat)) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
				obs := ensureObs(cs.key, cs.name, cs.quadrant, rIdx)
				obs.cmdTouches++
				if exitCode == 0 {
					obs.cmdPassed++
				}
				if strings.Contains(lowerCmd, "test") || strings.Contains(lowerCmd, "playwright") || strings.Contains(lowerCmd, "pytest") {
					obs.testTouches++
				}
				obs.signals = appendUnique(obs.signals, fmt.Sprintf("Executed `%s` (%s)", clipRunes(cmdStr, 48), exitStr), 5)
				if cmdCite != "" {
					obs.citeIDs = appendUnique(obs.citeIDs, cmdCite, 5)
				}
			}
		}
	}

	sig.promptsText = promptBuf.String()
	sig.thoughtsText = thoughtBuf.String()

	if len(sig.evidence) == 0 {
		addEv(RadarEvidenceItem{
			ID:       "session-meta",
			Badge:    "session · r1",
			RunIndex: 1,
			Kind:     "prompt",
			Title:    nonEmpty(snap.Title, snap.SessionID),
			Meta:     fmt.Sprintf("Session %s · %d run(s)", snap.SessionID, snap.RunCount),
			Snippet:  fmt.Sprintf("TechRadar sweep of session %s (%d steps).", snap.SessionID, snap.StepCount),
			StepHref: "/app/sessions/" + snap.SessionID,
		})
	}
	return sig
}

func scanGoModDeps(newStr, oldStr string, rIdx int, citeID string, ensureObs func(key, name, quad string, runIdx int) *techObservation) {
	seenNew := map[string]string{}
	for _, m := range goModVerRe.FindAllStringSubmatch(newStr, 30) {
		mod, ver := m[1], m[2]
		seenNew[mod] = ver
		key, name, quad, ok := classifyGoModule(mod)
		if !ok {
			continue
		}
		obs := ensureObs(key, name, quad, rIdx)
		obs.addedHits++
		obs.versionHint = ver
		obs.signals = appendUnique(obs.signals, fmt.Sprintf("go.mod dependency %s %s", mod, ver), 5)
		if citeID != "" {
			obs.citeIDs = appendUnique(obs.citeIDs, citeID, 5)
		}
	}
	for _, m := range goModVerRe.FindAllStringSubmatch(oldStr, 30) {
		mod := m[1]
		if _, stillThere := seenNew[mod]; stillThere && newStr != "" {
			continue
		}
		key, name, quad, ok := classifyGoModule(mod)
		if !ok {
			continue
		}
		obs := ensureObs(key, name, quad, rIdx)
		obs.removedHits++
		obs.signals = appendUnique(obs.signals, fmt.Sprintf("Removed go.mod dependency %s", mod), 5)
		if citeID != "" {
			obs.citeIDs = appendUnique(obs.citeIDs, citeID, 5)
		}
	}
}

func classifyGoModule(mod string) (key, name, quad string, ok bool) {
	lm := strings.ToLower(mod)
	switch {
	case strings.Contains(lm, "temporal.io/sdk"):
		return "temporal", "Temporal", QuadData, true
	case strings.Contains(lm, "jackc/pgx"):
		return "postgresql", "PostgreSQL", QuadData, true
	case strings.Contains(lm, "modernc.org/sqlite") || strings.Contains(lm, "go-sqlite3"):
		return "sqlite", "SQLite", QuadData, true
	case strings.Contains(lm, "cloud.google.com/go/storage"):
		return "gcs", "Google Cloud Storage", QuadData, true
	case strings.Contains(lm, "opentelemetry.io"):
		return "opentelemetry", "OpenTelemetry", QuadPlatforms, true
	case strings.Contains(lm, "golang.org/x/oauth2"):
		return "oauth2", "OAuth 2.0 / OIDC", QuadPlatforms, true
	case strings.Contains(lm, "kafka") || strings.Contains(lm, "sarama") || strings.Contains(lm, "franz-go"):
		return "kafka", "Apache Kafka", QuadData, true
	case strings.Contains(lm, "go-redis"):
		return "redis", "Redis", QuadData, true
	}
	return "", "", "", false
}

func scanPackageJSONDeps(newStr, oldStr string, rIdx int, citeID string, ensureObs func(key, name, quad string, runIdx int) *techObservation) {
	seenNew := map[string]string{}
	for _, m := range pkgJSONDepRe.FindAllStringSubmatch(newStr, 40) {
		pkg, ver := m[1], m[2]
		seenNew[pkg] = ver
		key, name, quad, ok := classifyNPMPackage(pkg)
		if !ok {
			continue
		}
		obs := ensureObs(key, name, quad, rIdx)
		obs.addedHits++
		obs.versionHint = "v" + ver
		obs.signals = appendUnique(obs.signals, fmt.Sprintf("package.json %s@%s", pkg, ver), 5)
		if citeID != "" {
			obs.citeIDs = appendUnique(obs.citeIDs, citeID, 5)
		}
	}
	for _, m := range pkgJSONDepRe.FindAllStringSubmatch(oldStr, 40) {
		pkg := m[1]
		if _, stillThere := seenNew[pkg]; stillThere && newStr != "" {
			continue
		}
		key, name, quad, ok := classifyNPMPackage(pkg)
		if !ok {
			continue
		}
		obs := ensureObs(key, name, quad, rIdx)
		obs.removedHits++
		obs.signals = appendUnique(obs.signals, fmt.Sprintf("Removed package.json %s", pkg), 5)
		if citeID != "" {
			obs.citeIDs = appendUnique(obs.citeIDs, citeID, 5)
		}
	}
}

func classifyNPMPackage(pkg string) (key, name, quad string, ok bool) {
	lp := strings.ToLower(pkg)
	switch {
	case lp == "astro" || strings.HasPrefix(lp, "@astrojs/"):
		return "astro", "Astro", QuadLanguages, true
	case lp == "react" || lp == "react-dom":
		return "react", "React", QuadLanguages, true
	case lp == "next":
		return "nextjs", "Next.js", QuadLanguages, true
	case lp == "typescript":
		return "typescript", "TypeScript", QuadLanguages, true
	case lp == "electron" || lp == "electron-builder":
		return "electron", "Electron", QuadLanguages, true
	case strings.Contains(lp, "tailwind"):
		return "tailwindcss", "Tailwind CSS", QuadLanguages, true
	case strings.Contains(lp, "playwright"):
		return "playwright", "Playwright", QuadTools, true
	case lp == "puppeteer" || lp == "puppeteer-core":
		return "puppeteer", "Chrome DevTools / CDP", QuadTools, true
	case lp == "vitest":
		return "vitest", "Vitest", QuadTools, true
	case lp == "vite":
		return "vite", "Vite", QuadTools, true
	case lp == "esbuild":
		return "esbuild", "esbuild", QuadTools, true
	case strings.HasPrefix(lp, "@modelcontextprotocol/"):
		return "mcp", "Model Context Protocol", QuadPlatforms, true
	case strings.HasPrefix(lp, "@temporalio/"):
		return "temporal", "Temporal", QuadData, true
	case lp == "kafkajs":
		return "kafka", "Apache Kafka", QuadData, true
	}
	return "", "", "", false
}

func parseRadarTraceFile(workspace string, te marketplace.SnapshotTrace) (filePath, action, oldStr, newStr, hunk string, ok bool) {
	tool := strings.ToLower(strings.TrimSpace(te.ToolName))
	isEdit := strings.Contains(tool, "edit") || strings.Contains(tool, "write") || strings.Contains(tool, "patch") || strings.Contains(tool, "replace") || strings.Contains(tool, "create_file") || strings.Contains(tool, "delete")
	isRead := strings.Contains(tool, "read") || strings.Contains(tool, "view")
	if !isEdit && !isRead {
		return "", "", "", "", "", false
	}
	if strings.TrimSpace(te.Args) == "" {
		return "", "", "", "", "", false
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(te.Args), &args); err != nil {
		return "", "", "", "", "", false
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	rawPath := pick("Path", "path", "file_path", "filePath", "target_file", "filename", "file")
	if rawPath == "" {
		return "", "", "", "", "", false
	}
	clean := strings.ReplaceAll(rawPath, "\\", "/")
	ws := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspace), "\\", "/"), "/")
	if ws != "" && strings.HasPrefix(clean, ws+"/") {
		clean = strings.TrimPrefix(clean, ws+"/")
	} else if parts := strings.Split(clean, "/"); len(parts) > 4 {
		clean = strings.Join(parts[len(parts)-4:], "/")
	}

	if isRead {
		return clean, "inspected", "", clipRunes(te.Result, 2400), "", true
	}
	if strings.Contains(tool, "delete") {
		return clean, "deleted", clean, "", fmt.Sprintf("--- a/%s\n+++ /dev/null", clean), true
	}

	oldStr = pick("Target", "old_string", "old_str", "search", "oldText")
	newStr = pick("Replacement", "new_string", "new_str", "Content", "content", "contents", "newText", "patch")
	action = "modified"
	if (strings.Contains(tool, "write") || strings.Contains(tool, "create")) && oldStr == "" {
		action = "added"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", clean, clean)
	if oldStr != "" {
		for i, ln := range strings.Split(oldStr, "\n") {
			if i < 10 {
				fmt.Fprintf(&b, "-%s\n", ln)
			}
		}
	}
	if newStr != "" {
		lines := strings.Split(newStr, "\n")
		for i, ln := range lines {
			if i < 14 {
				fmt.Fprintf(&b, "+%s\n", ln)
			}
		}
		if len(lines) > 14 {
			fmt.Fprintf(&b, "+… (%d more lines)\n", len(lines)-14)
		}
	}
	return clean, action, oldStr, newStr, strings.TrimRight(b.String(), "\n"), true
}

func detectExplicitMigrationIntent(narrative string, obsMap map[string]*techObservation) (fromKey, toKey string) {
	ln := strings.ToLower(narrative)
	// Check explicit "from X to Y" or "switch X to Y" or "replace X with Y" across observed technologies.
	keys := make([]string, 0, len(obsMap))
	for k := range obsMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, fk := range keys {
		fName := strings.ToLower(obsMap[fk].name)
		for _, tk := range keys {
			if fk == tk {
				continue
			}
			tName := strings.ToLower(obsMap[tk].name)
			patterns := []string{
				"from " + fName + " to " + tName,
				"from " + fk + " to " + tk,
				"switch " + fName + " to " + tName,
				"replace " + fName + " with " + tName,
				"replace " + fk + " with " + tk,
				"migrate " + fName + " to " + tName,
				"migrate " + fk + " to " + tk,
			}
			for _, pat := range patterns {
				if strings.Contains(ln, pat) {
					return fk, tk
				}
			}
		}
	}
	// Diff-based migration inference within same quadrant: one tech has removals & zero additions while another has additions.
	for _, fk := range keys {
		fo := obsMap[fk]
		if fo.removedHits > 0 && fo.addedHits == 0 {
			for _, tk := range keys {
				if fk == tk {
					continue
				}
				to := obsMap[tk]
				if to.quadrant == fo.quadrant && to.addedHits > 0 && to.removedHits == 0 {
					return fk, tk
				}
			}
		}
	}
	return "", ""
}

func synthesizeBaselineRadar(snap marketplace.SessionSnapshotV1, sig radarSignals, existing []ExistingBlipHint) StructuredTechRadarSweep {
	existingByKey := make(map[string]ExistingBlipHint, len(existing))
	for _, e := range existing {
		existingByKey[NormalizeTechKey(e.TechKey)] = e
	}

	narrative := sig.promptsText + "\n" + sig.thoughtsText
	lowerNarrative := strings.ToLower(narrative)
	isProtoIntent := sig.hasProtoPaths || strings.Contains(lowerNarrative, "prototype") ||
		strings.Contains(lowerNarrative, "poc") || strings.Contains(lowerNarrative, "spike") ||
		strings.Contains(lowerNarrative, "experiment")

	migFromKey, migToKey := detectExplicitMigrationIntent(narrative, sig.observations)

	keys := make([]string, 0, len(sig.observations))
	for k := range sig.observations {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		oi, oj := sig.observations[keys[i]], sig.observations[keys[j]]
		si := oi.addedHits*3 + oi.cmdTouches*2 + oi.fileTouches + oi.removedHits*2
		sj := oj.addedHits*3 + oj.cmdTouches*2 + oj.fileTouches + oj.removedHits*2
		if si != sj {
			return si > sj
		}
		return keys[i] < keys[j]
	})
	if len(keys) > 14 {
		keys = keys[:14]
	}

	var blips []RadarBlipDraft
	var migrations []RadarMigrationPair

	for _, k := range keys {
		obs := sig.observations[k]
		prev, hadPrev := existingByKey[k]
		hadPriorDistinct := hadPrev && (prev.SessionCount > 1 || (prev.LastSessionID != "" && prev.LastSessionID != snap.SessionID))

		ring := RingPrototyping
		migratingTo := ""
		conf := 72 + minInt(22, obs.fileTouches*3+obs.cmdPassed*5+obs.addedHits*3)

		switch {
		case k == migFromKey && migToKey != "":
			ring = RingMigrating
			migratingTo = sig.observations[migToKey].name
			conf = maxInt(conf, 86)
		case obs.removedHits > 0 && obs.addedHits == 0 && (strings.Contains(lowerNarrative, "deprecat") || strings.Contains(lowerNarrative, "remove "+k)):
			ring = RingHold
			conf = maxInt(conf, 82)
		case obs.removedHits > 0 && obs.addedHits == 0:
			ring = RingMigrating
			conf = maxInt(conf, 80)
		case obs.protoTouches > 0 && obs.protoTouches >= obs.fileTouches && !hadPriorDistinct:
			ring = RingPrototyping
		case isProtoIntent && !hadPriorDistinct && obs.cmdPassed == 0:
			ring = RingPrototyping
		case hadPrev && (prev.Ring == RingAdopted || prev.SessionCount >= 3 || prev.RepoCount >= 2):
			ring = RingAdopted
			conf = maxInt(conf, 90)
		case obs.cmdPassed > 0 && (obs.fileTouches >= 2 || obs.addedHits >= 2):
			if hadPriorDistinct {
				ring = RingAdopted
				conf = maxInt(conf, 88)
			} else {
				ring = RingTesting
				conf = maxInt(conf, 82)
			}
		case obs.testTouches > 0 || hadPriorDistinct:
			ring = RingTesting
			conf = maxInt(conf, 80)
		default:
			if hadPrev && prev.Ring != "" {
				ring = prev.Ring
			} else {
				ring = RingPrototyping
			}
		}

		movement := "new"
		prevRing := ""
		if hadPriorDistinct {
			prevRing = prev.Ring
			if prev.Ring != ring {
				if ring == RingMigrating {
					movement = "migrating"
				} else if tenant.RadarRingRank(ring) > tenant.RadarRingRank(prev.Ring) {
					movement = "promoted"
				} else {
					movement = "demoted"
				}
			} else if ring == RingMigrating {
				movement = "migrating"
			} else {
				movement = "steady"
			}
		} else if ring == RingMigrating {
			movement = "migrating"
		}

		cites := obs.citeIDs
		if len(cites) == 0 && len(sig.evidence) > 0 {
			cites = []string{sig.evidence[0].ID}
		}

		var rationale string
		switch ring {
		case RingAdopted:
			rationale = fmt.Sprintf("%s is actively used in production code paths in %s (%d file touch(es), %d verified command(s)).", obs.name, sig.repoKey, maxInt(obs.fileTouches, 1), obs.cmdPassed)
		case RingTesting:
			rationale = fmt.Sprintf("%s is under active verification in %s with test execution and code integration checks.", obs.name, sig.repoKey)
		case RingMigrating:
			if migratingTo != "" {
				rationale = fmt.Sprintf("Active migration detected away from %s toward %s in %s.", obs.name, migratingTo, sig.repoKey)
			} else {
				rationale = fmt.Sprintf("%s references are being transitioned or refactored out in %s.", obs.name, sig.repoKey)
			}
		case RingHold:
			rationale = fmt.Sprintf("%s is being deprecated or removed from %s.", obs.name, sig.repoKey)
		default:
			rationale = fmt.Sprintf("%s was detected in exploratory or initial implementation work in %s.", obs.name, sig.repoKey)
		}

		blips = append(blips, RadarBlipDraft{
			TechKey:      obs.key,
			Name:         obs.name,
			Quadrant:     obs.quadrant,
			Ring:         ring,
			PreviousRing: prevRing,
			Movement:     movement,
			Confidence:   minInt(98, conf),
			MigratingTo:  migratingTo,
			VersionHint:  obs.versionHint,
			Summary:      rationale,
			Signals:      obs.signals,
			CiteIDs:      cites,
			RunIndex:     obs.firstRunIdx,
		})
	}

	if migFromKey != "" && migToKey != "" {
		fo := sig.observations[migFromKey]
		to := sig.observations[migToKey]
		cites := appendUnique(append([]string(nil), fo.citeIDs...), firstOrEmpty(to.citeIDs), 4)
		stage := "parallel"
		if fo.removedHits > 0 && fo.addedHits == 0 {
			stage = "cutover"
		}
		migrations = append(migrations, RadarMigrationPair{
			FromKey:  fo.key,
			FromName: fo.name,
			ToKey:    to.key,
			ToName:   to.name,
			Stage:    stage,
			Summary:  fmt.Sprintf("Session transitions %s workloads from %s to %s (%s stage).", sig.repoKey, fo.name, to.name, stage),
			CiteIDs:  cites,
		})
	}

	// Ensure at least one grounded fallback blip when a minimal prompt-only session runs.
	if len(blips) == 0 {
		hName := nonEmpty(snap.Harness, "Coding Agent")
		blips = append(blips, RadarBlipDraft{
			TechKey:    NormalizeTechKey(hName),
			Name:       hName,
			Quadrant:   QuadTools,
			Ring:       RingTesting,
			Movement:   "new",
			Confidence: 70,
			Summary:    fmt.Sprintf("Observed %s workflow execution in %s.", hName, sig.repoKey),
			Signals:    []string{"Session telemetry harness"},
			CiteIDs:    []string{sig.evidence[0].ID},
			RunIndex:   1,
		})
	}

	newCnt, moveCnt := 0, 0
	for _, b := range blips {
		if b.Movement == "new" {
			newCnt++
		} else if b.Movement == "promoted" || b.Movement == "migrating" || b.Movement == "demoted" {
			moveCnt++
		}
	}
	summary := fmt.Sprintf("Swept %d technology signal(s) in %s (%d newly pinged, %d ring transition(s), %d active migration(s)).",
		len(blips), sig.repoKey, newCnt, moveCnt, len(migrations))

	return StructuredTechRadarSweep{
		RepoKey:     sig.repoKey,
		Summary:     summary,
		Blips:       blips,
		Migrations:  migrations,
		VisualProof: sig.visualProof,
		Evidence:    sig.evidence,
		Runs:        sig.runs,
	}
}

func firstOrEmpty(s []string) string {
	if len(s) > 0 {
		return s[0]
	}
	return ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// Generate synthesizes a StructuredTechRadarSweep and Markdown export for snap, building on existing org blips.
func (g *Generator) Generate(ctx context.Context, snap marketplace.SessionSnapshotV1, existing []ExistingBlipHint) (GenerationResult, error) {
	sig := extractRadarSignals(snap)
	baseline := synthesizeBaselineRadar(snap, sig, existing)

	out := baseline
	modelUsed := "deterministic-radar-v1"
	var inTok, outTok int64

	if strings.TrimSpace(g.cfg.ProjectID) != "" || strings.TrimSpace(g.cfg.APIKey) != "" || strings.TrimSpace(g.cfg.Endpoint) != "" {
		if aiRes, err := g.callVertexGemini(ctx, snap, sig, existing, baseline); err == nil {
			out = sanitizeAISweep(aiRes.Structured, sig, existing, baseline)
			modelUsed = aiRes.VertexModel
			inTok = aiRes.InputTokens
			outTok = aiRes.OutputTokens
		}
	}

	md := CompileSweepMarkdown(snap, out)
	return GenerationResult{
		Structured:   out,
		Markdown:     md,
		VertexModel:  modelUsed,
		InputTokens:  inTok,
		OutputTokens: outTok,
	}, nil
}

func sanitizeAISweep(out StructuredTechRadarSweep, sig radarSignals, existing []ExistingBlipHint, baseline StructuredTechRadarSweep) StructuredTechRadarSweep {
	if strings.TrimSpace(out.Summary) == "" {
		out.Summary = baseline.Summary
	}
	existingByKey := make(map[string]ExistingBlipHint, len(existing))
	for _, e := range existing {
		existingByKey[NormalizeTechKey(e.TechKey)] = e
	}

	seen := map[string]bool{}
	var valid []RadarBlipDraft
	for _, b := range out.Blips {
		b.TechKey = NormalizeTechKey(nonEmpty(b.TechKey, b.Name))
		if b.TechKey == "" || b.TechKey == "unknown-tech" || seen[b.TechKey] {
			continue
		}
		seen[b.TechKey] = true
		if strings.TrimSpace(b.Name) == "" {
			b.Name = b.TechKey
		}
		b.Quadrant = tenant.NormalizeRadarQuadrant(b.Quadrant)
		b.Ring = tenant.NormalizeRadarRing(b.Ring)
		if b.Confidence <= 0 || b.Confidence > 100 {
			b.Confidence = 78
		}
		if prev, ok := existingByKey[b.TechKey]; ok {
			b.PreviousRing = prev.Ring
			if b.Movement == "" || b.Movement == "new" {
				if prev.Ring == b.Ring {
					b.Movement = "steady"
				} else if b.Ring == RingMigrating {
					b.Movement = "migrating"
				} else if tenant.RadarRingRank(b.Ring) > tenant.RadarRingRank(prev.Ring) {
					b.Movement = "promoted"
				} else {
					b.Movement = "demoted"
				}
			}
		} else if b.Movement == "" {
			b.Movement = "new"
		}
		var cleanCites []string
		for _, cid := range b.CiteIDs {
			if _, ok := sig.evidenceByID[cid]; ok {
				cleanCites = append(cleanCites, cid)
			}
		}
		if len(cleanCites) == 0 && len(sig.evidence) > 0 {
			cleanCites = []string{sig.evidence[0].ID}
		}
		b.CiteIDs = cleanCites
		if b.RunIndex < 1 || b.RunIndex > maxInt(1, len(sig.runs)) {
			b.RunIndex = 1
		}
		valid = append(valid, b)
	}
	if len(valid) == 0 {
		valid = baseline.Blips
	}
	out.Blips = valid
	if len(out.Migrations) == 0 && len(baseline.Migrations) > 0 {
		out.Migrations = baseline.Migrations
	}
	out.RepoKey = sig.repoKey
	out.Evidence = sig.evidence
	out.VisualProof = sig.visualProof
	out.Runs = sig.runs
	return out
}

func (g *Generator) callVertexGemini(
	ctx context.Context,
	snap marketplace.SessionSnapshotV1,
	sig radarSignals,
	existing []ExistingBlipHint,
	baseline StructuredTechRadarSweep,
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
	targetURL := fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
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

	evidenceIndex := make([]map[string]any, 0, len(sig.evidence))
	for _, ev := range sig.evidence {
		evidenceIndex = append(evidenceIndex, map[string]any{
			"id":        ev.ID,
			"kind":      ev.Kind,
			"run_index": ev.RunIndex,
			"title":     ev.Title,
			"snippet":   clipRunes(ev.Snippet, 360),
		})
	}

	digest, _ := json.Marshal(map[string]any{
		"session_id":      snap.SessionID,
		"title":           snap.Title,
		"repo_key":        sig.repoKey,
		"git_branch":      snap.GitBranch,
		"existing_radar":  existing,
		"detected_blips":  baseline.Blips,
		"migrations_hint": baseline.Migrations,
		"runs":            sig.runs,
		"evidence":        evidenceIndex,
	})

	sysPrompt := "You are TechRadar, 23step's cumulative company technology sonar synthesizer. Given a completed coding session digest and the organization's existing_radar blips, output JSON matching StructuredTechRadarSweep (`summary`, `blips`, `migrations`). Rules: 1) Only report technologies grounded in the session's files, manifests, commands, or prompts; 2) Classify each blip's `quadrant` (`languages_frameworks`, `data_storage`, `platforms_infra`, `tools_testing`) and lifecycle `ring` (`adopted` for established multi-session/production stack, `testing` for technologies actively verified in test suites or staging, `prototyping` for spikes/prototypes/new experiments, `migrating` for technologies being transitioned from/away with `migrating_to` set when applicable, or `hold` for deprecated/removed tech); 3) Reuse matching `tech_key` slugs from `existing_radar` so the company's radar accumulates cleanly over time; 4) Reference real `cite_ids` from `evidence`."

	genCfg := map[string]any{
		"temperature":      0.2,
		"responseMimeType": "application/json",
		"maxOutputTokens":  4096,
	}
	if lvl := strings.TrimSpace(g.cfg.ThinkingLevel); lvl != "" {
		genCfg["thinkingConfig"] = map[string]any{"thinkingLevel": lvl}
	}
	reqPayload, _ := json.Marshal(map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]any{{"text": sysPrompt}},
		},
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": []map[string]any{{"text": string(digest)}},
			},
		},
		"generationConfig": genCfg,
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(reqPayload))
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
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return GenerationResult{}, fmt.Errorf("vertex techradar http %d: %s", resp.StatusCode, clipRunes(string(body), 240))
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return GenerationResult{}, err
	}
	var jsonText string
	for _, cand := range parsed.Candidates {
		for _, part := range cand.Content.Parts {
			if strings.TrimSpace(part.Text) != "" {
				jsonText = strings.TrimSpace(part.Text)
				break
			}
		}
		if jsonText != "" {
			break
		}
	}
	jsonText = strings.TrimPrefix(jsonText, "```json")
	jsonText = strings.TrimPrefix(jsonText, "```")
	jsonText = strings.TrimSuffix(jsonText, "```")
	jsonText = strings.TrimSpace(jsonText)

	var out StructuredTechRadarSweep
	if err := json.Unmarshal([]byte(jsonText), &out); err != nil {
		return GenerationResult{}, err
	}
	return GenerationResult{
		Structured:   out,
		VertexModel:  g.cfg.Model,
		InputTokens:  parsed.UsageMetadata.PromptTokenCount,
		OutputTokens: (parsed.UsageMetadata.CandidatesTokenCount + parsed.UsageMetadata.ThoughtsTokenCount),
	}, nil
}

// CompileSweepMarkdown renders a TechRadar session sweep as clean GitHub-Flavored Markdown.
func CompileSweepMarkdown(snap marketplace.SessionSnapshotV1, sweep StructuredTechRadarSweep) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# TechRadar Sonar Sweep — %s\n\n", nonEmpty(snap.Title, snap.SessionID))
	fmt.Fprintf(&b, "> **Repository:** `%s` · **Session:** `%s` · **Blips:** %d\n\n", nonEmpty(sweep.RepoKey, "workspace"), snap.SessionID, len(sweep.Blips))
	if sweep.Summary != "" {
		fmt.Fprintf(&b, "%s\n\n", sweep.Summary)
	}
	if len(sweep.Migrations) > 0 {
		b.WriteString("## Active Technology Migrations\n\n")
		for _, m := range sweep.Migrations {
			fmt.Fprintf(&b, "- **%s → %s** (`%s`): %s\n", m.FromName, m.ToName, m.Stage, m.Summary)
		}
		b.WriteString("\n")
	}
	b.WriteString("## Radar Blips\n\n")
	b.WriteString("| Technology | Quadrant | Ring | Movement | Confidence | Notes |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
	for _, bl := range sweep.Blips {
		note := strings.ReplaceAll(bl.Summary, "|", "\\|")
		if bl.MigratingTo != "" {
			note += " (→ " + bl.MigratingTo + ")"
		}
		fmt.Fprintf(&b, "| **%s** | %s | **%s** | `%s` | %d%% | %s |\n",
			bl.Name, QuadrantLabel(bl.Quadrant), RingLabel(bl.Ring), bl.Movement, bl.Confidence, note)
	}
	return strings.TrimSpace(b.String()) + "\n"
}
