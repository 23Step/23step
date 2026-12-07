//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package shiplog

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/23Step/23step/server/internal/tenant"
)

// RollupOptions configures a multi-session Release Window Rollup across repository, branch, and window.
type RollupOptions struct {
	WindowLabel string
	RepoFilter  string
	Branch      string
	PushOnly    bool
}

// RollupRepoGroup groups release entries shipped within one repository during the release window.
type RollupRepoGroup struct {
	RepoKey      string              `json:"repo_key"`
	SessionCount int                 `json:"session_count"`
	Features     []RollupEntryBullet `json:"features,omitempty"`
	Improvements []RollupEntryBullet `json:"improvements,omitempty"`
	Fixes        []RollupEntryBullet `json:"fixes,omitempty"`
	Breaking     []RollupEntryBullet `json:"breaking,omitempty"`
}

type RollupEntryBullet struct {
	SessionID   string `json:"session_id"`
	ShareID     string `json:"share_id,omitempty"`
	Headline    string `json:"headline"`
	Summary     string `json:"summary"`
	ChangeBadge string `json:"change_badge"`
	Branch      string `json:"branch,omitempty"`
	PushedOrPR  bool   `json:"pushed_or_pr"`
}

// CompiledReleaseWindow aggregates multiple completed sessions into a synchronized multi-audience
// release packet for a repository, branch, or release window.
type CompiledReleaseWindow struct {
	WindowLabel         string               `json:"window_label"`
	RepoLabel           string               `json:"repo_label"`
	BranchLabel         string               `json:"branch_label,omitempty"`
	TotalEntries        int                  `json:"total_entries"`
	MergedCount         int                  `json:"merged_count"`
	FeatureCount        int                  `json:"feature_count"`
	FixCount            int                  `json:"fix_count"`
	BreakingCount       int                  `json:"breaking_count"`
	VisualCount         int                  `json:"visual_count"`
	RepoGroups          []RollupRepoGroup    `json:"repo_groups"`
	CustomerHighlights  []CustomerHighlight  `json:"customer_highlights"`
	DemoHighlights      []DemoWalkthroughStep `json:"demo_steps"`
	SupportFAQs         []SupportFAQItem     `json:"support_faqs"`
	BreakingChanges     []string             `json:"breaking_changes,omitempty"`
	Migrations          []string             `json:"migrations,omitempty"`
	ConfigAndFlags      []ConfigChangeItem   `json:"config_and_flags,omitempty"`
	ContractChanges     []ContractChangeItem `json:"contract_changes,omitempty"`
	VisualGallery       []VisualLaunchItem   `json:"visual_gallery,omitempty"`
	CustomerMarkdown    string               `json:"customer_markdown"`
	EnablementMarkdown  string               `json:"enablement_markdown"`
	EngineeringMarkdown string               `json:"engineering_markdown"`
	CombinedMarkdown    string               `json:"combined_markdown"`
}

// CompileReleaseWindow groups ready ShipLog documents into a synchronized multi-audience release packet.
func CompileReleaseWindow(docs []tenant.ShipLogDocument, opts RollupOptions) CompiledReleaseWindow {
	winLabel := nonEmpty(opts.WindowLabel, "Past 7 days")
	repoLbl := nonEmpty(opts.RepoFilter, "All repositories")
	out := CompiledReleaseWindow{
		WindowLabel: winLabel,
		RepoLabel:   repoLbl,
		BranchLabel: strings.TrimSpace(opts.Branch),
	}

	groupIdx := map[string]int{}
	seenCfg := map[string]bool{}
	seenContract := map[string]bool{}
	seenMig := map[string]bool{}
	seenFAQ := map[string]bool{}

	for _, d := range docs {
		if d.Status != tenant.ShipLogStatusReady {
			continue
		}
		var sl StructuredShipLog
		_ = json.Unmarshal([]byte(d.SectionsJSON), &sl)

		out.TotalEntries++
		if d.PushedOrPR || sl.ShippedViaPushOrPR {
			out.MergedCount++
		}
		rk := nonEmpty(d.RepoKey, nonEmpty(sl.RepoKey, "workspace"))
		idx, exists := groupIdx[rk]
		if !exists {
			idx = len(out.RepoGroups)
			groupIdx[rk] = idx
			out.RepoGroups = append(out.RepoGroups, RollupRepoGroup{RepoKey: rk})
		}
		out.RepoGroups[idx].SessionCount++

		bullet := RollupEntryBullet{
			SessionID:   d.SessionID,
			ShareID:     d.ShareID,
			Headline:    nonEmpty(d.ReleaseHeadline, nonEmpty(sl.ReleaseHeadline, d.Title)),
			Summary:     nonEmpty(sl.Customer.ValueSummary, d.Summary),
			ChangeBadge: nonEmpty(sl.ChangeBadge, GenerateBadgeForKind(d.ChangeKind)),
			Branch:      d.GitBranch,
			PushedOrPR:  d.PushedOrPR || sl.ShippedViaPushOrPR,
		}
		switch strings.ToLower(d.ChangeKind) {
		case ChangeKindBreaking:
			out.BreakingCount++
			out.RepoGroups[idx].Breaking = append(out.RepoGroups[idx].Breaking, bullet)
		case ChangeKindFix:
			out.FixCount++
			out.RepoGroups[idx].Fixes = append(out.RepoGroups[idx].Fixes, bullet)
		case ChangeKindImprovement, ChangeKindOps:
			out.RepoGroups[idx].Improvements = append(out.RepoGroups[idx].Improvements, bullet)
		default:
			out.FeatureCount++
			out.RepoGroups[idx].Features = append(out.RepoGroups[idx].Features, bullet)
		}

		if len(out.CustomerHighlights) < 18 {
			out.CustomerHighlights = append(out.CustomerHighlights, CustomerHighlight{
				Badge:  bullet.ChangeBadge,
				Title:  ScrubCustomerCopy(bullet.Headline),
				Detail: ScrubCustomerCopy(bullet.Summary),
			})
		}
		for _, ds := range sl.Enablement.DemoSteps {
			if len(out.DemoHighlights) >= 10 {
				break
			}
			ds.StepNumber = len(out.DemoHighlights) + 1
			out.DemoHighlights = append(out.DemoHighlights, ds)
		}
		for _, fq := range sl.Enablement.SupportFAQs {
			k := strings.ToLower(strings.TrimSpace(fq.Question))
			if k != "" && !seenFAQ[k] && len(out.SupportFAQs) < 8 {
				seenFAQ[k] = true
				out.SupportFAQs = append(out.SupportFAQs, fq)
			}
		}
		for _, bc := range sl.Engineering.BreakingChanges {
			if !containsStr(out.BreakingChanges, bc) {
				out.BreakingChanges = append(out.BreakingChanges, bc)
			}
		}
		for _, mg := range sl.Engineering.Migrations {
			k := strings.ToLower(strings.TrimSpace(mg))
			if k != "" && !seenMig[k] {
				seenMig[k] = true
				out.Migrations = append(out.Migrations, mg)
			}
		}
		for _, cf := range sl.Engineering.ConfigAndFlags {
			k := strings.ToLower(cf.Kind + ":" + cf.Name)
			if !seenCfg[k] && len(out.ConfigAndFlags) < 20 {
				seenCfg[k] = true
				out.ConfigAndFlags = append(out.ConfigAndFlags, cf)
			}
		}
		for _, cc := range sl.Engineering.ContractChanges {
			k := strings.ToLower(cc.Kind + ":" + cc.Target)
			if !seenContract[k] && len(out.ContractChanges) < 24 {
				seenContract[k] = true
				out.ContractChanges = append(out.ContractChanges, cc)
			}
		}
		for _, vh := range sl.VisualHighlights {
			out.VisualCount++
			if len(out.VisualGallery) < 12 {
				out.VisualGallery = append(out.VisualGallery, vh)
			}
		}
	}

	var cust strings.Builder
	fmt.Fprintf(&cust, "# Release Changelog — %s (%s)\n\n", repoLbl, winLabel)
	if out.BranchLabel != "" {
		fmt.Fprintf(&cust, "_Branch: `%s`_\n\n", out.BranchLabel)
	}
	if len(out.CustomerHighlights) == 0 {
		cust.WriteString("_No completed releases in this window yet._\n")
	} else {
		for _, rg := range out.RepoGroups {
			if len(out.RepoGroups) > 1 {
				fmt.Fprintf(&cust, "## %s\n\n", rg.RepoKey)
			}
			for _, b := range rg.Features {
				fmt.Fprintf(&cust, "- **%s** *(New)* — %s\n", ScrubCustomerCopy(b.Headline), ScrubCustomerCopy(b.Summary))
			}
			for _, b := range rg.Improvements {
				fmt.Fprintf(&cust, "- **%s** *(Improved)* — %s\n", ScrubCustomerCopy(b.Headline), ScrubCustomerCopy(b.Summary))
			}
			for _, b := range rg.Fixes {
				fmt.Fprintf(&cust, "- **%s** *(Fixed)* — %s\n", ScrubCustomerCopy(b.Headline), ScrubCustomerCopy(b.Summary))
			}
			for _, b := range rg.Breaking {
				fmt.Fprintf(&cust, "- **%s** *(Important Update)* — %s\n", ScrubCustomerCopy(b.Headline), ScrubCustomerCopy(b.Summary))
			}
			cust.WriteString("\n")
		}
	}
	out.CustomerMarkdown = cust.String()

	var enab strings.Builder
	fmt.Fprintf(&enab, "# Sales & Support Release Digest — %s (%s)\n\n", repoLbl, winLabel)
	fmt.Fprintf(&enab, "- **Shipped Updates:** %d (%d features, %d fixes)\n\n", out.TotalEntries, out.FeatureCount, out.FixCount)
	if len(out.DemoHighlights) > 0 {
		enab.WriteString("## Demo Walkthrough Highlights\n\n")
		for _, ds := range out.DemoHighlights {
			fmt.Fprintf(&enab, "%d. **%s** (%s) — %s\n", ds.StepNumber, ds.Action, nonEmpty(ds.Surface, "App"), ds.TalkTrack)
		}
		enab.WriteString("\n")
	}
	if len(out.SupportFAQs) > 0 {
		enab.WriteString("## Support FAQ Rollup\n\n")
		for _, fq := range out.SupportFAQs {
			fmt.Fprintf(&enab, "**Q: %s**\nA: %s\n\n", fq.Question, fq.Answer)
		}
	}
	out.EnablementMarkdown = enab.String()

	var eng strings.Builder
	fmt.Fprintf(&eng, "# Technical Upgrade Rollup — %s (%s)\n\n", repoLbl, winLabel)
	fmt.Fprintf(&eng, "- **Sessions Grouped:** %d (%d push/PR verified)\n", out.TotalEntries, out.MergedCount)
	fmt.Fprintf(&eng, "- **Breaking / Action Items:** %d\n\n", len(out.BreakingChanges))
	if len(out.BreakingChanges) > 0 {
		eng.WriteString("## Breaking Changes\n\n")
		for _, bc := range out.BreakingChanges {
			fmt.Fprintf(&eng, "- %s\n", bc)
		}
		eng.WriteString("\n")
	}
	if len(out.Migrations) > 0 {
		eng.WriteString("## Schema Migrations\n\n")
		for _, mg := range out.Migrations {
			fmt.Fprintf(&eng, "- `%s`\n", mg)
		}
		eng.WriteString("\n")
	}
	if len(out.ConfigAndFlags) > 0 {
		eng.WriteString("## Environment Variables & CLI Flags\n\n")
		for _, cf := range out.ConfigAndFlags {
			fmt.Fprintf(&eng, "- **%s** `%s` — %s\n", cf.Kind, cf.Name, cf.Summary)
		}
		eng.WriteString("\n")
	}
	if len(out.ContractChanges) > 0 {
		eng.WriteString("## HTTP Routes & Contracts\n\n")
		for _, cc := range out.ContractChanges {
			fmt.Fprintf(&eng, "- **%s** `%s` — %s\n", cc.Kind, cc.Target, cc.Summary)
		}
		eng.WriteString("\n")
	}
	out.EngineeringMarkdown = eng.String()
	out.CombinedMarkdown = out.CustomerMarkdown + "\n---\n\n" + out.EnablementMarkdown + "\n---\n\n" + out.EngineeringMarkdown
	return out
}
