package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/translation"
)

type fakeTextBatchProvider struct{}

func (fakeTextBatchProvider) TranslateTexts(ctx context.Context, sourceLanguage, targetLanguage string, texts []string) (translation.TextsResult, error) {
	out := make([]string, len(texts))
	for i, text := range texts {
		switch strings.TrimSpace(text) {
		case "Hello":
			out[i] = "Hola"
		case "world":
			out[i] = "mundo"
		default:
			out[i] = text
		}
	}
	return translation.TextsResult{
		Provider:         "fake",
		Texts:            out,
		DetectedLanguage: "en",
		TargetLanguage:   targetLanguage,
	}, nil
}

func TestTranslateHTMLTextNodesPreservesStructure(t *testing.T) {
	input := `<div class="message"><p>Hello <strong>world</strong></p><img src="/api/inline-content/1/logo" alt="Logo"></div>`

	_, translated, err := translateHTMLTextNodes(context.Background(), fakeTextBatchProvider{}, "auto", "es", input)
	if err != nil {
		t.Fatalf("translateHTMLTextNodes() error = %v", err)
	}

	for _, want := range []string{`class="message"`, `<strong>mundo</strong>`, `src="/api/inline-content/1/logo"`, `alt="Logo"`} {
		if !strings.Contains(translated, want) {
			t.Fatalf("translated html = %q, want to contain %q", translated, want)
		}
	}
	for _, notWant := range []string{"Hello", ">world<"} {
		if strings.Contains(translated, notWant) {
			t.Fatalf("translated html = %q, did not want %q", translated, notWant)
		}
	}
}

func TestWriteTranslatedBodyTextMode(t *testing.T) {
	for _, tc := range []struct {
		name, text, rich, want string
	}{
		{
			name: "HTML translation",
			text: "Unused fallback",
			rich: `<p>Hola &lt;mundo&gt;</p><p>Segunda línea</p><img data-remote-src="https://example.test/pixel">`,
			want: "Hola &lt;mundo&gt;\n\nSegunda línea",
		},
		{
			name: "Plain translation",
			text: "Hola <mundo>\n  Segunda línea",
			want: "Hola &lt;mundo&gt;\n  Segunda línea",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ownedContentRequest("alice", "/email/1/body/translated?mode=text&remote=true", "")
			w := httptest.NewRecorder()
			(&Handler{}).writeTranslatedBody(w, r, translation.Result{Text: tc.text}, tc.rich, true, true)

			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, tc.want+"</pre>") {
				t.Fatalf("translated text document = %d %q, want escaped text %q", w.Code, body, tc.want)
			}
			for _, unwanted := range []string{"<p>", "<img", "example.test/pixel", "remoteContentBlocked"} {
				if strings.Contains(body, unwanted) {
					t.Errorf("translated text document contains %q", unwanted)
				}
			}
		})
	}
}
