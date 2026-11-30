package contract

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	reAgyMentionHeader   = regexp.MustCompile(`^@\[(.+)\]\s+is\s+an?\s+\[([^\]]+)\]\s*:\s*$`)
	reAgyFallbackHeader  = regexp.MustCompile(`^@\[(.+)\](?:\s*\([^)]*\))?\s*:\s*$`)
	reAgyMetaField       = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9 _-]{0,31}):(?:\s*(.*))?$`)
	reCursorWrapperBlock = regexp.MustCompile(`(?s)<(?:timestamp|image_files|attached_files|open_files|cursor_position|ide_opened_file|ide_selection)\b[^>]*>.*?</(?:timestamp|image_files|attached_files|open_files|cursor_position|ide_opened_file|ide_selection)>`)
)

type agyMentionInfo struct {
	item  string
	kind  string
	url   string
	uri   string
	title string
	path  string
}

func isMultiLineMetaField(keyLower string) bool {
	switch keyLower {
	case "description", "content", "body", "snippet", "summary", "text", "diff", "transcript", "instructions", "preview":
		return true
	default:
		return false
	}
}

func parseAgyMentionsFromMetadata(meta string) []agyMentionInfo {
	if !strings.Contains(meta, "@[") {
		return nil
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(meta, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(norm, "\n")
	inMentionSection := false
	var out []agyMentionInfo
	var cur *agyMentionInfo
	readingFields := false

	flush := func() {
		if cur != nil && cur.item != "" {
			out = append(out, *cur)
		}
		cur = nil
		readingFields = false
	}

	for _, rawLn := range lines {
		trimmed := strings.TrimSpace(rawLn)
		if strings.Contains(trimmed, "mentioned some items in the form @[ITEM]") {
			inMentionSection = true
			continue
		}
		if m := reAgyMentionHeader.FindStringSubmatch(trimmed); m != nil {
			flush()
			inMentionSection = true
			cur = &agyMentionInfo{
				item: m[1],
				kind: strings.TrimSpace(m[2]),
			}
			readingFields = true
			continue
		}
		if inMentionSection {
			if m := reAgyFallbackHeader.FindStringSubmatch(trimmed); m != nil {
				flush()
				cur = &agyMentionInfo{item: m[1]}
				readingFields = true
				continue
			}
		}
		if cur == nil || !readingFields {
			continue
		}
		if trimmed == "" {
			continue
		}
		fm := reAgyMetaField.FindStringSubmatch(rawLn)
		if fm == nil {
			readingFields = false
			continue
		}
		k := strings.ToLower(strings.TrimSpace(fm[1]))
		v := strings.TrimSpace(fm[2])
		if isMultiLineMetaField(k) {
			readingFields = false
			continue
		}
		switch k {
		case "url":
			if cur.url == "" {
				cur.url = v
			}
		case "uri":
			if cur.uri == "" {
				cur.uri = v
			}
		case "title", "name", "label":
			if cur.title == "" {
				cur.title = v
			}
		case "path", "file", "filepath", "file_path", "relative_path":
			if cur.path == "" {
				cur.path = v
			}
		}
	}
	flush()
	return out
}

func isWebOrMailHref(u string) bool {
	u = strings.TrimSpace(u)
	if u == "" || strings.ContainsAny(u, " \t\r\n") {
		return false
	}
	low := strings.ToLower(u)
	return strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "mailto:")
}

func sanitizeMarkdownLinkURL(u string) string {
	u = strings.TrimSpace(u)
	opens := strings.Count(u, "(")
	closes := strings.Count(u, ")")
	if opens != closes {
		u = strings.ReplaceAll(u, "(", "%28")
		u = strings.ReplaceAll(u, ")", "%29")
	}
	return u
}

func escapeMarkdownLinkLabel(label string) string {
	var b strings.Builder
	b.Grow(len(label) + 4)
	for i := 0; i < len(label); i++ {
		ch := label[i]
		if ch == '\\' && i+1 < len(label) {
			b.WriteByte(ch)
			b.WriteByte(label[i+1])
			i++
			continue
		}
		if ch == '[' || ch == ']' {
			b.WriteByte('\\')
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func formatAgyMentionLabel(item, title string) string {
	label := strings.TrimSpace(item)
	title = strings.TrimSpace(title)
	if title != "" && strings.HasSuffix(label, ":"+title) {
		prefix := label[:len(label)-len(title)-1]
		if prefix != "" && !strings.HasSuffix(prefix, "/") && !strings.HasSuffix(prefix, " ") {
			label = prefix + ": " + title
		}
	}
	return label
}

func formatAgyMention(m agyMentionInfo) string {
	label := formatAgyMentionLabel(m.item, m.title)
	href := strings.TrimSpace(m.url)
	if !isWebOrMailHref(href) && isWebOrMailHref(m.uri) {
		href = strings.TrimSpace(m.uri)
	}
	if isWebOrMailHref(href) {
		if label == "" || label == href {
			if strings.TrimSpace(m.title) != "" {
				label = strings.TrimSpace(m.title)
			} else {
				label = href
			}
		}
		return "[" + escapeMarkdownLinkLabel(label) + "](" + sanitizeMarkdownLinkURL(href) + ")"
	}
	if m.path != "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(m.uri)), "file://") {
		if label == "" {
			label = strings.TrimSpace(m.title)
		}
		if label == "" && m.path != "" {
			label = filepath.Base(strings.TrimSpace(m.path))
		}
		if label != "" && !strings.ContainsAny(label, " \t\r\n`") {
			return "`" + label + "`"
		}
		return label
	}
	if label == "" {
		label = strings.TrimSpace(m.title)
	}
	return label
}

func resolveAgyMentions(body, meta string) string {
	if !strings.Contains(body, "@[") || strings.TrimSpace(meta) == "" {
		return body
	}
	mentions := parseAgyMentionsFromMetadata(meta)
	if len(mentions) == 0 {
		return body
	}
	queues := make(map[string][]agyMentionInfo, len(mentions))
	lastByItem := make(map[string]agyMentionInfo, len(mentions))
	var keys []string
	for _, m := range mentions {
		if _, seen := lastByItem[m.item]; !seen {
			keys = append(keys, m.item)
		}
		queues[m.item] = append(queues[m.item], m)
		lastByItem[m.item] = m
	}
	// Prefer longest item match first if one mention is a prefix of another.
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if len(keys[j]) > len(keys[i]) {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}

	var b strings.Builder
	b.Grow(len(body) + 64)
	i := 0
	for i < len(body) {
		at := strings.Index(body[i:], "@[")
		if at < 0 {
			b.WriteString(body[i:])
			break
		}
		pos := i + at
		b.WriteString(body[i:pos])
		rest := body[pos+2:]
		matchedKey := ""
		for _, k := range keys {
			if strings.HasPrefix(rest, k+"]") {
				matchedKey = k
				break
			}
		}
		if matchedKey == "" {
			b.WriteString("@[")
			i = pos + 2
			continue
		}
		var chosen agyMentionInfo
		if q := queues[matchedKey]; len(q) > 0 {
			chosen = q[0]
			queues[matchedKey] = q[1:]
		} else {
			chosen = lastByItem[matchedKey]
		}
		b.WriteString(formatAgyMention(chosen))
		i = pos + 2 + len(matchedKey) + 1
	}
	return b.String()
}

func isCursorQueryWrapperPrefix(prefix string) bool {
	s := strings.TrimSpace(prefix)
	if s == "" {
		return true
	}
	s = reCursorWrapperBlock.ReplaceAllString(s, "")
	for _, ln := range strings.Split(s, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || t == "[Image]" {
			continue
		}
		return false
	}
	return true
}

func extractCursorUserQuery(s string) (string, bool) {
	const openTag = "<user_query>"
	const closeTag = "</user_query>"
	qStart := strings.Index(s, openTag)
	if qStart < 0 || !isCursorQueryWrapperPrefix(s[:qStart]) {
		return "", false
	}
	rest := s[qStart+len(openTag):]
	qEnd := strings.LastIndex(rest, closeTag)
	if qEnd < 0 {
		return strings.TrimSpace(rest), true
	}
	suffix := strings.TrimSpace(rest[qEnd+len(closeTag):])
	if suffix != "" && !isCursorQueryWrapperPrefix(suffix) {
		return "", false
	}
	return strings.TrimSpace(rest[:qEnd]), true
}

// CleanUserPrompt extracts the user-authored prompt from harness wrappers
// (such as Antigravity's <USER_REQUEST> + <ADDITIONAL_METADATA> or Cursor's
// <user_query>) and resolves Antigravity @[ITEM] mentions back into Markdown
// links or code spans so URLs and titles from prettified chatbox pills are kept.
func CleanUserPrompt(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	const openReq = "<USER_REQUEST>"
	const closeReq = "</USER_REQUEST>"
	if strings.HasPrefix(s, openReq) {
		rest := s[len(openReq):]
		end := strings.Index(rest, closeReq)
		if end < 0 {
			return strings.TrimSpace(rest)
		}
		body := strings.TrimSpace(rest[:end])
		after := rest[end+len(closeReq):]
		const openMeta = "<ADDITIONAL_METADATA>"
		const closeMeta = "</ADDITIONAL_METADATA>"
		if mStart := strings.Index(after, openMeta); mStart >= 0 {
			mRest := after[mStart+len(openMeta):]
			meta := mRest
			if mEnd := strings.Index(mRest, closeMeta); mEnd >= 0 {
				meta = mRest[:mEnd]
			} else if sIdx := strings.Index(mRest, "<USER_SETTINGS_CHANGE>"); sIdx >= 0 {
				meta = mRest[:sIdx]
			}
			body = resolveAgyMentions(body, meta)
		}
		return body
	}
	if unwrapped, ok := extractCursorUserQuery(s); ok {
		return unwrapped
	}
	return s
}

func unescapeMarkdownBrackets(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '[' || s[i+1] == ']' || s[i+1] == '\\') {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// stripInlineLinksForTitle collapses inline Markdown links [label](url) to label
// and unwraps @[item] pills for single-line plain-text titles while leaving
// non-link brackets such as "[Auth Researcher] Task" untouched.
func stripInlineLinksForTitle(line string) string {
	if !strings.Contains(line, "[") {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	n := len(line)
	for i := 0; i < n; {
		if line[i] == '@' && i+1 < n && line[i+1] == '[' {
			closeIdx := strings.IndexByte(line[i+2:], ']')
			if closeIdx > 0 {
				inner := line[i+2 : i+2+closeIdx]
				if inner[0] != '"' && inner[0] != '\'' {
					b.WriteString(inner)
					i = i + 2 + closeIdx + 1
					continue
				}
			}
		}
		if line[i] == '!' && i+1 < n && line[i+1] == '[' {
			if lbl, end, ok := scanInlineMdLink(line, i+1); ok {
				b.WriteString(lbl)
				i = end
				continue
			}
		}
		if line[i] == '[' {
			if lbl, end, ok := scanInlineMdLink(line, i); ok {
				b.WriteString(lbl)
				i = end
				continue
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

func scanInlineMdLink(s string, bracketIdx int) (label string, end int, ok bool) {
	if bracketIdx >= len(s) || s[bracketIdx] != '[' {
		return "", 0, false
	}
	depth := 0
	closeBracket := -1
	for k := bracketIdx; k < len(s); k++ {
		c := s[k]
		if c == '\\' {
			k++
			continue
		}
		if c == '[' {
			depth++
		} else if c == ']' {
			depth--
			if depth == 0 {
				closeBracket = k
				break
			}
		}
	}
	if closeBracket < 0 || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return "", 0, false
	}
	pDepth := 1
	pIdx := closeBracket + 2
	closeParen := -1
	for pIdx < len(s) {
		pc := s[pIdx]
		if pc == '\\' {
			pIdx += 2
			continue
		}
		if pc == '(' {
			pDepth++
		} else if pc == ')' {
			pDepth--
			if pDepth == 0 {
				closeParen = pIdx
				break
			}
		}
		pIdx++
	}
	if closeParen < 0 {
		return "", 0, false
	}
	urlPart := strings.TrimSpace(s[closeBracket+2 : closeParen])
	if urlPart == "" || strings.ContainsAny(urlPart, " \t\r\n") {
		return "", 0, false
	}
	lbl := strings.TrimSpace(unescapeMarkdownBrackets(s[bracketIdx+1 : closeBracket]))
	if lbl == "" {
		lbl = urlPart
	}
	return lbl, closeParen + 1, true
}
