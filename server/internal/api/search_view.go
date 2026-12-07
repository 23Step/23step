package api

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/23Step/23step/server/internal/tenant"
)

const searchSyntaxGuideHTML = `<details class="search-syntax-pop"><summary>Search syntax</summary><div class="steps-guide-grid search-syntax-grid">` +
	`<div class="guide-item"><strong>Exact phrase &amp; case</strong><span>Wrap in quotes for exact words/phrases: <code>"checkout tax"</code>, <code>"exit_code: 1"</code>. Case-sensitive: <code>case:"HTTPServer"</code>.</span></div>` +
	`<div class="guide-item"><strong>Boolean &amp; exclude</strong><span>Implicit AND across terms. Use <code>OR</code>, <code>(...)</code>, <code>-word</code>, <code>-"phrase"</code>, or <code>NOT</code>: <code>(stripe OR billing) -test</code>.</span></div>` +
	`<div class="guide-item"><strong>Field filters</strong><span>Scope to fields: <code>prompt:</code> <code>response:</code> <code>thought:</code> <code>tool:</code> <code>args:</code> <code>result:</code> <code>cmd:</code> <code>cwd:</code> <code>url:</code> <code>window:</code> <code>app:</code> <code>note:</code> <code>title:</code> <code>session:</code> <code>repo:</code> <code>branch:</code> <code>host:</code> <code>author:</code> <code>harness:</code> <code>model:</code> <code>agent:</code>.</span></div>` +
	`<div class="guide-item"><strong>Wildcards &amp; status</strong><span>Use <code>*</code> wildcards like <code>*_spec.rb</code> or <code>deploy/*payments</code>. Filter state with <code>has:errors</code>, <code>has:screenshots</code>, <code>is:running</code>, <code>is:killed</code>, <code>is:background</code>, <code>in:prompts</code>.</span></div>` +
	`</div></details>`

func appendQueryParam(base, query string) string {
	if query == "" {
		return base
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + url.Values{"q": {query}}.Encode()
}

// searchHitView is the matched text shown under a step or session title.
type searchHitView struct {
	Label    string  `json:"label"`
	Segs     []hlSeg `json:"segs"`
	RunID    string  `json:"run_id,omitempty"`
	RunLabel string  `json:"run_label,omitempty"`
	RunHref  string  `json:"run_href,omitempty"`
}

// hlSeg is one run of excerpt text. Mark is a matched span.
type hlSeg struct {
	Text string `json:"text"`
	Mark bool   `json:"mark,omitempty"`
}

const (
	excerptBefore = 70
	excerptAfter  = 170
)

var hitLabels = map[string]string{
	"prompt": "Prompt", "user_prompt": "User prompt", "assistant_response": "Response",
	"thought": "Thought", "tool_call": "Tool call", "tool_result": "Tool result",
	"subagent": "Subagent", "session": "Session", "command": "Command",
	"note": "Agent note", "name": "Name", "hostname": "Hostname",
	"author": "Author", "harness": "Harness", "model": "Model",
}

var frameFieldLabels = map[string]string{
	"url": "URL", "window_title": "Window", "app": "App", "title": "Title", "hostname": "Hostname",
}

func hitLabel(h tenant.SearchHit) string {
	if h.Kind == "frame" {
		if l, ok := frameFieldLabels[h.Field]; ok {
			return l
		}
		return "Screenshot"
	}
	label, ok := hitLabels[h.Kind]
	if !ok {
		label = strings.ReplaceAll(h.Kind, "_", " ")
	}
	switch h.Field {
	case "args":
		label += " · arguments"
	case "result":
		label += " · result"
	case "tool_name":
		label += " · tool"
	case "cwd":
		label += " · directory"
	case "shell":
		label += " · shell"
	case "session_id":
		label += " · ID"
	case "conversation_id":
		label += " · conversation"
	case "git_repo":
		label += " · repo"
	case "git_branch":
		label += " · branch"
	case "workspace":
		label += " · workspace"
	}
	return label
}

func newSearchHitView(h tenant.SearchHit, query string) *searchHitView {
	all := searchNeedles(query)
	scoped := filterNeedlesForHit(all, h)
	segs := highlight(h.Text, scoped)
	if !hasMarkedSeg(segs) && len(scoped) != len(all) {
		segs = highlight(h.Text, all)
	}
	if len(segs) == 0 {
		return nil
	}
	return &searchHitView{Label: hitLabel(h), Segs: segs}
}

func hasMarkedSeg(segs []hlSeg) bool {
	for _, s := range segs {
		if s.Mark {
			return true
		}
	}
	return false
}

// searchNeedles returns the positive highlight specs parsed from query.
func searchNeedles(query string) []tenant.HighlightNeedle {
	needles := tenant.HighlightNeedles(query)
	if len(needles) == 0 {
		if q := strings.TrimSpace(query); q != "" {
			if _, ok := tenant.ParseSearchQuery(q); !ok {
				return []tenant.HighlightNeedle{{Value: q}}
			}
		}
	}
	return needles
}

func filterNeedlesForHit(all []tenant.HighlightNeedle, h tenant.SearchHit) []tenant.HighlightNeedle {
	if len(all) == 0 {
		return nil
	}
	out := make([]tenant.HighlightNeedle, 0, len(all))
	for _, n := range all {
		if n.Field == "" || tenant.HitMatchesQueryField(h.Kind, h.Field, n.Field) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return all
	}
	return out
}

// highlight cuts an excerpt of text around the first match and splits it
// into marked and unmarked segments. Whitespace is collapsed.
func highlight(text string, needles []tenant.HighlightNeedle) []hlSeg {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return nil
	}
	src := []rune(text)
	low := make([]rune, len(src))
	for i, r := range src {
		low[i] = unicode.ToLower(r)
	}
	marked := make([]bool, len(src))
	first := -1

	markSpan := func(start, end int) {
		if start < 0 {
			start = 0
		}
		if end > len(src) {
			end = len(src)
		}
		if start >= end {
			return
		}
		for j := start; j < end; j++ {
			marked[j] = true
		}
		if first < 0 || start < first {
			first = start
		}
	}

	markSubstr := func(needle string) bool {
		nr := []rune(strings.ToLower(needle))
		if len(nr) == 0 || len(nr) > len(low) {
			return false
		}
		hit := false
		for i := 0; i+len(nr) <= len(low); i++ {
			if runesEqual(low[i:i+len(nr)], nr) {
				markSpan(i, i+len(nr))
				hit = true
			}
		}
		return hit
	}

	for _, n := range needles {
		if n.Value == "" {
			continue
		}
		if n.Exact {
			for _, sp := range tenant.ExactMatchSpans(src, n.Value, n.CaseSensitive) {
				markSpan(sp[0], sp[1])
			}
			continue
		}
		if n.Wildcard {
			for _, sp := range tenant.WildcardMatchSpans(src, n.Value) {
				markSpan(sp[0], sp[1])
			}
			continue
		}
		// Standard unquoted prefix/word term.
		if spans := tenant.PrefixMatchSpans(src, n.Value); len(spans) > 0 {
			for _, sp := range spans {
				markSpan(sp[0], sp[1])
			}
			continue
		}
		partHit := false
		for _, part := range strings.FieldsFunc(n.Value, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if part == "" {
				continue
			}
			for _, sp := range tenant.PrefixMatchSpans(src, part) {
				markSpan(sp[0], sp[1])
				partHit = true
			}
		}
		if !partHit {
			// Fallback for plain substring-matched columns (e.g. author:da in ada@example.com).
			markSubstr(n.Value)
		}
	}

	start, end := 0, len(src)
	if first > excerptBefore {
		start = first - excerptBefore
		for start < first && start > 0 && src[start-1] != ' ' {
			start++
		}
	}
	if anchor := max(first, 0); end-anchor > excerptAfter {
		end = anchor + excerptAfter
	}
	// Do not cut a marked span in half at the end.
	for end < len(src) && marked[end] {
		end++
	}
	var segs []hlSeg
	if start > 0 {
		segs = append(segs, hlSeg{Text: "…"})
	}
	for i := start; i < end; {
		j := i
		for j < end && marked[j] == marked[i] {
			j++
		}
		seg := hlSeg{Text: string(src[i:j]), Mark: marked[i]}
		if n := len(segs); n > 0 && !segs[n-1].Mark && !seg.Mark {
			segs[n-1].Text += seg.Text
		} else {
			segs = append(segs, seg)
		}
		i = j
	}
	if end < len(src) {
		if n := len(segs); n > 0 && !segs[n-1].Mark {
			segs[n-1].Text += "…"
		} else {
			segs = append(segs, hlSeg{Text: "…"})
		}
	}
	return segs
}

func runesEqual(a, b []rune) bool {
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
