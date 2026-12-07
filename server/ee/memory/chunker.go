//go:build ee

// SPDX-License-Identifier: LicenseRef-23step-Enterprise
package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

// BuildRunChunks extracts 1 to 4 selective, high-signal chunks from a run (~2,500 tokens max),
// intentionally excluding bloated raw stdout/file dumps while preserving prompts, final answers,
// error-to-fix paths, modified files/decisions, and human/agent review notes.
func BuildRunChunks(
	run tenant.RunMeta,
	events []tenant.TraceEvent,
	cmds []tenant.Command,
	notes map[int]tenant.FrameNote,
	comments []contract.Comment,
	embedModel string,
	redactPII bool,
) []tenant.MemoryChunk {
	title := strings.TrimSpace(run.Name)
	if title == "" {
		title = contract.PromptTitle(run.Prompt)
	}
	if title == "" {
		title = strings.TrimSpace(run.SessionTitle)
	}
	if title == "" {
		title = "Run " + run.ID
	}
	href := "/app/runs/" + run.ID
	if run.ShareID != "" {
		href = "/s/" + run.ShareID
	}
	createdAt := run.CreatedAt
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	createdUnix := run.CreatedUnix
	if createdUnix == 0 {
		createdUnix = time.Now().UTC().UnixNano()
	}

	scrub := func(s string) string {
		clean, _, _ := contract.PreparePromptPII(s, redactPII)
		return strings.TrimSpace(clean)
	}

	makeChunk := func(section, content string) tenant.MemoryChunk {
		content = scrub(trimRunes(content, 2600))
		if content == "" {
			return tenant.MemoryChunk{}
		}
		chunkID := fmt.Sprintf("run:%s:%s", run.ID, section)
		return tenant.MemoryChunk{
			OrgID:           run.OrgID,
			ChunkID:         chunkID,
			SourceKind:      "run",
			SourceID:        run.ID,
			RunID:           run.ID,
			SessionID:       tenant.EffectiveSessionID(run),
			ShareID:         run.ShareID,
			OwnerEmail:      run.OwnerEmail,
			Visibility:      run.Visibility,
			Discoverability: run.Discoverability,
			GitRepo:         run.GitRepo,
			GitBranch:       run.GitBranch,
			Harness:         run.Harness,
			Model:           run.Model,
			Section:         section,
			Title:           scrub(trimRunes(title, 160)),
			Content:         content,
			ContentHash:     chunkHash(embedModel, title, section, content),
			StepHref:        href,
			EmbeddingModel:  embedModel,
			CreatedAt:       createdAt,
			CreatedUnix:     createdUnix,
			UpdatedUnix:     time.Now().UTC().UnixNano(),
		}
	}

	var prompts []string
	var responses []string
	var thoughts []string
	var errorTraces []string
	modifiedFiles := make([]string, 0, 12)
	seenFiles := map[string]bool{}
	toolSummary := make([]string, 0, 12)
	seenTools := map[string]bool{}

	if p := strings.TrimSpace(run.Prompt); p != "" {
		prompts = append(prompts, trimRunes(p, 900))
	}
	for _, ev := range events {
		k := strings.ToLower(strings.TrimSpace(ev.Kind))
		txt := strings.TrimSpace(ev.Text)
		switch k {
		case "user_prompt":
			if txt != "" && (len(prompts) == 0 || !strings.Contains(prompts[0], trimRunes(txt, 120))) {
				prompts = append(prompts, trimRunes(txt, 600))
			}
		case "assistant_response":
			if txt != "" {
				responses = append(responses, trimRunes(txt, 900))
			}
		case "thought":
			if txt != "" && len(thoughts) < 6 {
				thoughts = append(thoughts, trimRunes(txt, 380))
			}
		case "tool_call", "tool_result":
			if ev.ToolName != "" {
				if !seenTools[ev.ToolName] && len(toolSummary) < 12 {
					seenTools[ev.ToolName] = true
					toolSummary = append(toolSummary, ev.ToolName)
				}
				if fp := extractEditedPath(ev.ToolName, ev.Args); fp != "" && !seenFiles[fp] && len(modifiedFiles) < 16 {
					seenFiles[fp] = true
					modifiedFiles = append(modifiedFiles, fp)
				}
			}
			if strings.EqualFold(ev.Status, "error") || strings.EqualFold(ev.Status, "failed") {
				msg := ev.Result
				if msg == "" {
					msg = ev.Text
				}
				if msg != "" && len(errorTraces) < 5 {
					errorTraces = append(errorTraces, fmt.Sprintf("%s failed: %s", nonEmpty(ev.ToolName, k), trimRunes(msg, 320)))
				}
			}
		default:
			if strings.EqualFold(ev.Status, "error") || strings.EqualFold(ev.Status, "failed") {
				if txt != "" && len(errorTraces) < 5 {
					errorTraces = append(errorTraces, trimRunes(txt, 320))
				}
			}
		}
	}

	var failedCmds []string
	var passedCmds []string
	for _, cmd := range cmds {
		cText := strings.TrimSpace(cmd.Command)
		if cText == "" {
			continue
		}
		if cmd.ExitCode != nil && *cmd.ExitCode != 0 {
			if len(failedCmds) < 6 {
				failedCmds = append(failedCmds, fmt.Sprintf("$ %s (exit %d)", trimRunes(cText, 180), *cmd.ExitCode))
			}
		} else if len(passedCmds) < 6 {
			passedCmds = append(passedCmds, "$ "+trimRunes(cText, 160))
		}
	}

	var out []tenant.MemoryChunk

	// 1. Primary summary chunk (prompt + outcome + final response + repo/harness metadata).
	var sumBuf strings.Builder
	fmt.Fprintf(&sumBuf, "Title: %s\n", title)
	var meta []string
	if run.GitRepo != "" {
		repoStr := run.GitRepo
		if run.GitBranch != "" {
			repoStr += "@" + run.GitBranch
		}
		meta = append(meta, "Repo: "+repoStr)
	}
	if run.Harness != "" {
		meta = append(meta, "Agent: "+run.Harness)
	}
	if run.Model != "" {
		meta = append(meta, "Model: "+run.Model)
	}
	if run.Outcome != "" {
		meta = append(meta, "Outcome: "+run.Outcome)
	}
	if len(meta) > 0 {
		sumBuf.WriteString(strings.Join(meta, " | ") + "\n")
	}
	if len(prompts) > 0 {
		sumBuf.WriteString("Prompt: " + strings.Join(prompts[:min(2, len(prompts))], "\n") + "\n")
	}
	if len(responses) > 0 {
		sumBuf.WriteString("Outcome summary: " + responses[len(responses)-1] + "\n")
	} else if desc := strings.TrimSpace(run.Description); desc != "" {
		sumBuf.WriteString("Description: " + trimRunes(desc, 600) + "\n")
	}
	if c := makeChunk("summary", sumBuf.String()); c.ChunkID != "" {
		out = append(out, c)
	}

	// 2. Errors & fixes chunk (failed commands, tool errors, and how the run resolved them).
	if len(failedCmds) > 0 || len(errorTraces) > 0 {
		var errBuf strings.Builder
		fmt.Fprintf(&errBuf, "Errors and resolution in %s:\n", title)
		if len(failedCmds) > 0 {
			errBuf.WriteString("Failed commands:\n- " + strings.Join(failedCmds, "\n- ") + "\n")
		}
		if len(errorTraces) > 0 {
			errBuf.WriteString("Recorded errors:\n- " + strings.Join(errorTraces, "\n- ") + "\n")
		}
		if len(passedCmds) > 0 {
			errBuf.WriteString("Subsequent / passing commands:\n- " + strings.Join(passedCmds[:min(3, len(passedCmds))], "\n- ") + "\n")
		}
		if len(responses) > 0 {
			errBuf.WriteString("Final resolution: " + trimRunes(responses[len(responses)-1], 650) + "\n")
		}
		if c := makeChunk("errors_fixes", errBuf.String()); c.ChunkID != "" {
			out = append(out, c)
		}
	}

	// 3. Decisions & modified files chunk.
	if len(modifiedFiles) > 0 || len(thoughts) > 0 || len(passedCmds) > 0 {
		var decBuf strings.Builder
		fmt.Fprintf(&decBuf, "Implementation details for %s:\n", title)
		if len(modifiedFiles) > 0 {
			decBuf.WriteString("Modified files: " + strings.Join(modifiedFiles, ", ") + "\n")
		}
		if len(toolSummary) > 0 {
			decBuf.WriteString("Tools used: " + strings.Join(toolSummary, ", ") + "\n")
		}
		if len(passedCmds) > 0 {
			decBuf.WriteString("Commands run:\n- " + strings.Join(passedCmds, "\n- ") + "\n")
		}
		if len(thoughts) > 0 {
			// Take earliest planning thought and latest verification thought.
			picked := []string{thoughts[0]}
			if len(thoughts) > 1 {
				picked = append(picked, thoughts[len(thoughts)-1])
			}
			decBuf.WriteString("Reasoning highlights:\n- " + strings.Join(picked, "\n- ") + "\n")
		}
		if c := makeChunk("decisions_diffs", decBuf.String()); c.ChunkID != "" {
			out = append(out, c)
		}
	}

	// 4. Human comments & agent frame annotations chunk.
	var noteLines []string
	if len(notes) > 0 {
		seqs := make([]int, 0, len(notes))
		for seq := range notes {
			seqs = append(seqs, seq)
		}
		sort.Ints(seqs)
		for _, seq := range seqs {
			if txt := strings.TrimSpace(notes[seq].Description); txt != "" {
				noteLines = append(noteLines, fmt.Sprintf("[Step %d note] %s", seq, trimRunes(txt, 320)))
			}
		}
	}
	for _, cm := range comments {
		if txt := strings.TrimSpace(cm.Text); txt != "" {
			who := nonEmpty(cm.Author, "reviewer")
			noteLines = append(noteLines, fmt.Sprintf("[Comment by %s] %s", who, trimRunes(txt, 360)))
		}
	}
	if len(noteLines) > 0 {
		if c := makeChunk("notes", "Review notes and comments on "+title+":\n"+strings.Join(noteLines, "\n")); c.ChunkID != "" {
			out = append(out, c)
		}
	}

	return out
}

// BuildPluginChunks extracts 1–2 high-signal chunks from a completed 1st-party plugin doc
// (Lore wiki pages, LastLook reviews, DebtRadar scans, Stride audits, SchemaWatch, Aegis, ShipLog, GuideCraft, Skilled).
func BuildPluginChunks(row tenant.MemoryPluginRow, embedModel string, redactPII bool) []tenant.MemoryChunk {
	pluginID := strings.ToLower(strings.TrimSpace(row.PluginID))
	sourceID := strings.TrimSpace(row.SourceID)
	if pluginID == "" || sourceID == "" {
		return nil
	}
	scrub := func(s string) string {
		clean, _, _ := contract.PreparePromptPII(s, redactPII)
		return strings.TrimSpace(clean)
	}
	title := nonEmpty(strings.TrimSpace(row.Title), sourceDisplayLabel(pluginID)+" "+sourceID)
	createdAt := row.CreatedAt
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	updUnix := row.UpdatedUnix
	if updUnix == 0 {
		updUnix = time.Now().UTC().UnixNano()
	}

	makeChunk := func(section, content string) tenant.MemoryChunk {
		content = scrub(trimRunes(content, 2800))
		if content == "" {
			return tenant.MemoryChunk{}
		}
		chunkID := fmt.Sprintf("plugin:%s:%s:%s", pluginID, sourceID, section)
		return tenant.MemoryChunk{
			OrgID:           "", // filled by caller
			ChunkID:         chunkID,
			SourceKind:      pluginID,
			SourceID:        sourceID,
			SessionID:       row.SessionID,
			ShareID:         row.ShareID,
			OwnerEmail:      row.OwnerEmail,
			Visibility:      nonEmpty(row.Visibility, "private"),
			Discoverability: nonEmpty(row.Discoverability, "hidden"),
			GitRepo:         row.GitRepo,
			GitBranch:       row.GitBranch,
			Harness:         row.Harness,
			Model:           row.Model,
			Section:         section,
			Title:           scrub(trimRunes(title, 160)),
			Content:         content,
			ContentHash:     chunkHash(embedModel, title, section, content),
			StepHref:        row.Href,
			EmbeddingModel:  embedModel,
			CreatedAt:       createdAt,
			CreatedUnix:     updUnix,
			UpdatedUnix:     time.Now().UTC().UnixNano(),
		}
	}

	var out []tenant.MemoryChunk

	// Chunk 1: Executive summary + verdict + metadata.
	var sumBuf strings.Builder
	fmt.Fprintf(&sumBuf, "%s: %s\n", sourceDisplayLabel(pluginID), title)
	if row.Verdict != "" {
		fmt.Fprintf(&sumBuf, "Verdict/Category: %s\n", row.Verdict)
	}
	if row.GitRepo != "" {
		fmt.Fprintf(&sumBuf, "Repository: %s\n", row.GitRepo)
	}
	if strings.TrimSpace(row.Summary) != "" {
		sumBuf.WriteString(strings.TrimSpace(row.Summary) + "\n")
	}
	if md := strings.TrimSpace(row.Markdown); md != "" {
		if sumBuf.Len() < 900 {
			sumBuf.WriteString("\n" + trimRunes(md, 1600))
		}
	}
	if c := makeChunk("overview", sumBuf.String()); c.ChunkID != "" {
		out = append(out, c)
	}

	// Chunk 2: Detailed findings/sections if the markdown has substantial additional content.
	if md := strings.TrimSpace(row.Markdown); len([]rune(md)) > 1700 {
		rest := string([]rune(md)[1400:])
		if c := makeChunk("details", fmt.Sprintf("%s (%s) details:\n%s", title, sourceDisplayLabel(pluginID), trimRunes(rest, 2600))); c.ChunkID != "" {
			out = append(out, c)
		}
	}

	return out
}

func chunkHash(model, title, section, content string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(model))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(title))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(section))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(content))
	return hex.EncodeToString(h.Sum(nil))
}

func extractEditedPath(toolName, rawArgs string) string {
	tl := strings.ToLower(strings.TrimSpace(toolName))
	if !strings.Contains(tl, "edit") && !strings.Contains(tl, "write") && !strings.Contains(tl, "replace") && !strings.Contains(tl, "patch") && !strings.Contains(tl, "create") {
		return ""
	}
	if strings.TrimSpace(rawArgs) == "" {
		return ""
	}
	var m map[string]any
	if json.Unmarshal([]byte(rawArgs), &m) != nil {
		return ""
	}
	for _, k := range []string{"Path", "path", "file_path", "filePath", "target_file", "TargetFile", "file"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}
