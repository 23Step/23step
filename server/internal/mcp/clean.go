package mcp

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/tenant"
)

var (
	reProgressPct  = regexp.MustCompile(`(?i)^\s*(?:\[[\s=#>\-\.\*]+\]|\d{1,3}%|[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏])\s*`)
	reBuildNoise   = regexp.MustCompile(`(?i)^\s*(?:downloading|downloaded|compiling|fetching|unpacking|extracting|resolving packages|auditing packages|npm warn)\b`)
	reDiffPlusFile = regexp.MustCompile(`(?m)^\+\+\+\s+(?:b/)?([^\t\r\n]+)$`)
)

// CleanMCPText strips ANSI escapes, resolves carriage-return progress overwrites,
// compacts noisy progress/build boilerplate bursts, and collapses consecutive
// identical lines into "[repeated N times]".
func CleanMCPText(s string) string {
	if s == "" {
		return ""
	}
	s = contract.StripTerminalNoise(s)
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = compactBuildAndProgressLines(s)
	s = CollapseRepeatedLines(s)
	return strings.TrimSpace(s)
}

func compactBuildAndProgressLines(s string) string {
	raw := strings.Split(s, "\n")
	if len(raw) < 4 {
		return s
	}
	out := make([]string, 0, len(raw))
	i := 0
	for i < len(raw) {
		trimmed := strings.TrimSpace(raw[i])
		if trimmed != "" && reProgressPct.MatchString(trimmed) {
			j := i + 1
			for j < len(raw) && reProgressPct.MatchString(strings.TrimSpace(raw[j])) {
				j++
			}
			if j-i >= 3 {
				out = append(out, raw[j-1])
				i = j
				continue
			}
		}
		if trimmed != "" && reBuildNoise.MatchString(trimmed) {
			j := i + 1
			for j < len(raw) && reBuildNoise.MatchString(strings.TrimSpace(raw[j])) {
				j++
			}
			if j-i > 6 {
				out = append(out, raw[i])
				out = append(out, fmt.Sprintf("[omitted %d repetitive build lines]", j-i-2))
				out = append(out, raw[j-1])
				i = j
				continue
			}
		}
		out = append(out, raw[i])
		i++
	}
	return strings.Join(out, "\n")
}

// CollapseRepeatedLines collapses consecutive identical lines into a single line
// followed by "[repeated N times]", and collapses multiple blank lines to one.
func CollapseRepeatedLines(s string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s
	}
	out := make([]string, 0, len(lines))
	i := 0
	for i < len(lines) {
		cur := lines[i]
		if strings.TrimSpace(cur) == "" {
			j := i + 1
			for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
				j++
			}
			out = append(out, "")
			i = j
			continue
		}
		j := i + 1
		for j < len(lines) && lines[j] == cur {
			j++
		}
		count := j - i
		minRepeat := 2
		// Keep pairs of closing braces/brackets in code/diffs intact unless repeated 4+ times.
		if len(strings.TrimSpace(cur)) <= 2 {
			minRepeat = 4
		}
		if count >= minRepeat {
			out = append(out, cur)
			out = append(out, fmt.Sprintf("[repeated %d times]", count))
		} else {
			for k := i; k < j; k++ {
				out = append(out, lines[k])
			}
		}
		i = j
	}
	return strings.Join(out, "\n")
}

type editPair struct {
	oldStr string
	newStr string
}

// ProjectUnifiedDiff converts file-edit or file-write tool payloads into compact
// unified git diffs (@@ -line,count +line,count @@) rather than dumping full files,
// and extracts touched file paths.
func ProjectUnifiedDiff(toolName, argsJSON, resultText string) (diffText string, files []string, isDiff bool) {
	seenFiles := map[string]struct{}{}
	addFile := func(p string) {
		p = cleanFilePath(p)
		if p == "" {
			return
		}
		if _, ok := seenFiles[p]; !ok {
			seenFiles[p] = struct{}{}
			files = append(files, p)
		}
	}

	// Check if raw resultText already contains unified git diff hunks.
	for _, m := range reDiffPlusFile.FindAllStringSubmatch(resultText, -1) {
		if len(m) > 1 && m[1] != "/dev/null" {
			addFile(m[1])
		}
	}
	if strings.Contains(resultText, "\n@@ -") || strings.HasPrefix(strings.TrimSpace(resultText), "@@ -") || strings.HasPrefix(strings.TrimSpace(resultText), "diff --git ") {
		return CleanMCPText(resultText), files, true
	}

	argsTrim := strings.TrimSpace(argsJSON)
	if argsTrim == "" || argsTrim[0] != '{' {
		return "", files, false
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(argsTrim), &parsed); err != nil {
		return "", files, false
	}

	path := firstMapStr(parsed, "file_path", "Path", "path", "target_file", "filename", "file")
	if path != "" {
		addFile(path)
	}
	displayPath := path
	if displayPath == "" {
		displayPath = "file"
	}

	var pairs []editPair
	oldS, hasOld := firstMapStrOK(parsed, "old_string", "Target", "old_str", "search", "oldText")
	newS, hasNew := firstMapStrOK(parsed, "new_string", "Replacement", "new_str", "replace", "newText")
	if hasOld || hasNew {
		pairs = append(pairs, editPair{oldStr: oldS, newStr: newS})
	}
	if rawEdits, ok := parsed["edits"].([]any); ok {
		for _, item := range rawEdits {
			em, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if ep := firstMapStr(em, "file_path", "Path", "path"); ep != "" {
				addFile(ep)
			}
			eo, okO := firstMapStrOK(em, "old_string", "Target", "old_str", "oldText")
			en, okN := firstMapStrOK(em, "new_string", "Replacement", "new_str", "newText")
			if okO || okN {
				pairs = append(pairs, editPair{oldStr: eo, newStr: en})
			}
		}
	}

	if len(pairs) > 0 {
		var b strings.Builder
		b.WriteString("--- a/" + displayPath + "\n")
		b.WriteString("+++ b/" + displayPath + "\n")
		for idx, p := range pairs {
			hunks := buildUnifiedHunks(p.oldStr, p.newStr, 3)
			if hunks == "" {
				continue
			}
			if idx > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			b.WriteString(hunks)
		}
		if res := CleanMCPText(resultText); res != "" && len(res) <= 240 {
			b.WriteString("\n# result: " + strings.ReplaceAll(res, "\n", " "))
		}
		return strings.TrimRight(b.String(), "\n"), files, true
	}

	// File creation / overwrite tools (Write, write_file) carrying full file content.
	tl := strings.ToLower(toolName)
	content, hasContent := firstMapStrOK(parsed, "content", "Content", "file_text")
	if hasContent && (strings.Contains(tl, "write") || strings.Contains(tl, "create") || path != "") {
		if path != "" {
			addFile(path)
		}
		norm := strings.ReplaceAll(content, "\r\n", "\n")
		norm = strings.TrimSuffix(norm, "\n")
		var lines []string
		if norm != "" {
			lines = strings.Split(norm, "\n")
		}
		var b strings.Builder
		b.WriteString("--- /dev/null\n")
		b.WriteString("+++ b/" + displayPath + "\n")
		b.WriteString(fmt.Sprintf("@@ -0,0 +1,%d @@\n", len(lines)))
		for _, ln := range lines {
			b.WriteByte('+')
			b.WriteString(ln)
			b.WriteByte('\n')
		}
		return strings.TrimRight(b.String(), "\n"), files, true
	}

	// Patch parameter (e.g. apply_patch).
	if patch, ok := firstMapStrOK(parsed, "patch", "diff"); ok && strings.TrimSpace(patch) != "" {
		for _, m := range reDiffPlusFile.FindAllStringSubmatch(patch, -1) {
			if len(m) > 1 && m[1] != "/dev/null" {
				addFile(m[1])
			}
		}
		return CleanMCPText(patch), files, true
	}

	return "", files, false
}

// ExtractStepModifiedFiles collects deduplicated modified/created file paths
// across a step's trace events and output artifacts in chronological order.
func ExtractStepModifiedFiles(man contract.Manifest, traces []tenant.TraceEvent) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(p string) {
		p = cleanFilePath(p)
		if p == "" {
			return
		}
		if _, exists := seen[p]; !exists {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	for _, ev := range traces {
		if ev.Kind != "tool_call" && ev.Kind != "tool_result" {
			continue
		}
		tl := strings.ToLower(ev.ToolName)
		isReadOnly := strings.Contains(tl, "read") || strings.Contains(tl, "view") || strings.Contains(tl, "grep") || strings.Contains(tl, "glob") || strings.Contains(tl, "list")
		_, files, isDiff := ProjectUnifiedDiff(ev.ToolName, ev.Args, ev.Result)
		if isDiff || !isReadOnly {
			for _, f := range files {
				if isDiff || strings.Contains(tl, "edit") || strings.Contains(tl, "write") || strings.Contains(tl, "replace") || strings.Contains(tl, "patch") || strings.Contains(tl, "create") {
					add(f)
				}
			}
		}
	}
	for _, f := range man.Frames {
		if f.Trigger == contract.TriggerArtifact && f.Artifact != nil && f.Artifact.Name != "" {
			add(f.Artifact.Name)
		}
	}
	if len(out) > 25 {
		out = out[:25]
	}
	return out
}

func cleanFilePath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "a/")
	p = strings.TrimPrefix(p, "b/")
	if p == "" || p == "/dev/null" || len(p) > 240 {
		return ""
	}
	return p
}

func firstMapStr(m map[string]any, keys ...string) string {
	v, _ := firstMapStrOK(m, keys...)
	return v
}

func firstMapStrOK(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if raw, ok := m[k]; ok {
			if s, ok := raw.(string); ok {
				return s, true
			}
		}
	}
	return "", false
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
	oldN int
	newN int
}

func splitDiffLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// buildUnifiedHunks computes unified git diff hunks with ctxLines of context.
func buildUnifiedHunks(oldText, newText string, ctxLines int) string {
	a := splitDiffLines(oldText)
	b := splitDiffLines(newText)
	if len(a) == 0 && len(b) == 0 {
		return ""
	}
	ops := diffLineOps(a, b)
	hasChange := false
	for _, op := range ops {
		if op.kind != ' ' {
			hasChange = true
			break
		}
	}
	if !hasChange {
		return ""
	}

	type hunkRange struct{ start, end int }
	var groups []hunkRange
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		s := i - ctxLines
		if s < 0 {
			s = 0
		}
		e := i + ctxLines + 1
		if e > len(ops) {
			e = len(ops)
		}
		if len(groups) > 0 && s <= groups[len(groups)-1].end {
			if e > groups[len(groups)-1].end {
				groups[len(groups)-1].end = e
			}
		} else {
			groups = append(groups, hunkRange{start: s, end: e})
		}
	}

	var out strings.Builder
	for _, g := range groups {
		slice := ops[g.start:g.end]
		oldStart, oldCount := 0, 0
		newStart, newCount := 0, 0
		for _, op := range slice {
			switch op.kind {
			case ' ':
				if oldStart == 0 {
					oldStart = op.oldN
				}
				if newStart == 0 {
					newStart = op.newN
				}
				oldCount++
				newCount++
			case '-':
				if oldStart == 0 {
					oldStart = op.oldN
				}
				oldCount++
			case '+':
				if newStart == 0 {
					newStart = op.newN
				}
				newCount++
			}
		}
		if oldStart == 0 && oldCount == 0 {
			oldStart = 0
		} else if oldStart == 0 {
			oldStart = 1
		}
		if newStart == 0 && newCount == 0 {
			newStart = 0
		} else if newStart == 0 {
			newStart = 1
		}
		out.WriteString("@@ -" + strconv.Itoa(oldStart) + "," + strconv.Itoa(oldCount) +
			" +" + strconv.Itoa(newStart) + "," + strconv.Itoa(newCount) + " @@\n")
		for _, op := range slice {
			out.WriteByte(op.kind)
			out.WriteString(op.line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func diffLineOps(a, b []string) []diffOp {
	// Trim common prefix and suffix first so large edits stay fast and O(changed^2).
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]

	ops := make([]diffOp, 0, len(a)+len(b))
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: ' ', line: a[i], oldN: i + 1, newN: i + 1})
	}

	const maxLCSCells = 160_000
	if len(midA)*len(midB) <= maxLCSCells {
		m, n := len(midA), len(midB)
		dp := make([]int, (m+1)*(n+1))
		stride := n + 1
		for i := m - 1; i >= 0; i-- {
			for j := n - 1; j >= 0; j-- {
				if midA[i] == midB[j] {
					dp[i*stride+j] = dp[(i+1)*stride+(j+1)] + 1
				} else {
					down := dp[(i+1)*stride+j]
					right := dp[i*stride+(j+1)]
					if down >= right {
						dp[i*stride+j] = down
					} else {
						dp[i*stride+j] = right
					}
				}
			}
		}
		i, j := 0, 0
		for i < m || j < n {
			if i < m && j < n && midA[i] == midB[j] {
				ops = append(ops, diffOp{kind: ' ', line: midA[i], oldN: prefix + i + 1, newN: prefix + j + 1})
				i++
				j++
			} else if j == n || (i < m && dp[(i+1)*stride+j] >= dp[i*stride+(j+1)]) {
				ops = append(ops, diffOp{kind: '-', line: midA[i], oldN: prefix + i + 1})
				i++
			} else {
				ops = append(ops, diffOp{kind: '+', line: midB[j], newN: prefix + j + 1})
				j++
			}
		}
	} else {
		for i, ln := range midA {
			ops = append(ops, diffOp{kind: '-', line: ln, oldN: prefix + i + 1})
		}
		for j, ln := range midB {
			ops = append(ops, diffOp{kind: '+', line: ln, newN: prefix + j + 1})
		}
	}

	for k := 0; k < suffix; k++ {
		ai := len(a) - suffix + k
		bi := len(b) - suffix + k
		ops = append(ops, diffOp{kind: ' ', line: a[ai], oldN: ai + 1, newN: bi + 1})
	}
	return ops
}
