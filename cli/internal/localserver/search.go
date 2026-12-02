package localserver

import (
	"context"
	"strings"
	"unicode"
)

// localHLSeg is one contiguous slice of text with an optional <mark> highlight.
type localHLSeg struct {
	Text string `json:"text"`
	Mark bool   `json:"mark,omitempty"`
}

// localSearchHit is a matched field excerpt shown under a session or run card/row.
type localSearchHit struct {
	Label    string       `json:"label"`
	Segs     []localHLSeg `json:"segs"`
	RunID    string       `json:"run_id,omitempty"`
	RunLabel string       `json:"run_label,omitempty"`
	RunHref  string       `json:"run_href,omitempty"`
}

type localSearchTerm struct {
	Field         string
	Value         string
	Exact         bool
	CaseSensitive bool
	Wildcard      bool
	Negated       bool
}

const (
	localExcerptBefore = 70
	localExcerptAfter  = 170
)

func parseLocalSearchTerms(raw string) []localSearchTerm {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var out []localSearchTerm
	i := 0
	n := len(s)
	for i < n {
		for i < n && unicode.IsSpace(rune(s[i])) {
			i++
		}
		if i >= n {
			break
		}
		neg := false
		if s[i] == '-' && i+1 < n && !unicode.IsSpace(rune(s[i+1])) {
			neg = true
			i++
		}
		// Detect optional field: prefix (e.g. prompt:, tool:, case:, repo:).
		field := ""
		caseSens := false
		start := i
		for i < n && (isFieldChar(s[i])) {
			i++
		}
		if i < n && s[i] == ':' && i > start {
			cand := strings.ToLower(s[start:i])
			if cand == "case" {
				caseSens = true
				i++
			} else if isKnownLocalSearchField(cand) {
				field = cand
				i++
			} else {
				i = start
			}
		} else {
			i = start
		}

		exact := false
		var val string
		if i < n && s[i] == '"' {
			exact = true
			i++
			var sb strings.Builder
			for i < n && s[i] != '"' {
				if s[i] == '\\' && i+1 < n && (s[i+1] == '"' || s[i+1] == '\\') {
					i++
				}
				sb.WriteByte(s[i])
				i++
			}
			if i < n && s[i] == '"' {
				i++
			}
			val = sb.String()
		} else {
			vStart := i
			for i < n && !unicode.IsSpace(rune(s[i])) {
				i++
			}
			val = s[vStart:i]
		}
		val = strings.TrimSpace(val)
		if val == "" {
			continue
		}
		upper := strings.ToUpper(val)
		if !exact && field == "" && !neg && (upper == "AND" || upper == "OR") {
			continue
		}
		if !exact && field == "" && !neg && upper == "NOT" {
			continue
		}
		out = append(out, localSearchTerm{
			Field:         field,
			Value:         val,
			Exact:         exact,
			CaseSensitive: caseSens,
			Wildcard:      !exact && strings.Contains(val, "*"),
			Negated:       neg,
		})
	}
	return out
}

func isFieldChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isKnownLocalSearchField(f string) bool {
	switch f {
	case "prompt", "response", "thought", "tool", "args", "result", "cmd", "command",
		"url", "window", "app", "note", "comment", "title", "session", "repo",
		"branch", "host", "harness", "model", "agent", "in", "has", "is":
		return true
	default:
		return false
	}
}

func localTermSpans(text string, t localSearchTerm) [][2]int {
	if text == "" || t.Value == "" {
		return nil
	}
	src := []rune(text)
	var hay []rune
	var needle []rune
	if t.CaseSensitive {
		hay = src
		needle = []rune(t.Value)
	} else {
		hay = make([]rune, len(src))
		for i, r := range src {
			hay[i] = unicode.ToLower(r)
		}
		needle = []rune(strings.ToLower(t.Value))
	}
	if len(needle) == 0 {
		return nil
	}
	if t.Wildcard {
		return wildcardRuneSpans(hay, needle)
	}
	var spans [][2]int
	for i := 0; i+len(needle) <= len(hay); i++ {
		if runesEqualLocal(hay[i:i+len(needle)], needle) {
			if t.Exact {
				// Require word boundaries on outer alphanumeric chars for quoted exact phrases.
				if i > 0 && isWordRuneLocal(needle[0]) && isWordRuneLocal(hay[i-1]) {
					continue
				}
				end := i + len(needle)
				if end < len(hay) && isWordRuneLocal(needle[len(needle)-1]) && isWordRuneLocal(hay[end]) {
					continue
				}
			}
			spans = append(spans, [2]int{i, i + len(needle)})
			i += len(needle) - 1
		}
	}
	return spans
}

func wildcardRuneSpans(hay, pattern []rune) [][2]int {
	rawParts := strings.Split(string(pattern), "*")
	var parts [][]rune
	for _, p := range rawParts {
		if p != "" {
			parts = append(parts, []rune(p))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	var spans [][2]int
	pos := 0
	for pos < len(hay) {
		idx := indexRunesLocal(hay[pos:], parts[0])
		if idx < 0 {
			break
		}
		start := pos + idx
		cur := start + len(parts[0])
		ok := true
		for pi := 1; pi < len(parts); pi++ {
			sub := indexRunesLocal(hay[cur:], parts[pi])
			if sub < 0 {
				ok = false
				break
			}
			// Keep wildcard match within reasonable token/line window.
			if sub > 120 {
				ok = false
				break
			}
			cur += sub + len(parts[pi])
		}
		if ok {
			spans = append(spans, [2]int{start, cur})
			pos = cur
		} else {
			pos = start + 1
		}
	}
	return spans
}

func indexRunesLocal(hay, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(hay) {
		return -1
	}
	for i := 0; i+len(needle) <= len(hay); i++ {
		if runesEqualLocal(hay[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

func runesEqualLocal(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func isWordRuneLocal(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

// highlightLocalInline highlights matching query terms inline without truncating
// (used for titles, run links, and preview snippets).
func highlightLocalInline(text, query string) []localHLSeg {
	if text == "" {
		return nil
	}
	terms := positiveLocalTerms(query)
	if len(terms) == 0 {
		return []localHLSeg{{Text: text}}
	}
	src := []rune(text)
	marked := make([]bool, len(src))
	any := false
	for _, t := range terms {
		for _, sp := range localTermSpans(text, t) {
			for j := sp[0]; j < sp[1] && j < len(src); j++ {
				marked[j] = true
				any = true
			}
		}
	}
	if !any {
		return []localHLSeg{{Text: text}}
	}
	return collectLocalHLSegs(src, marked, 0, len(src))
}

// highlightLocalExcerpt collapses whitespace, highlights matched terms, and
// crops an excerpt window around the first match.
func highlightLocalExcerpt(text string, terms []localSearchTerm) ([]localHLSeg, bool) {
	collapsed := strings.Join(strings.Fields(text), " ")
	if collapsed == "" {
		return nil, false
	}
	src := []rune(collapsed)
	marked := make([]bool, len(src))
	first := -1
	for _, t := range terms {
		if t.Negated || t.Field == "in" || t.Field == "has" || t.Field == "is" {
			continue
		}
		for _, sp := range localTermSpans(collapsed, t) {
			for j := sp[0]; j < sp[1] && j < len(src); j++ {
				marked[j] = true
			}
			if first < 0 || sp[0] < first {
				first = sp[0]
			}
		}
	}
	if first < 0 {
		return nil, false
	}
	start, end := 0, len(src)
	if first > localExcerptBefore {
		start = first - localExcerptBefore
		for start < first && start > 0 && src[start-1] != ' ' {
			start++
		}
	}
	if end-first > localExcerptAfter {
		end = first + localExcerptAfter
	}
	for end < len(src) && marked[end] {
		end++
	}
	var segs []localHLSeg
	if start > 0 {
		segs = append(segs, localHLSeg{Text: "…"})
	}
	segs = append(segs, collectLocalHLSegs(src, marked, start, end)...)
	if end < len(src) {
		segs = append(segs, localHLSeg{Text: "…"})
	}
	return segs, true
}

func collectLocalHLSegs(src []rune, marked []bool, start, end int) []localHLSeg {
	var segs []localHLSeg
	for i := start; i < end; {
		j := i
		for j < end && marked[j] == marked[i] {
			j++
		}
		seg := localHLSeg{Text: string(src[i:j]), Mark: marked[i]}
		if n := len(segs); n > 0 && !segs[n-1].Mark && !seg.Mark {
			segs[n-1].Text += seg.Text
		} else {
			segs = append(segs, seg)
		}
		i = j
	}
	return segs
}

func positiveLocalTerms(query string) []localSearchTerm {
	all := parseLocalSearchTerms(query)
	out := make([]localSearchTerm, 0, len(all))
	for _, t := range all {
		if t.Negated || t.Field == "in" || t.Field == "has" || t.Field == "is" {
			continue
		}
		out = append(out, t)
	}
	return out
}

type localSearchFieldDoc struct {
	Kind  string
	Field string
	Label string
	Text  string
}

func localFieldMatchesQueryField(kind, field, qField string) bool {
	if qField == "" {
		return true
	}
	switch qField {
	case "prompt":
		return kind == "prompt" || kind == "user_prompt"
	case "response":
		return kind == "assistant_response"
	case "thought":
		return kind == "thought"
	case "tool":
		return field == "tool_name" || kind == "tool_call" || kind == "tool_result"
	case "args":
		return field == "args"
	case "result":
		return field == "result"
	case "cmd", "command":
		return kind == "command" || field == "args"
	case "url":
		return field == "url"
	case "window":
		return field == "window_title"
	case "app":
		return field == "app"
	case "note", "comment":
		return kind == "comment" || kind == "note"
	case "title":
		return field == "run_name" || field == "session_title" || field == "window_title"
	case "session":
		return field == "session_id" || field == "session_title" || field == "conversation_id"
	case "repo":
		return field == "git_repo"
	case "branch":
		return field == "git_branch"
	case "host":
		return field == "hostname"
	case "harness":
		return field == "harness"
	case "model":
		return field == "model"
	case "agent":
		return field == "agent_name" || field == "agent_role"
	default:
		return true
	}
}

func localEventKindLabel(kind, field string) string {
	base := "Event"
	switch kind {
	case "user_prompt":
		base = "User prompt"
	case "assistant_response":
		base = "Response"
	case "thought":
		base = "Thought"
	case "tool_call":
		base = "Tool call"
	case "tool_result":
		base = "Tool result"
	case "subagent":
		base = "Subagent"
	case "command":
		base = "Command"
	default:
		if kind != "" {
			base = strings.ReplaceAll(kind, "_", " ")
		}
	}
	switch field {
	case "tool_name":
		return base + " · tool"
	case "args":
		return base + " · arguments"
	case "result":
		return base + " · result"
	default:
		return base
	}
}

// SearchRunsWithHits filters candidate runs by query/scope and computes a
// highlighted search-hit excerpt for each matching run.
func (s *Store) SearchRunsWithHits(ctx context.Context, runs []RunRecord, query, scope string) ([]RunRecord, map[string]*localSearchHit) {
	terms := parseLocalSearchTerms(query)
	if len(terms) == 0 {
		return runs, nil
	}
	for _, t := range terms {
		if t.Field == "in" && strings.EqualFold(t.Value, "prompts") {
			scope = "prompts"
		}
	}
	matched := make([]RunRecord, 0, len(runs))
	hits := make(map[string]*localSearchHit)

	for _, run := range runs {
		docs := s.collectLocalRunSearchDocs(ctx, run, scope == "prompts")
		hit, ok := matchLocalRunSearchDocs(run, docs, terms)
		if !ok {
			continue
		}
		matched = append(matched, run)
		if hit != nil {
			hits[run.ID] = hit
		}
	}
	return matched, hits
}

func (s *Store) collectLocalRunSearchDocs(ctx context.Context, run RunRecord, promptsOnly bool) []localSearchFieldDoc {
	var docs []localSearchFieldDoc
	add := func(kind, field, label, text string) {
		if strings.TrimSpace(text) != "" {
			docs = append(docs, localSearchFieldDoc{Kind: kind, Field: field, Label: label, Text: text})
		}
	}
	add("prompt", "prompt", "Prompt", run.Prompt)
	add("prompt", "run_name", "Title", run.RunName)
	add("session", "session_title", "Session", run.SessionTitle)
	if promptsOnly {
		return docs
	}
	add("session", "session_id", "Session · ID", run.SessionID)
	add("session", "conversation_id", "Session · conversation", run.ConversationID)
	add("session", "git_repo", "Session · repo", run.GitRepo)
	add("session", "git_branch", "Session · branch", run.GitBranch)
	add("session", "workspace", "Session · workspace", run.Workspace)
	add("harness", "harness", "Harness", run.Harness)
	add("model", "model", "Model", run.Model)
	add("hostname", "hostname", "Hostname", run.Hostname)
	add("agent", "agent_name", "Agent", run.AgentName)
	add("agent", "agent_role", "Agent role", run.AgentRole)

	if events, err := s.ListEvents(ctx, run.ID); err == nil {
		for _, ev := range events {
			if ev.Text != "" {
				add(ev.Kind, "text", localEventKindLabel(ev.Kind, "text"), ev.Text)
			}
			if ev.ToolName != "" {
				add(ev.Kind, "tool_name", localEventKindLabel(ev.Kind, "tool_name"), ev.ToolName)
			}
			if ev.Args != "" {
				add(ev.Kind, "args", localEventKindLabel(ev.Kind, "args"), ev.Args)
			}
			if ev.Result != "" {
				add(ev.Kind, "result", localEventKindLabel(ev.Kind, "result"), ev.Result)
			}
		}
	}
	if frames, err := s.ListFrames(ctx, run.ID); err == nil {
		for _, fr := range frames {
			add("frame", "window_title", "Window", fr.WindowTitle)
			add("frame", "url", "URL", fr.URL)
			add("frame", "app", "App", fr.App)
			add("note", "description", "Agent note", fr.Description)
		}
	}
	if cmts, err := s.ListComments(ctx, run.ID, false); err == nil {
		for _, c := range cmts {
			add("comment", "text", "Comment", c.Text)
		}
	}
	if anns, err := s.ListAnnotations(ctx, run.ID); err == nil {
		for _, ann := range anns {
			for _, n := range ann.Notes {
				add("note", "text", "Pin note", n.Text)
				add("note", "text", "Pinned excerpt", n.SelectedText)
			}
		}
	}
	return docs
}

func matchLocalRunSearchDocs(run RunRecord, docs []localSearchFieldDoc, terms []localSearchTerm) (*localSearchHit, bool) {
	var posTerms []localSearchTerm
	for _, t := range terms {
		switch t.Field {
		case "in":
			continue
		case "has":
			want := strings.ToLower(t.Value)
			var ok bool
			switch want {
			case "screenshots", "shots", "frames":
				ok = run.FrameCount > 0
			case "errors":
				ok = strings.EqualFold(run.Outcome, "error") || strings.EqualFold(run.Status, "error") || strings.EqualFold(run.Status, "failed")
			default:
				ok = true
			}
			if t.Negated {
				ok = !ok
			}
			if !ok {
				return nil, false
			}
			continue
		case "is":
			want := strings.ToLower(t.Value)
			var ok bool
			switch want {
			case "running", "live":
				ok = !run.Finalized
			case "killed":
				ok = run.Killed
			case "background", "bg", "subagent":
				ok = run.IsBackground
			default:
				ok = true
			}
			if t.Negated {
				ok = !ok
			}
			if !ok {
				return nil, false
			}
			continue
		}

		matched := false
		for _, d := range docs {
			if !localFieldMatchesQueryField(d.Kind, d.Field, t.Field) {
				continue
			}
			if len(localTermSpans(d.Text, t)) > 0 {
				matched = true
				break
			}
		}
		if t.Negated {
			if matched {
				return nil, false
			}
		} else {
			if !matched {
				return nil, false
			}
			posTerms = append(posTerms, t)
		}
	}

	if len(posTerms) == 0 {
		return nil, true
	}

	// Pick the best document field to display as the highlighted snippet:
	// prefer a doc matching the most positive terms, breaking ties in document priority order
	// (Prompt -> Title -> Session -> Trace Events -> Frames -> Comments/Annotations).
	bestIdx := -1
	bestScore := 0
	for i, d := range docs {
		score := 0
		for _, t := range posTerms {
			if localFieldMatchesQueryField(d.Kind, d.Field, t.Field) && len(localTermSpans(d.Text, t)) > 0 {
				score++
			}
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return nil, true
	}
	chosen := docs[bestIdx]
	scoped := make([]localSearchTerm, 0, len(posTerms))
	for _, t := range posTerms {
		if localFieldMatchesQueryField(chosen.Kind, chosen.Field, t.Field) {
			scoped = append(scoped, t)
		}
	}
	segs, ok := highlightLocalExcerpt(chosen.Text, scoped)
	if !ok {
		segs, _ = highlightLocalExcerpt(chosen.Text, posTerms)
	}
	if len(segs) == 0 {
		return nil, true
	}
	return &localSearchHit{
		Label: chosen.Label,
		Segs:  segs,
	}, true
}
