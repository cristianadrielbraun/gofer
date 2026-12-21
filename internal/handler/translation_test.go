package handler

import (
	"context"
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

func TestWriteTranslatedBodyMarkdownMode(t *testing.T) {
	r := ownedContentRequest("alice", "/email/1/body/translated?mode=markdown", "")
	w := httptest.NewRecorder()
	const translated = `<div class="message"><h2>Hola</h2><img data-remote-src="https://example.test/pixel" alt="Foto"></div>`
	(&Handler{}).writeTranslatedBody(w, r, translation.Result{}, translated, false)

	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("translated Markdown status = %d", w.Code)
	}
	for _, want := range []string{`<h2>Hola</h2>`, `data-remote-src="https://example.test/pixel"`, "remoteContentBlocked"} {
		if !strings.Contains(body, want) {
			t.Errorf("translated Markdown missing %q", want)
		}
	}
	for _, unwanted := range []string{`class="message"`, ` src="https://example.test/pixel"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("translated Markdown contains %q", unwanted)
		}
	}
}
