package message

import (
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/store"
)

func TestParseMessageKeepsMixedTextParts(t *testing.T) {
	part := func(headers, body string) string {
		return headers + "\r\n\r\n" + body
	}
	multi := func(kind, boundary string, parts ...string) string {
		var b strings.Builder
		b.WriteString("Content-Type: multipart/" + kind + "; boundary=" + boundary + "\r\n\r\n")
		for _, p := range parts {
			b.WriteString("--" + boundary + "\r\n" + p + "\r\n")
		}
		b.WriteString("--" + boundary + "--\r\n")
		return b.String()
	}
	plain := func(body string) string {
		return part("Content-Type: text/plain; charset=utf-8", body)
	}
	logFile := part("Content-Type: text/x-log; name=notes.log\r\nContent-Disposition: inline; filename=notes.log", "Inline log contents")

	tests := []struct {
		name        string
		raw         string
		want        string
		wantSnippet string
		attachments []string
	}{
		{
			name:        "single plain text",
			raw:         plain("Lunch on Friday?"),
			want:        "Lunch on Friday?",
			wantSnippet: "Lunch on Friday?",
		},
		{
			name:        "mixed text parts",
			raw:         multi("mixed", "mixed", plain("Lunch on Friday?"), plain("Mailing list footer")),
			want:        "Lunch on Friday?\nMailing list footer",
			wantSnippet: "Lunch on Friday? Mailing list footer",
		},
		{
			name: "alternatives show only one representation",
			raw: multi("alternative", "alt",
				plain("Lunch on Friday?"),
				part("Content-Type: text/html", "<p>Lunch on Friday?</p>")),
			want:        "Lunch on Friday?",
			wantSnippet: "Lunch on Friday?",
		},
		{
			name: "alternative text formats",
			raw: multi("alternative", "alt",
				plain("Lunch on Friday?"),
				part("Content-Type: text/enriched", "Lunch on <bold>Friday</bold>?")),
			want:        "Lunch on <bold>Friday</bold>?",
			wantSnippet: "Lunch on <bold>Friday</bold>?",
		},
		{
			name: "nested alternative followed by footer",
			raw: multi("mixed", "mixed",
				multi("alternative", "alt",
					plain("Lunch on Friday?"),
					part("Content-Type: text/html", "<p>Lunch on Friday?</p>")),
				plain("Mailing list footer")),
			want:        "Lunch on Friday?\nMailing list footer",
			wantSnippet: "Lunch on Friday? Mailing list footer",
		},
		{
			name: "named inline text file",
			raw: multi("mixed", "mixed",
				plain("Lunch on Friday?"),
				logFile),
			want:        "Lunch on Friday?",
			wantSnippet: "Lunch on Friday?",
			attachments: []string{"notes.log"},
		},
		{
			name: "named inline text file only",
			raw: multi("mixed", "mixed",
				part("Content-Type: text/plain; name=notes.txt", "Inline log contents")),
			want:        "",
			wantSnippet: "",
			attachments: []string{"notes.txt"},
		},
		{
			name: "attached text file",
			raw: multi("mixed", "mixed",
				plain("Lunch on Friday?"),
				part("Content-Type: text/plain\r\nContent-Disposition: attachment; filename=notes.txt", "Attached notes")),
			want:        "Lunch on Friday?",
			wantSnippet: "Lunch on Friday?",
			attachments: []string{"notes.txt"},
		},
		{
			name: "empty parts do not add separators",
			raw: multi("mixed", "mixed",
				plain(""),
				plain("Lunch on Friday?"),
				plain("")),
			want:        "Lunch on Friday?",
			wantSnippet: "Lunch on Friday?",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := "From: alex@example.com\r\nSubject: Lunch on Friday?\r\nMIME-Version: 1.0\r\n" + tt.raw
			parsed, err := ParseMessage(context.Background(), strings.NewReader(raw), store.NewBlobStore(t.TempDir()), "account", 1)
			if err != nil {
				t.Fatal(err)
			}
			if parsed.ParseError != nil || parsed.TextError != nil {
				t.Fatalf("parse errors: %v; %v", parsed.ParseError, parsed.TextError)
			}
			if parsed.TextBody != tt.want {
				t.Errorf("TextBody = %q, want %q", parsed.TextBody, tt.want)
			}
			if parsed.Snippet != tt.wantSnippet {
				t.Errorf("Snippet = %q, want %q", parsed.Snippet, tt.wantSnippet)
			}
			if len(parsed.Attachments) != len(tt.attachments) {
				t.Fatalf("attachments = %#v, want %v", parsed.Attachments, tt.attachments)
			}
			for i, name := range tt.attachments {
				a := parsed.Attachments[i]
				if a.Filename != name || !ShownAsAttachment(a.Filename, a.ContentType, a.Inline) {
					t.Errorf("attachment %d = %#v, want listed file %q", i, a, name)
				}
			}
		})
	}
}
