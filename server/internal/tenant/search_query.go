package tenant

import (
	"strings"
	"unicode"
)

const (
	maxSearchTerms    = 16
	maxSearchTermLen  = 128
	maxSearchQueryLen = 400
	maxSearchDepth    = 8
)

type searchNodeKind int

const (
	searchNodeTerm searchNodeKind = iota
	searchNodeAnd
	searchNodeOr
	searchNodeNot
)

// SearchTermSpec describes one leaf predicate in a parsed search query.
type SearchTermSpec struct {
	// Field is the canonical lowercase qualifier name, or "" for unqualified search.
	Field string
	// Value is the unquoted term value.
	Value string
	// Exact is true when wrapped in double quotes ("...") or when case: is used.
	Exact bool
	// CaseSensitive is true for case:... terms.
	CaseSensitive bool
	// Wildcard is true when an unquoted term contains an interior or leading '*'.
	Wildcard bool
	// Prefix is true for standard unquoted word search (including trailing '*').
	Prefix bool
}

// SearchExpr is a boolean expression tree over SearchTermSpec leaves.
type SearchExpr struct {
	Kind  searchNodeKind
	Term  SearchTermSpec
	Left  *SearchExpr
	Right *SearchExpr
}

// ParsedSearchQuery is the parsed representation of a user search string.
type ParsedSearchQuery struct {
	Raw      string
	Root     *SearchExpr
	Scope    string // optional top-level in:<scope> modifier (prompts, responses, thoughts, tools, commands, frames)
	HasTerms bool
}

// HighlightNeedle describes one positive match rule for excerpt/UI highlighting.
type HighlightNeedle struct {
	Value         string
	Exact         bool
	CaseSensitive bool
	Wildcard      bool
	Field         string
}

var fieldAliases = map[string]string{
	"prompt":       "prompt",
	"prompts":      "prompt",
	"response":     "response",
	"responses":    "response",
	"reply":        "response",
	"assistant":    "response",
	"thought":      "thought",
	"thoughts":     "thought",
	"thinking":     "thought",
	"tool":         "tool",
	"tools":        "tool",
	"args":         "args",
	"arg":          "args",
	"result":       "result",
	"output":       "result",
	"cmd":          "cmd",
	"command":      "cmd",
	"commands":     "cmd",
	"shell":        "cmd",
	"cwd":          "cwd",
	"dir":          "cwd",
	"url":          "url",
	"window":       "window",
	"app":          "app",
	"note":         "note",
	"notes":        "note",
	"desc":         "note",
	"title":        "title",
	"name":         "title",
	"session":      "session",
	"conv":         "conv",
	"conversation": "conv",
	"repo":         "repo",
	"branch":       "branch",
	"host":         "host",
	"hostname":     "host",
	"author":       "author",
	"owner":        "author",
	"user":         "author",
	"from":         "author",
	"harness":      "harness",
	"model":        "model",
	"agent":        "agent",
	"case":         "case",
	"in":           "in",
	"has":          "has",
	"is":           "is",
	"status":       "is",
}

func normalizeInScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "prompt", "prompts":
		return "prompts"
	case "response", "responses", "reply", "replies", "assistant":
		return "responses"
	case "thought", "thoughts", "thinking":
		return "thoughts"
	case "tool", "tools":
		return "tools"
	case "cmd", "cmds", "command", "commands", "shell":
		return "commands"
	case "frame", "frames", "screenshot", "screenshots", "screen":
		return "frames"
	default:
		return ""
	}
}

type queryTokKind int

const (
	qTokWord queryTokKind = iota
	qTokQuoted
	qTokFieldWord
	qTokFieldQuoted
	qTokFieldGroup
	qTokAnd
	qTokOr
	qTokNot
	qTokMinus
	qTokLParen
	qTokRParen
)

type queryTok struct {
	kind  queryTokKind
	field string
	val   string
}

func tokenizeSearchQuery(raw string) []queryTok {
	r := []rune(raw)
	n := len(r)
	var toks []queryTok
	openParens := 0
	i := 0

	readQuoted := func() string {
		// r[i] is '"'
		i++
		var b strings.Builder
		for i < n {
			ch := r[i]
			if ch == '\\' && i+1 < n && (r[i+1] == '"' || r[i+1] == '\\') {
				b.WriteRune(r[i+1])
				i += 2
				continue
			}
			if ch == '"' {
				i++
				break
			}
			b.WriteRune(ch)
			i++
		}
		return b.String()
	}

	readWord := func() string {
		start := i
		localParen := 0
		for i < n {
			ch := r[i]
			if unicode.IsSpace(ch) {
				break
			}
			if ch == '(' {
				localParen++
				i++
				continue
			}
			if ch == ')' {
				if localParen > 0 {
					localParen--
					i++
					continue
				}
				if openParens > 0 {
					break
				}
				i++
				continue
			}
			i++
		}
		return string(r[start:i])
	}

	for i < n {
		for i < n && unicode.IsSpace(r[i]) {
			i++
		}
		if i >= n {
			break
		}
		ch := r[i]

		if ch == '(' {
			openParens++
			toks = append(toks, queryTok{kind: qTokLParen})
			i++
			continue
		}
		if ch == ')' {
			if openParens > 0 {
				openParens--
				toks = append(toks, queryTok{kind: qTokRParen})
				i++
				continue
			}
			// Unmatched ')' — skip cleanly if other tokens exist, or fall through as word.
			i++
			continue
		}
		if ch == '"' {
			val := readQuoted()
			toks = append(toks, queryTok{kind: qTokQuoted, val: val})
			continue
		}
		// Leading single '-' immediately followed by a non-space, non-'-' rune is negation.
		// Double-dash flags like --port=9222 stay normal literal search terms.
		if ch == '-' && i+1 < n && !unicode.IsSpace(r[i+1]) && r[i+1] != '-' {
			toks = append(toks, queryTok{kind: qTokMinus})
			i++
			continue
		}

		// Check for known field qualifier prefix: <ident>: followed by ", (, or non-space value.
		if unicode.IsLetter(ch) {
			j := i
			for j < n && unicode.IsLetter(r[j]) {
				j++
			}
			if j < n && r[j] == ':' {
				cand := strings.ToLower(string(r[i:j]))
				if canon, ok := fieldAliases[cand]; ok {
					after := j + 1
					if after < n && !unicode.IsSpace(r[after]) {
						if r[after] == '"' {
							i = after
							val := readQuoted()
							toks = append(toks, queryTok{kind: qTokFieldQuoted, field: canon, val: val})
							continue
						}
						if r[after] == '(' {
							i = after + 1
							openParens++
							toks = append(toks, queryTok{kind: qTokFieldGroup, field: canon})
							continue
						}
						i = after
						val := readWord()
						toks = append(toks, queryTok{kind: qTokFieldWord, field: canon, val: val})
						continue
					}
				}
			}
		}

		w := readWord()
		switch w {
		case "AND":
			toks = append(toks, queryTok{kind: qTokAnd})
		case "OR":
			toks = append(toks, queryTok{kind: qTokOr})
		case "NOT":
			toks = append(toks, queryTok{kind: qTokNot})
		default:
			toks = append(toks, queryTok{kind: qTokWord, val: w})
		}
	}
	return toks
}

type queryParser struct {
	toks       []queryTok
	pos        int
	termCount  int
	scope      string
	depth      int
	forcedFlds []string
}

func (p *queryParser) curField() string {
	if len(p.forcedFlds) == 0 {
		return ""
	}
	return p.forcedFlds[len(p.forcedFlds)-1]
}

func (p *queryParser) peek() (queryTok, bool) {
	if p.pos >= len(p.toks) {
		return queryTok{}, false
	}
	return p.toks[p.pos], true
}

func (p *queryParser) next() (queryTok, bool) {
	if p.pos >= len(p.toks) {
		return queryTok{}, false
	}
	t := p.toks[p.pos]
	p.pos++
	return t, true
}

func (p *queryParser) parseOr() *SearchExpr {
	left := p.parseAnd()
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != qTokOr {
			break
		}
		p.next()
		right := p.parseAnd()
		if left == nil {
			left = right
		} else if right != nil {
			left = &SearchExpr{Kind: searchNodeOr, Left: left, Right: right}
		}
	}
	return left
}

func (p *queryParser) parseAnd() *SearchExpr {
	var left *SearchExpr
	for {
		tok, ok := p.peek()
		if !ok || tok.kind == qTokOr || tok.kind == qTokRParen {
			break
		}
		if tok.kind == qTokAnd {
			p.next()
			continue
		}
		right := p.parseUnary()
		if right == nil {
			continue
		}
		if left == nil {
			left = right
		} else {
			left = &SearchExpr{Kind: searchNodeAnd, Left: left, Right: right}
		}
	}
	return left
}

func (p *queryParser) parseUnary() *SearchExpr {
	tok, ok := p.peek()
	if !ok {
		return nil
	}
	if tok.kind == qTokMinus || tok.kind == qTokNot {
		p.next()
		inner := p.parseUnary()
		if inner == nil {
			return nil
		}
		return &SearchExpr{Kind: searchNodeNot, Left: inner}
	}
	return p.parsePrimary()
}

func (p *queryParser) parsePrimary() *SearchExpr {
	tok, ok := p.next()
	if !ok {
		return nil
	}
	switch tok.kind {
	case qTokLParen:
		if p.depth >= maxSearchDepth {
			return p.parseOr()
		}
		p.depth++
		inner := p.parseOr()
		p.depth--
		if nextTok, ok := p.peek(); ok && nextTok.kind == qTokRParen {
			p.next()
		}
		return inner

	case qTokFieldGroup:
		if p.depth >= maxSearchDepth {
			return nil
		}
		p.depth++
		p.forcedFlds = append(p.forcedFlds, tok.field)
		inner := p.parseOr()
		p.forcedFlds = p.forcedFlds[:len(p.forcedFlds)-1]
		p.depth--
		if nextTok, ok := p.peek(); ok && nextTok.kind == qTokRParen {
			p.next()
		}
		return inner

	case qTokQuoted:
		return p.makeTermNode(p.curField(), tok.val, true)

	case qTokFieldQuoted:
		return p.makeTermNode(tok.field, tok.val, true)

	case qTokFieldWord:
		if tok.field == "in" && len(p.forcedFlds) == 0 && p.depth == 0 {
			if sc := normalizeInScope(tok.val); sc != "" {
				p.scope = sc
				return nil
			}
		}
		return p.makeTermNode(tok.field, tok.val, false)

	case qTokWord:
		return p.makeTermNode(p.curField(), tok.val, false)

	default:
		return nil
	}
}

func trimTermLen(s string) string {
	if r := []rune(s); len(r) > maxSearchTermLen {
		return string(r[:maxSearchTermLen])
	}
	return s
}

func (p *queryParser) makeTermNode(field, val string, quoted bool) *SearchExpr {
	if p.termCount >= maxSearchTerms {
		return nil
	}
	val = trimTermLen(val)
	if field == "case" {
		if strings.TrimSpace(val) == "" {
			return nil
		}
		p.termCount++
		return &SearchExpr{
			Kind: searchNodeTerm,
			Term: SearchTermSpec{
				Field:         "",
				Value:         val,
				Exact:         true,
				CaseSensitive: true,
			},
		}
	}
	if field == "in" {
		if sc := normalizeInScope(val); sc != "" {
			p.termCount++
			return &SearchExpr{
				Kind: searchNodeTerm,
				Term: SearchTermSpec{Field: "in", Value: sc, Exact: true},
			}
		}
		return nil
	}
	if field == "has" || field == "is" {
		v := strings.ToLower(strings.TrimSpace(val))
		if v == "" {
			return nil
		}
		p.termCount++
		return &SearchExpr{
			Kind: searchNodeTerm,
			Term: SearchTermSpec{Field: field, Value: v, Exact: true},
		}
	}
	if quoted {
		if val == "" {
			return nil
		}
		p.termCount++
		return &SearchExpr{
			Kind: searchNodeTerm,
			Term: SearchTermSpec{
				Field: field,
				Value: val,
				Exact: true,
			},
		}
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return nil
	}
	// Handle unquoted wildcards (*).
	if strings.Contains(val, "*") {
		trimmed := strings.TrimRight(val, "*")
		if trimmed == "" {
			// Pure "*" — ignore cleanly.
			return nil
		}
		if !strings.Contains(trimmed, "*") {
			// Trailing wildcard only (e.g. "tax*") → standard prefix match on "tax".
			val = trimmed
			if field == "" && !hasWordRune(val) {
				return nil
			}
			p.termCount++
			return &SearchExpr{
				Kind: searchNodeTerm,
				Term: SearchTermSpec{
					Field:  field,
					Value:  val,
					Prefix: true,
				},
			}
		}
		// Leading or interior wildcard (e.g. "*_spec.rb", "tax*go", "*timeout*").
		p.termCount++
		return &SearchExpr{
			Kind: searchNodeTerm,
			Term: SearchTermSpec{
				Field:    field,
				Value:    val,
				Wildcard: true,
			},
		}
	}

	// Plain unquoted term.
	if field == "" && !hasWordRune(val) {
		return nil
	}
	p.termCount++
	return &SearchExpr{
		Kind: searchNodeTerm,
		Term: SearchTermSpec{
			Field:  field,
			Value:  val,
			Prefix: true,
		},
	}
}

// ParseSearchQuery parses raw into a structured boolean search query.
// It never returns an error on malformed user syntax; unmatched quotes,
// parentheses, or dangling operators degrade gracefully.
func ParseSearchQuery(raw string) (ParsedSearchQuery, bool) {
	cleaned := cleanSearchQuery(raw)
	if cleaned == "" {
		return ParsedSearchQuery{}, false
	}
	toks := tokenizeSearchQuery(cleaned)
	p := &queryParser{toks: toks}
	root := p.parseOr()
	// Drain any stray tokens after an unmatched ')'.
	for p.pos < len(p.toks) {
		tok, _ := p.peek()
		if tok.kind == qTokRParen {
			p.next()
			continue
		}
		extra := p.parseOr()
		if extra == nil {
			p.next()
			continue
		}
		if root == nil {
			root = extra
		} else {
			root = &SearchExpr{Kind: searchNodeAnd, Left: root, Right: extra}
		}
	}

	if root == nil && p.scope != "" {
		// Standalone scope filter like "in:commands" matches runs that have that content kind.
		root = &SearchExpr{
			Kind: searchNodeTerm,
			Term: SearchTermSpec{Field: "in", Value: p.scope, Exact: true},
		}
	}
	if root == nil {
		// Punctuation-only query (e.g. "++") falls back to case-insensitive substring match.
		root = &SearchExpr{
			Kind: searchNodeTerm,
			Term: SearchTermSpec{Value: cleaned, Exact: true},
		}
	}
	return ParsedSearchQuery{
		Raw:      cleaned,
		Root:     root,
		Scope:    p.scope,
		HasTerms: true,
	}, true
}

func cleanSearchQuery(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if runes := []rune(s); len(runes) > maxSearchQueryLen {
		s = string(runes[:maxSearchQueryLen])
	}
	return s
}

// PositiveTerms returns all positive (non-negated) text SearchTermSpecs in q.
func (q ParsedSearchQuery) PositiveTerms() []SearchTermSpec {
	var out []SearchTermSpec
	collectPositiveTerms(q.Root, false, &out)
	return out
}

func collectPositiveTerms(n *SearchExpr, negated bool, out *[]SearchTermSpec) {
	if n == nil {
		return
	}
	switch n.Kind {
	case searchNodeNot:
		collectPositiveTerms(n.Left, !negated, out)
	case searchNodeAnd, searchNodeOr:
		collectPositiveTerms(n.Left, negated, out)
		collectPositiveTerms(n.Right, negated, out)
	case searchNodeTerm:
		if negated {
			return
		}
		if n.Term.Field == "has" || n.Term.Field == "is" || n.Term.Field == "in" {
			return
		}
		*out = append(*out, n.Term)
	}
}

// HighlightNeedles returns the positive needles to highlight for query.
func HighlightNeedles(query string) []HighlightNeedle {
	pq, ok := ParseSearchQuery(query)
	if !ok {
		return nil
	}
	terms := pq.PositiveTerms()
	seen := make(map[string]bool, len(terms))
	out := make([]HighlightNeedle, 0, len(terms))
	for _, t := range terms {
		if t.Value == "" {
			continue
		}
		key := t.Field + "\x00" + strings.ToLower(t.Value)
		if t.CaseSensitive {
			key = t.Field + "\x01" + t.Value
		}
		if t.Exact {
			key += "\x02E"
		}
		if t.Wildcard {
			key += "\x02W"
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, HighlightNeedle{
			Value:         t.Value,
			Exact:         t.Exact,
			CaseSensitive: t.CaseSensitive,
			Wildcard:      t.Wildcard,
			Field:         t.Field,
		})
	}
	return out
}

// isWordRune reports whether r is a Unicode letter or digit.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// ExactMatchSpans returns all [start, end) rune index spans in src where needle
// matches with alphanumeric word-boundary enforcement on alphanumeric edges.
func ExactMatchSpans(src []rune, needle string, caseSensitive bool) [][2]int {
	if len(src) == 0 || needle == "" {
		return nil
	}
	nRunes := []rune(needle)
	nLen := len(nRunes)
	if nLen == 0 || nLen > len(src) {
		return nil
	}
	hay := src
	pat := nRunes
	if !caseSensitive {
		hay = make([]rune, len(src))
		for i, r := range src {
			hay[i] = unicode.ToLower(r)
		}
		pat = make([]rune, nLen)
		for i, r := range nRunes {
			pat[i] = unicode.ToLower(r)
		}
	}
	needLeft := isWordRune(pat[0])
	needRight := isWordRune(pat[nLen-1])

	var spans [][2]int
	for i := 0; i+nLen <= len(hay); i++ {
		if needLeft && i > 0 && isWordRune(hay[i-1]) {
			continue
		}
		if needRight && i+nLen < len(hay) && isWordRune(hay[i+nLen]) {
			continue
		}
		match := true
		for j := 0; j < nLen; j++ {
			if hay[i+j] != pat[j] {
				match = false
				break
			}
		}
		if match {
			spans = append(spans, [2]int{i, i + nLen})
		}
	}
	return spans
}

// WildcardMatchSpans finds spans matching a '*' wildcard pattern (case-insensitive).
// To keep highlights concise, interior '*' matches non-whitespace characters first;
// if none exist, falls back to matching each non-empty literal segment.
func WildcardMatchSpans(src []rune, pattern string) [][2]int {
	if len(src) == 0 || pattern == "" {
		return nil
	}
	rawParts := strings.Split(strings.ToLower(pattern), "*")
	var parts [][]rune
	for _, part := range rawParts {
		if part != "" {
			parts = append(parts, []rune(part))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	low := make([]rune, len(src))
	for i, r := range src {
		low[i] = unicode.ToLower(r)
	}
	if len(parts) == 1 {
		p := parts[0]
		var out [][2]int
		for i := 0; i+len(p) <= len(low); i++ {
			if matchRunesAt(low, i, p) {
				out = append(out, [2]int{i, i + len(p)})
			}
		}
		return out
	}

	// Try matching all parts in order within a single non-whitespace token first.
	var spans [][2]int
	i := 0
	for i < len(low) {
		for i < len(low) && unicode.IsSpace(low[i]) {
			i++
		}
		tokStart := i
		for i < len(low) && !unicode.IsSpace(low[i]) {
			i++
		}
		tokEnd := i
		if tokStart == tokEnd {
			continue
		}
		// Find first part inside [tokStart, tokEnd) and chain remaining parts.
		cur := tokStart
		firstStart := -1
		ok := true
		for pi, p := range parts {
			idx := indexRunes(low[cur:tokEnd], p)
			if idx < 0 {
				ok = false
				break
			}
			if pi == 0 {
				firstStart = cur + idx
			}
			cur = cur + idx + len(p)
		}
		if ok && firstStart >= 0 {
			spans = append(spans, [2]int{firstStart, cur})
		}
	}
	if len(spans) > 0 {
		return spans
	}
	// Fallback: highlight each literal part if matched across whitespace.
	cur := 0
	var fallback [][2]int
	for _, p := range parts {
		idx := indexRunes(low[cur:], p)
		if idx < 0 {
			return nil
		}
		fallback = append(fallback, [2]int{cur + idx, cur + idx + len(p)})
		cur += idx + len(p)
	}
	return fallback
}

func matchRunesAt(hay []rune, pos int, needle []rune) bool {
	if pos+len(needle) > len(hay) {
		return false
	}
	for i := range needle {
		if hay[pos+i] != needle[i] {
			return false
		}
	}
	return true
}

func indexRunes(hay, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(hay) {
		return -1
	}
	for i := 0; i+len(needle) <= len(hay); i++ {
		if matchRunesAt(hay, i, needle) {
			return i
		}
	}
	return -1
}

// PrefixMatchSpans returns all [start, end) rune index spans in src where needle
// matches case-insensitively at a word boundary when needle starts with a word rune.
func PrefixMatchSpans(src []rune, needle string) [][2]int {
	if len(src) == 0 || needle == "" {
		return nil
	}
	nRunes := []rune(strings.ToLower(needle))
	nLen := len(nRunes)
	if nLen == 0 || nLen > len(src) {
		return nil
	}
	low := make([]rune, len(src))
	for i, r := range src {
		low[i] = unicode.ToLower(r)
	}
	needLeft := isWordRune(nRunes[0])
	var spans [][2]int
	for i := 0; i+nLen <= len(low); i++ {
		if needLeft && i > 0 && isWordRune(low[i-1]) {
			continue
		}
		if matchRunesAt(low, i, nRunes) {
			spans = append(spans, [2]int{i, i + nLen})
		}
	}
	return spans
}

// TextMatchesTerm reports whether text satisfies a single SearchTermSpec.
func TextMatchesTerm(text string, spec SearchTermSpec) bool {
	if text == "" || spec.Value == "" {
		return false
	}
	if spec.Exact {
		return len(ExactMatchSpans([]rune(text), spec.Value, spec.CaseSensitive)) > 0
	}
	if spec.Wildcard {
		low := strings.ToLower(text)
		parts := strings.Split(strings.ToLower(spec.Value), "*")
		cur := 0
		for _, part := range parts {
			if part == "" {
				continue
			}
			idx := strings.Index(low[cur:], part)
			if idx < 0 {
				return false
			}
			cur += idx + len(part)
		}
		return true
	}
	// Standard unquoted prefix/word match: match full term at a word boundary first,
	// otherwise verify every alphanumeric part matches at a word boundary (matching
	// FTS5/tsvector tokenization semantics).
	src := []rune(text)
	if len(PrefixMatchSpans(src, spec.Value)) > 0 {
		return true
	}
	parts := wordParts(spec.Value)
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if len(PrefixMatchSpans(src, part)) == 0 {
			return false
		}
	}
	return true
}

// HitMatchesQueryField reports whether a SearchHit (Kind, Field) belongs to a
// canonical search query field qualifier (such as "prompt", "tool", "cmd", etc.).
// An empty queryField matches every hit.
func HitMatchesQueryField(kind, field, queryField string) bool {
	if queryField == "" {
		return true
	}
	switch queryField {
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
	case "cmd":
		return kind == "command" || field == "command" || field == "shell"
	case "cwd":
		return field == "cwd" || field == "workspace"
	case "url":
		return field == "url"
	case "window":
		return field == "window_title"
	case "app":
		return field == "app" || field == "source"
	case "note":
		return kind == "note" || field == "description" || field == "note"
	case "title":
		return kind == "name" || field == "name" || field == "session_title" || field == "title"
	case "session":
		return kind == "session" || field == "session_id" || field == "conversation_id" || field == "session_title"
	case "conv":
		return field == "conversation_id" || field == "session_id"
	case "repo":
		return field == "git_repo"
	case "branch":
		return field == "git_branch"
	case "host":
		return kind == "hostname" || field == "hostname"
	case "author":
		return kind == "author" || field == "owner_email"
	case "harness":
		return kind == "harness" || field == "harness"
	case "model":
		return kind == "model" || field == "model"
	case "agent":
		return kind == "subagent" || field == "agent_name" || field == "agent_role"
	default:
		return true
	}
}
