package preview

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const sampleMarkdown = "# Walkthrough: artifact capture\n\n" +
	"The hook now uploads **output artifacts** as frames, so reviewers can *draw* and pin notes on them. See [the viewer](https://23step.com) and `step_html.go`.\n\n" +
	"> [!NOTE]\n> Markdown is rendered server-side into fixed 1600×1000 pages.\n\n" +
	"## Changes\n\n" +
	"- Added `POST /runs/{id}/artifacts`\n- Reserved seqs above 4000 for artifacts\n  - nested item with snake_case_name\n- [x] done task\n\n" +
	"1. First\n2. Second\n\n" +
	"| File | Change |\n|---|---|\n| artifact.go | new endpoint |\n| markdown.go | page renderer |\n\n" +
	"```go\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n```\n\n---\n\nEnd.\n"

func TestMarkdownPagesRender(t *testing.T) {
	pages, err := MarkdownPages("walkthrough.md", sampleMarkdown)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) < 1 || len(pages) > 2 {
		t.Fatalf("pages = %d, want 1-2", len(pages))
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pages[0]))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != MarkdownPageW || cfg.Height != MarkdownPageH {
		t.Fatalf("size %dx%d", cfg.Width, cfg.Height)
	}
	if dir := os.Getenv("STEP23_ARTIFACT_DIR"); dir != "" {
		for i, p := range pages {
			_ = os.WriteFile(filepath.Join(dir, "markdown-page-"+strconv.Itoa(i+1)+".png"), p, 0o644)
		}
	}
}

func TestMarkdownPagesPaginateAndCap(t *testing.T) {
	long := strings.Repeat("A paragraph of text that should wrap across the page width several times over. ", 12)
	var b strings.Builder
	for i := 0; i < 400; i++ {
		b.WriteString("## Section " + strconv.Itoa(i) + "\n\n" + long + "\n\n")
	}
	pages, err := MarkdownPages("long.md", b.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != MaxMarkdownPage {
		t.Fatalf("pages = %d, want cap %d", len(pages), MaxMarkdownPage)
	}
}

func TestParseInlineStyles(t *testing.T) {
	runs := parseInline("a **b** *c* `d` [e](http://x) snake_case_name")
	var got []string
	for _, r := range runs {
		got = append(got, strconv.Itoa(int(r.style))+":"+r.text)
	}
	want := "0:a |1:b|0: |2:c|0: |3:d|0: |4:e|0: snake_case_name"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %q", strings.Join(got, "|"))
	}
}
