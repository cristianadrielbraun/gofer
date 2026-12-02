package message

import (
	"strings"
	"testing"
)

func TestRenderMarkdown(t *testing.T) {
	for _, tc := range []struct {
		name, markdown string
		want, notWant  []string
	}{
		{
			name:     "line breaks stay",
			markdown: "Alex Doe\nExample Co.",
			want:     []string{"<p>Alex Doe<br/>", "Example Co.</p>"},
		},
		{
			name:     "emphasis and links",
			markdown: "**Lunch** on *Friday*, ~~noon~~ at https://example.com/menu",
			want:     []string{"<strong>Lunch</strong>", "<em>Friday</em>", "<del>noon</del>", `<a href="https://example.com/menu">`},
		},
		{
			name:     "tables have borders",
			markdown: "| Day | Place |\n| --- | --- |\n| Friday | Park |",
			want:     []string{`<table style="border-collapse: collapse;">`, `<td style="border: 1px solid #d1d5db; padding: 4px 8px; min-width: 3em; vertical-align: top">Park</td>`},
		},
		{
			// As wide as a cell the compose editor makes, so an empty table
			// isn't a tiny grid.
			name:     "empty cells keep a width",
			markdown: "|   |   |\n|---|---|\n|   |   |",
			want:     []string{`<th style="border: 1px solid #d1d5db; padding: 4px 8px; min-width: 3em; vertical-align: top"></th>`, `<td style="border: 1px solid #d1d5db; padding: 4px 8px; min-width: 3em; vertical-align: top"></td>`},
		},
		{
			name:     "quotes have a bar",
			markdown: "> See you there",
			want:     []string{`<blockquote style="margin: 0 0 0 0.8ex; border-left: 2px solid #d1d5db; padding-left: 1ex;">`},
		},
		{
			// Mail apps drop form fields, so the boxes are characters.
			name:     "task lists",
			markdown: "- [x] Book a table\n- [ ] Bring a jacket",
			want:     []string{"☑ Book a table", "☐ Bring a jacket"},
			notWant:  []string{"<input"},
		},
		{
			// The box stands in for the bullet; other items keep theirs.
			name:     "tasks have no bullet",
			markdown: "- [x] Book a table\n- Bring a jacket",
			want:     []string{`<li style="list-style-type: none">☑ Book a table</li>`, "<li>Bring a jacket</li>"},
		},
		{
			// HTML written in the Markdown is cleaned as the rich editor's is.
			name:     "html is sanitized",
			markdown: "<u>Underlined</u> <script>alert(1)</script><a href=\"javascript:alert(1)\">x</a>",
			want:     []string{"<u>Underlined</u>"},
			notWant:  []string{"<script", "javascript:"},
		},
		{
			name:     "code keeps its marks",
			markdown: "```\n<b>not bold</b>\n```",
			want:     []string{"<pre><code>&lt;b&gt;not bold&lt;/b&gt;"},
		},
		{
			// A Markdown reply's quote, as compose escapes it
			// (composeMarkdownQuoteText): it reads as the message was
			// written, older quotes nested and indents kept.
			name: "an escaped quote shows as written",
			markdown: "On D, Ana \\<ana@example.com> wrote:\n" +
				"> Lunch is \\*urgent\\*, see snake_case_name\n" +
				"> \\# 1 on the list\n" +
				"> Menu\n> \\---\n" +
				"> 1\\. Soup\n> \\- Bread\n" +
				"> \u00a0\u00a0\u00a0\u00a0indented\n" +
				"> > Earlier: \\*maybe\\*",
			want: []string{
				"Ana &lt;ana@example.com&gt; wrote:",
				"Lunch is *urgent*, see snake_case_name<br/>",
				"# 1 on the list<br/>",
				"Menu<br/>\n---<br/>",
				"1. Soup<br/>\n- Bread<br/>",
				"    indented",
				"<p>Earlier: *maybe*</p>\n</blockquote>\n</blockquote>",
			},
			notWant: []string{"<em>", "<h1>", "<h2>", "<hr", "<ol>", "<ul>", "<pre>", "<code>"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RenderMarkdown(tc.markdown)
			if err != nil {
				t.Fatalf("RenderMarkdown() error = %v", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("RenderMarkdown() = %q, want %q in it", got, want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(got, notWant) {
					t.Errorf("RenderMarkdown() = %q, want no %q", got, notWant)
				}
			}
		})
	}
}

func TestRenderMarkdownEmpty(t *testing.T) {
	for _, markdown := range []string{"", " \n\t\n"} {
		if got, err := RenderMarkdown(markdown); err != nil || got != "" {
			t.Fatalf("RenderMarkdown(%q) = %q, %v; want \"\"", markdown, got, err)
		}
	}
}
