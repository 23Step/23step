//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package schemawatch

// Verdict constants classify overall API, schema, migration, and config compatibility.
const (
	VerdictBackwardCompatible = "Backward Compatible"
	VerdictMigrationReview    = "Migration & Drift Review"
	VerdictBreakingChange     = "Breaking Contract Change"
)

// Diff triage tiers for contract-focused file review.
const (
	TierBreaking  = "breaking"
	TierMigration = "migration"
	TierContract  = "contract"
	TierTests     = "tests"
)

// StructuredSchemaWatch is persisted in plugin_schemawatch_documents.sections_json and backs
// the interactive 8-section SchemaWatch reader UI, JSON export, and Markdown export.
type StructuredSchemaWatch struct {
	Score         int                   `json:"score"`
	Verdict       string                `json:"verdict"`
	VerdictReason string                `json:"verdict_reason"`
	TLDR          string                `json:"tldr"`
	Pillars       []PillarScore         `json:"pillars"`
	Metrics       SummaryMetrics        `json:"metrics"`
	Findings      []ContractFinding     `json:"findings"`
	Surfaces      []ContractSurfaceItem `json:"surfaces"`
	Migrations    []MigrationAuditItem  `json:"migrations"`
	DriftItems    []ConfigDriftItem     `json:"drift_items"`
	Diagram       ContractDiagram       `json:"diagram"`
	CodeChanges   []ContractDiffItem    `json:"code_changes"`
	Commands      []VerificationCmdRow  `json:"commands"`
	UpgradeNotes  string                `json:"upgrade_notes"`
}

type PillarScore struct {
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Max    int    `json:"max"`
	Detail string `json:"detail"`
}

type SummaryMetrics struct {
	TotalSurfaces         int `json:"total_surfaces"`
	BreakingChanges       int `json:"breaking_changes"`
	ReviewAdvisories      int `json:"review_advisories"`
	AdditiveChanges       int `json:"additive_changes"`
	HTTPRoutesTouched     int `json:"http_routes_touched"`
	SchemaSymbolsTouched  int `json:"schema_symbols_touched"`
	MigrationCount        int `json:"migration_count"`
	DestructiveMigrations int `json:"destructive_migrations"`
	RollbackReadyCount    int `json:"rollback_ready_count"`
	RLSCoveredTables      int `json:"rls_covered_tables"`
	EnvAndCLIChanges      int `json:"env_and_cli_changes"`
	ConfigDriftCount      int `json:"config_drift_count"`
	ContractFilesTouched  int `json:"contract_files_touched"`
	VerifiedTestRuns      int `json:"verified_test_runs"`
	FailedCommands        int `json:"failed_commands"`
}

type StepRef struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

type ContractFinding struct {
	ID             string    `json:"id"`
	Severity       string    `json:"severity"` // critical, high, medium, low, verified
	Category       string    `json:"category"` // HTTP Route, JSON Wire Contract, Database Migration, Schema Spec, Config & CLI Drift, Verification
	Surface        string    `json:"surface"`
	Title          string    `json:"title"`
	Evidence       string    `json:"evidence"`
	ConsumerImpact string    `json:"consumer_impact"`
	SafeRollout    string    `json:"safe_rollout"`
	StepRefs       []StepRef `json:"step_refs,omitempty"`
}

type ContractSurfaceItem struct {
	Surface       string  `json:"surface"`
	Kind          string  `json:"kind"`          // HTTP Route, JSON Field, Protobuf, GraphQL, OpenAPI, TypeScript Type, SQL DDL, Env Var, CLI Flag
	Change        string  `json:"change"`        // added, modified, removed, renamed
	Compatibility string  `json:"compatibility"` // breaking, review, compatible
	File          string  `json:"file"`
	Detail        string  `json:"detail"`
	StepRef       StepRef `json:"step_ref"`
}

type MigrationAuditItem struct {
	Target         string  `json:"target"`
	File           string  `json:"file"`
	Operation      string  `json:"operation"`
	LockRisk       string  `json:"lock_risk"`       // low, medium, high
	RollbackStatus string  `json:"rollback_status"` // reversible, expand-contract, missing-down
	RLSStatus      string  `json:"rls_status"`      // enforced, missing-rls, n/a
	VerifiedByTest bool    `json:"verified_by_test"`
	Detail         string  `json:"detail"`
	RollbackSQL    string  `json:"rollback_sql,omitempty"`
	StepRef        StepRef `json:"step_ref"`
}

type ConfigDriftItem struct {
	Name           string   `json:"name"`
	Kind           string   `json:"kind"`   // Env Var, CLI Flag, Deploy Secret
	Change         string   `json:"change"` // added, removed, modified
	CodeFile       string   `json:"code_file"`
	SyncedTargets  []string `json:"synced_targets,omitempty"`
	MissingTargets []string `json:"missing_targets,omitempty"`
	Status         string   `json:"status"` // synced, drift, breaking
	Note           string   `json:"note"`
	StepRef        StepRef  `json:"step_ref"`
}

type ContractDiagram struct {
	Title         string        `json:"title"`
	Caption       string        `json:"caption"`
	Mermaid       string        `json:"mermaid"`
	SurfaceNodes  []DiagramNode `json:"surface_nodes"`
	GateNode      DiagramNode   `json:"gate_node"`
	ConsumerNodes []DiagramNode `json:"consumer_nodes"`
}

type DiagramNode struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Sublabel string `json:"sublabel"`
	Kind     string `json:"kind"` // compatible, review, breaking, neutral
}

type ContractDiffItem struct {
	Tier         string `json:"tier"` // breaking, migration, contract, tests
	File         string `json:"file"`
	Action       string `json:"action"`
	Badge        string `json:"badge"`
	Summary      string `json:"summary"`
	LinesAdded   int    `json:"lines_added"`
	LinesRemoved int    `json:"lines_removed"`
	DiffHunk     string `json:"diff_hunk"`
	StepHref     string `json:"step_href"`
}

type VerificationCmdRow struct {
	RunLabel   string `json:"run_label"`
	Command    string `json:"command"`
	Category   string `json:"category"` // schema-test, migration, build, shell
	ExitLabel  string `json:"exit_label"`
	Passed     bool   `json:"passed"`
	Assessment string `json:"assessment"`
	StepHref   string `json:"step_href"`
}

type GenerationResult struct {
	Structured   StructuredSchemaWatch
	Markdown     string
	UpgradeNotes string
	VertexModel  string
	InputTokens  int64
	OutputTokens int64
}
