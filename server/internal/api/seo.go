package api

import (
	"fmt"
	"html"
	"html/template"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

const defaultSocialOGImageURL = "https://23step.com/og-image.png"

const appRobotsTxtBody = "User-agent: *\n" +
	"Allow: /demo\n" +
	"Allow: /status\n" +
	"Allow: /s/\n" +
	"Allow: /c/\n" +
	"Allow: /d/\n" +
	"Allow: /p/\n" +
	"Allow: /e/\n" +
	"Allow: /a/\n" +
	"Allow: /t/\n" +
	"Allow: /w/\n" +
	"Allow: /f/\n" +
	"Allow: /r/\n" +
	"Allow: /g/\n" +
	"Allow: /l/\n" +
	"Allow: /n/\n" +
	"Disallow: /app/\n" +
	"Disallow: /auth/\n" +
	"Disallow: /oauth/\n" +
	"Disallow: /billing/\n" +
	"Disallow: /runs/\n" +
	"Disallow: /media/\n" +
	"Disallow: /v1/\n" +
	"Disallow: /mcp\n" +
	"Disallow: /upload/\n"

const preprodRobotsTxtBody = "User-agent: *\nDisallow: /\n"

func (s *Server) robotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if s.isPreprod() {
		_, _ = w.Write([]byte(preprodRobotsTxtBody))
		return
	}
	_, _ = w.Write([]byte(appRobotsTxtBody))
}

func isNoIndexAppPath(p string) bool {
	return p == "/app" ||
		strings.HasPrefix(p, "/app/") ||
		strings.HasPrefix(p, "/auth/") ||
		strings.HasPrefix(p, "/oauth/") ||
		strings.HasPrefix(p, "/billing/") ||
		strings.HasPrefix(p, "/runs/") ||
		strings.HasPrefix(p, "/media/") ||
		strings.HasPrefix(p, "/v1/") ||
		p == "/mcp" ||
		strings.HasPrefix(p, "/mcp/") ||
		strings.HasPrefix(p, "/upload/")
}

type shareSEOMeta struct {
	Title       string
	Description string
	Canonical   string
	ImageURL    string
	ImageAlt    string
	Public      bool
}

func collapseAndClampSEO(raw string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(cleaned) <= maxRunes {
		return cleaned
	}
	runes := []rune(cleaned)
	cut := string(runes[:maxRunes-1])
	if idx := strings.LastIndex(cut, " "); idx > maxRunes/2 {
		cut = cut[:idx]
	}
	return strings.TrimRight(cut, " ,.;:-") + "…"
}

func renderShareSEOHead(meta shareSEOMeta) template.HTML {
	if !meta.Public {
		return template.HTML(`<meta name="robots" content="noindex, nofollow">`)
	}
	title := collapseAndClampSEO(meta.Title, 90)
	if title == "" {
		title = "23step AI Agent Replay"
	}
	desc := collapseAndClampSEO(meta.Description, 180)
	if desc == "" {
		desc = "Interactive AI agent replay and audit report on 23step."
	}
	img := strings.TrimSpace(meta.ImageURL)
	if img == "" {
		img = defaultSocialOGImageURL
	}
	imgAlt := collapseAndClampSEO(meta.ImageAlt, 120)
	if imgAlt == "" {
		imgAlt = title
	}
	var b strings.Builder
	b.WriteString(`<meta name="description" content="` + html.EscapeString(desc) + `">`)
	if meta.Canonical != "" {
		b.WriteString(`<link rel="canonical" href="` + html.EscapeString(meta.Canonical) + `">`)
	}
	b.WriteString(`<meta property="og:site_name" content="23step">`)
	b.WriteString(`<meta property="og:type" content="article">`)
	b.WriteString(`<meta property="og:title" content="` + html.EscapeString(title) + `">`)
	b.WriteString(`<meta property="og:description" content="` + html.EscapeString(desc) + `">`)
	if meta.Canonical != "" {
		b.WriteString(`<meta property="og:url" content="` + html.EscapeString(meta.Canonical) + `">`)
	}
	b.WriteString(`<meta property="og:image" content="` + html.EscapeString(img) + `">`)
	b.WriteString(`<meta property="og:image:alt" content="` + html.EscapeString(imgAlt) + `">`)
	b.WriteString(`<meta name="twitter:card" content="summary_large_image">`)
	b.WriteString(`<meta name="twitter:title" content="` + html.EscapeString(title) + `">`)
	b.WriteString(`<meta name="twitter:description" content="` + html.EscapeString(desc) + `">`)
	b.WriteString(`<meta name="twitter:image" content="` + html.EscapeString(img) + `">`)
	return template.HTML(b.String())
}

func buildStepPageSEO(baseURL string, doc contract.StepDocument) (pageTitle string, head template.HTML) {
	isPublic := strings.EqualFold(strings.TrimSpace(doc.Visibility), contract.VisPublic)
	if !isPublic {
		return "Run " + doc.ShareID + " · 23step", renderShareSEOHead(shareSEOMeta{Public: false})
	}
	label := strings.TrimSpace(doc.RunName)
	if label == "" {
		label = strings.TrimSpace(doc.SessionTitle)
	}
	if label == "" && doc.Prompt != "" {
		firstLine, _, _ := strings.Cut(strings.TrimSpace(doc.Prompt), "\n")
		label = firstLine
	}
	label = collapseAndClampSEO(label, 65)
	if label == "" {
		pageTitle = "23step AI Agent Replay"
	} else {
		pageTitle = label + " · 23step Replay"
	}

	var descParts []string
	if prompt := collapseAndClampSEO(doc.Prompt, 120); prompt != "" {
		descParts = append(descParts, prompt)
	}
	var stats []string
	if len(doc.Frames) > 0 {
		stats = append(stats, fmt.Sprintf("%d visual frames", len(doc.Frames)))
	}
	if len(doc.Commands) > 0 {
		stats = append(stats, fmt.Sprintf("%d commands", len(doc.Commands)))
	}
	if len(doc.Events) > 0 {
		stats = append(stats, fmt.Sprintf("%d trace events", len(doc.Events)))
	}
	if len(stats) > 0 {
		descParts = append(descParts, "Recorded on 23step: "+strings.Join(stats, ", ")+".")
	} else if len(descParts) == 0 {
		descParts = append(descParts, "Interactive AI agent run replay recorded on 23step.")
	}

	base := strings.TrimRight(baseURL, "/")
	canonical := base + "/s/" + doc.ShareID
	imgURL := defaultSocialOGImageURL
	if len(doc.Frames) > 0 && base != "" {
		imgURL = base + "/s/" + doc.ShareID + "/preview-thumb?w=1440"
	}
	return pageTitle, renderShareSEOHead(shareSEOMeta{
		Title:       pageTitle,
		Description: strings.Join(descParts, " — "),
		Canonical:   canonical,
		ImageURL:    imgURL,
		ImageAlt:    pageTitle,
		Public:      true,
	})
}

func buildPluginDocSEO(w http.ResponseWriter, visibility, title, pluginLabel, summary, shareURL string) template.HTML {
	isPublic := strings.EqualFold(strings.TrimSpace(visibility), contract.VisPublic)
	if !isPublic {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		return renderShareSEOHead(shareSEOMeta{Public: false})
	}
	fullTitle := strings.TrimSpace(title)
	if fullTitle == "" {
		fullTitle = pluginLabel
	} else if pluginLabel != "" {
		fullTitle = fullTitle + " · " + pluginLabel + " · 23step"
	}
	desc := strings.TrimSpace(summary)
	if desc == "" {
		desc = pluginLabel + " report generated on 23step."
	}
	return renderShareSEOHead(shareSEOMeta{
		Title:       fullTitle,
		Description: desc,
		Canonical:   shareURL,
		ImageURL:    defaultSocialOGImageURL,
		ImageAlt:    fullTitle,
		Public:      true,
	})
}
