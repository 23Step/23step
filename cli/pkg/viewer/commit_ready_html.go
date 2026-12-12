package viewer

import (
	"html"
	"html/template"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
)

const commitReadyIconSVG = `<svg class="commit-ready-icon" viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="3" fill="none" stroke="currentColor" stroke-width="1.6"/><path d="M1.5 8h3.5M11 8h3.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/></svg>`

// RenderCommitReadyMenuHTML renders the conditional Commit Ready dropdown button
// ("Push commit", "Create PR", "Push and Merge" + "Auto-launch without opening UI"
// checkbox) for Sessions, Runs, and Replay headers. Returns empty when not ready.
func RenderCommitReadyMenuHTML(links contract.CommitActionLinks, sizeClass string) template.HTML {
	if !links.Ready || len(links.Options) == 0 {
		return ""
	}
	btnSize := strings.TrimSpace(sizeClass)
	if btnSize == "" {
		btnSize = "btn-xs"
	}
	var b strings.Builder
	b.WriteString(`<details class="commit-ready-menu" data-commit-ready-menu`)
	if links.SessionID != "" {
		b.WriteString(` data-session-id="`)
		b.WriteString(html.EscapeString(links.SessionID))
		b.WriteString(`"`)
	}
	if links.RunID != "" {
		b.WriteString(` data-run-id="`)
		b.WriteString(html.EscapeString(links.RunID))
		b.WriteString(`"`)
	}
	if links.Hostname != "" {
		b.WriteString(` data-hostname="`)
		b.WriteString(html.EscapeString(links.Hostname))
		b.WriteString(`"`)
	}
	if links.Harness != "" {
		b.WriteString(` data-harness="`)
		b.WriteString(html.EscapeString(links.Harness))
		b.WriteString(`"`)
	}
	if links.Workspace != "" {
		b.WriteString(` data-workspace="`)
		b.WriteString(html.EscapeString(links.Workspace))
		b.WriteString(`"`)
	}
	if links.Branch != "" {
		b.WriteString(` data-branch="`)
		b.WriteString(html.EscapeString(links.Branch))
		b.WriteString(`"`)
	}
	b.WriteString(`><summary class="ghost btn `)
	b.WriteString(html.EscapeString(btnSize))
	b.WriteString(` commit-ready-trigger" title="`)
	if links.Branch != "" {
		b.WriteString(html.EscapeString("Commit ready on " + links.Branch))
	} else {
		b.WriteString("Commit ready for push, PR, or merge")
	}
	b.WriteString(`">`)
	b.WriteString(commitReadyIconSVG)
	b.WriteString(`<span class="commit-ready-label">Commit ready</span><span class="commit-ready-caret" aria-hidden="true">&#9662;</span></summary><div class="commit-ready-pop" role="menu">`)
	for _, opt := range links.Options {
		b.WriteString(`<a class="commit-ready-opt" role="menuitem" data-commit-action="`)
		b.WriteString(html.EscapeString(opt.ID))
		b.WriteString(`" href="`)
		b.WriteString(html.EscapeString(opt.Href))
		b.WriteString(`">`)
		b.WriteString(html.EscapeString(opt.Label))
		b.WriteString(`</a>`)
	}
	b.WriteString(`<div class="commit-ready-sep"></div><label class="commit-ready-auto" title="Immediately launch this action in the background instead of opening /app/launch"><input type="checkbox" data-commit-auto-launch><span>Auto-launch without opening UI</span></label></div></details>`)
	return template.HTML(b.String())
}
