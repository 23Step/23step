//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package skilled

import (
	"fmt"
	"strings"
)

// DefaultHarnessTab maps a raw 23step session harness string to the best matching
// install guide tab ID.
func DefaultHarnessTab(detectedHarness string) string {
	h := strings.ToLower(strings.TrimSpace(detectedHarness))
	switch {
	case strings.Contains(h, "claude"):
		return "claude-code"
	case strings.Contains(h, "cursor"):
		return "cursor"
	case strings.Contains(h, "antigravity") || strings.Contains(h, "agy"):
		return "antigravity"
	case strings.Contains(h, "codex") || strings.Contains(h, "openai"):
		return "codex"
	case strings.Contains(h, "gemini"):
		return "gemini-cli"
	case strings.Contains(h, "cline") || strings.Contains(h, "openrouter"):
		return "cline"
	case strings.Contains(h, "windsurf") || strings.Contains(h, "copilot") || strings.Contains(h, "vscode"):
		return "windsurf-copilot"
	default:
		return "claude-code"
	}
}

// HarnessInstallGuides builds concrete, copy-ready installation instructions for every
// major coding-agent harness supported by 23step, parameterized with skillSlug.
// When publicRawMDURL is non-empty (i.e. publicly shared skill), curl one-liners are also populated.
func HarnessInstallGuides(skillSlug, detectedHarness, publicRawMDURL string) []HarnessInstallGuide {
	slug := SanitizeSkillName(skillSlug)
	if slug == "" {
		slug = "reusable-workflow"
	}
	rawURL := strings.TrimSpace(publicRawMDURL)
	defaultID := DefaultHarnessTab(detectedHarness)
	hasDetected := strings.TrimSpace(detectedHarness) != ""

	makeInstallCmd := func(dir string) string {
		return fmt.Sprintf("mkdir -p %s\n# Option A — move downloaded SKILL.md into place:\nmv ~/Downloads/SKILL.md %s/SKILL.md\n# Option B — or paste after clicking \"Copy SKILL.md\" (macOS):\n# pbpaste > %s/SKILL.md", dir, dir, dir)
	}
	makeCurlCmd := func(dir string) string {
		if rawURL == "" {
			return ""
		}
		return fmt.Sprintf("mkdir -p %s && curl -fsSL '%s' -o %s/SKILL.md.tmp && exp=$(curl -fsSL '%s.sha256' | awk 'NR==1{print $1}') && act=$( (sha256sum %s/SKILL.md.tmp 2>/dev/null || shasum -a 256 %s/SKILL.md.tmp) | awk '{print $1}' ) && [ -n \"$exp\" ] && [ \"$exp\" = \"$act\" ] && mv %s/SKILL.md.tmp %s/SKILL.md", dir, rawURL, dir, rawURL, dir, dir, dir, dir)
	}

	guides := []HarnessInstallGuide{
		{
			ID:             "claude-code",
			Name:           "Claude Code",
			ShortLabel:     "Claude Code",
			Badge:          ".claude/skills/",
			ProjectPath:    fmt.Sprintf(".claude/skills/%s/SKILL.md", slug),
			GlobalPath:     fmt.Sprintf("~/.claude/skills/%s/SKILL.md", slug),
			ProjectCommand: makeInstallCmd(fmt.Sprintf(".claude/skills/%s", slug)),
			GlobalCommand:  makeInstallCmd(fmt.Sprintf("~/.claude/skills/%s", slug)),
			CurlProjectCmd: makeCurlCmd(fmt.Sprintf(".claude/skills/%s", slug)),
			CurlGlobalCmd:  makeCurlCmd(fmt.Sprintf("~/.claude/skills/%s", slug)),
			InvokeHint:     fmt.Sprintf("Start a new Claude Code session (or run /%s directly). Claude Code also activates the skill automatically when your prompt matches its description.", slug),
			Notes:          "Commit .claude/skills/ in Git to share with teammates, or keep it in ~/.claude/skills/ for personal cross-repo use.",
		},
		{
			ID:             "cursor",
			Name:           "Cursor",
			ShortLabel:     "Cursor",
			Badge:          ".cursor/skills/",
			ProjectPath:    fmt.Sprintf(".cursor/skills/%s/SKILL.md", slug),
			GlobalPath:     fmt.Sprintf("~/.cursor/skills/%s/SKILL.md", slug),
			ProjectCommand: makeInstallCmd(fmt.Sprintf(".cursor/skills/%s", slug)),
			GlobalCommand:  makeInstallCmd(fmt.Sprintf("~/.cursor/skills/%s", slug)),
			CurlProjectCmd: makeCurlCmd(fmt.Sprintf(".cursor/skills/%s", slug)),
			CurlGlobalCmd:  makeCurlCmd(fmt.Sprintf("~/.cursor/skills/%s", slug)),
			InvokeHint:     fmt.Sprintf("Open Agent chat in Cursor and invoke /%s, or ask naturally—Cursor discovers SKILL.md files under .cursor/skills/, .agents/skills/, and ~/.cursor/skills/.", slug),
			Notes:          "Cursor Cloud Agents run in remote VMs and do not read ~/.cursor/skills/ from your laptop—use the repository path for Cloud Agents.",
		},
		{
			ID:             "antigravity",
			Name:           "Antigravity",
			ShortLabel:     "Antigravity",
			Badge:          ".agents/skills/",
			ProjectPath:    fmt.Sprintf(".agents/skills/%s/SKILL.md", slug),
			GlobalPath:     fmt.Sprintf("~/.gemini/config/skills/%s/SKILL.md", slug),
			ProjectCommand: makeInstallCmd(fmt.Sprintf(".agents/skills/%s", slug)),
			GlobalCommand:  makeInstallCmd(fmt.Sprintf("~/.gemini/config/skills/%s", slug)),
			CurlProjectCmd: makeCurlCmd(fmt.Sprintf(".agents/skills/%s", slug)),
			CurlGlobalCmd:  makeCurlCmd(fmt.Sprintf("~/.gemini/config/skills/%s", slug)),
			InvokeHint:     fmt.Sprintf("Antigravity automatically discovers skills in .agents/skills/ and ~/.gemini/config/skills/ on the next turn. Ask naturally or invoke /%s.", slug),
			Notes:          "Use workspace .agents/skills/ for repo-specific procedures so teammates get the skill via Git, or ~/.gemini/config/skills/ for global workflows.",
		},
		{
			ID:             "codex",
			Name:           "Codex",
			ShortLabel:     "Codex",
			Badge:          ".agents/skills/",
			ProjectPath:    fmt.Sprintf(".agents/skills/%s/SKILL.md", slug),
			GlobalPath:     fmt.Sprintf("~/.agents/skills/%s/SKILL.md", slug),
			ProjectCommand: makeInstallCmd(fmt.Sprintf(".agents/skills/%s", slug)),
			GlobalCommand:  makeInstallCmd(fmt.Sprintf("~/.agents/skills/%s", slug)),
			CurlProjectCmd: makeCurlCmd(fmt.Sprintf(".agents/skills/%s", slug)),
			CurlGlobalCmd:  makeCurlCmd(fmt.Sprintf("~/.agents/skills/%s", slug)),
			InvokeHint:     fmt.Sprintf("Start a new Codex session and invoke $%s (or browse with /skills). Codex also activates matching skills automatically from the YAML description.", slug),
			Notes:          "If $CODEX_HOME is customized, Codex also checks $CODEX_HOME/skills/" + slug + "/SKILL.md.",
		},
		{
			ID:             "gemini-cli",
			Name:           "Gemini CLI",
			ShortLabel:     "Gemini CLI",
			Badge:          ".gemini/skills/",
			ProjectPath:    fmt.Sprintf(".gemini/skills/%s/SKILL.md", slug),
			GlobalPath:     fmt.Sprintf("~/.gemini/skills/%s/SKILL.md", slug),
			ProjectCommand: makeInstallCmd(fmt.Sprintf(".gemini/skills/%s", slug)),
			GlobalCommand:  makeInstallCmd(fmt.Sprintf("~/.gemini/skills/%s", slug)),
			CurlProjectCmd: makeCurlCmd(fmt.Sprintf(".gemini/skills/%s", slug)),
			CurlGlobalCmd:  makeCurlCmd(fmt.Sprintf("~/.gemini/skills/%s", slug)),
			InvokeHint:     "Restart gemini or run /skills reload (then /skills list) to confirm the skill is loaded; Gemini CLI activates it when your prompt matches.",
			Notes:          "Gemini CLI also reads shared repository skills from .agents/skills/" + slug + "/SKILL.md.",
		},
		{
			ID:             "cline",
			Name:           "Cline / OpenRouter",
			ShortLabel:     "Cline",
			Badge:          ".cline/skills/",
			ProjectPath:    fmt.Sprintf(".cline/skills/%s/SKILL.md", slug),
			GlobalPath:     fmt.Sprintf("~/.cline/skills/%s/SKILL.md", slug),
			ProjectCommand: makeInstallCmd(fmt.Sprintf(".cline/skills/%s", slug)),
			GlobalCommand:  makeInstallCmd(fmt.Sprintf("~/.cline/skills/%s", slug)),
			CurlProjectCmd: makeCurlCmd(fmt.Sprintf(".cline/skills/%s", slug)),
			CurlGlobalCmd:  makeCurlCmd(fmt.Sprintf("~/.cline/skills/%s", slug)),
			InvokeHint:     "Ensure Skills are enabled in Cline settings, then start a new task—Cline loads matching SKILL.md files from .cline/skills/, .agents/skills/, or ~/.cline/skills/.",
			Notes:          "Works with any model configured in Cline (including OpenRouter). For older Cline versions without Skills, drop the Markdown into .clinerules/" + slug + ".md.",
		},
		{
			ID:             "windsurf-copilot",
			Name:           "Windsurf & GitHub Copilot",
			ShortLabel:     "Windsurf / Copilot",
			Badge:          ".windsurf/ · .github/",
			ProjectPath:    fmt.Sprintf(".windsurf/skills/%s/SKILL.md  (or .github/skills/%s/SKILL.md)", slug, slug),
			GlobalPath:     fmt.Sprintf("~/.codeium/windsurf/skills/%s/SKILL.md  (or ~/.copilot/skills/%s/SKILL.md)", slug, slug),
			ProjectCommand: fmt.Sprintf("# Windsurf:\nmkdir -p .windsurf/skills/%s && cp ~/Downloads/SKILL.md .windsurf/skills/%s/SKILL.md\n# GitHub Copilot (VS Code):\nmkdir -p .github/skills/%s && cp ~/Downloads/SKILL.md .github/skills/%s/SKILL.md", slug, slug, slug, slug),
			GlobalCommand:  fmt.Sprintf("# Windsurf:\nmkdir -p ~/.codeium/windsurf/skills/%s && cp ~/Downloads/SKILL.md ~/.codeium/windsurf/skills/%s/SKILL.md\n# GitHub Copilot:\nmkdir -p ~/.copilot/skills/%s && cp ~/Downloads/SKILL.md ~/.copilot/skills/%s/SKILL.md", slug, slug, slug, slug),
			CurlProjectCmd: func() string {
				if rawURL == "" {
					return ""
				}
				return makeCurlCmd(fmt.Sprintf(".windsurf/skills/%s", slug))
			}(),
			CurlGlobalCmd: func() string {
				if rawURL == "" {
					return ""
				}
				return makeCurlCmd(fmt.Sprintf("~/.copilot/skills/%s", slug))
			}(),
			InvokeHint: "Reload your editor window or start a new Cascade / Copilot Chat session—both automatically read SKILL.md frontmatter descriptions.",
			Notes:      "GitHub Copilot in VS Code also discovers .claude/skills/" + slug + "/SKILL.md automatically.",
		},
		{
			ID:             "shared-repo",
			Name:           "All Harnesses (Shared Repo)",
			ShortLabel:     "All Harnesses",
			Badge:          ".agents/skills/ + symlink",
			ProjectPath:    fmt.Sprintf(".agents/skills/%s/SKILL.md (single source of truth)", slug),
			GlobalPath:     fmt.Sprintf("~/.agents/skills/%s/SKILL.md", slug),
			ProjectCommand: fmt.Sprintf("mkdir -p .agents/skills/%s .claude/skills\nmv ~/Downloads/SKILL.md .agents/skills/%s/SKILL.md\n# Optional symlink so Claude Code shares the exact same file:\nln -sfn ../../.agents/skills/%s .claude/skills/%s", slug, slug, slug, slug),
			GlobalCommand:  fmt.Sprintf("mkdir -p ~/.agents/skills/%s ~/.claude/skills ~/.cursor/skills ~/.gemini/config/skills\nmv ~/Downloads/SKILL.md ~/.agents/skills/%s/SKILL.md\nln -sfn ~/.agents/skills/%s ~/.claude/skills/%s\nln -sfn ~/.agents/skills/%s ~/.cursor/skills/%s\nln -sfn ~/.agents/skills/%s ~/.gemini/config/skills/%s", slug, slug, slug, slug, slug, slug, slug, slug),
			CurlProjectCmd: func() string {
				if rawURL == "" {
					return ""
				}
				return fmt.Sprintf("mkdir -p .claude/skills && %s && ln -sfn ../../.agents/skills/%s .claude/skills/%s", makeCurlCmd(fmt.Sprintf(".agents/skills/%s", slug)), slug, slug)
			}(),
			CurlGlobalCmd: func() string {
				if rawURL == "" {
					return ""
				}
				return makeCurlCmd(fmt.Sprintf("~/.agents/skills/%s", slug))
			}(),
			InvokeHint: "Commit .agents/skills/" + slug + "/SKILL.md once so teammates on Antigravity, Codex, Cursor, Gemini CLI, Cline, and (via symlink) Claude Code all stay in sync.",
			Notes:      "Recommended for teams running multiple coding agents across the same repository.",
		},
	}

	if hasDetected {
		for i := range guides {
			if guides[i].ID == defaultID {
				guides[i].Detected = true
				break
			}
		}
	}
	return guides
}
