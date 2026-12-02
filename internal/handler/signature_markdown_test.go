package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// saveTestSignature saves a signature as the signature editor does.
func saveTestSignature(t *testing.T, h *Handler, form url.Values) models.Signature {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/signatures", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.handleSaveSignature(rec, ownerRequest(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d body = %q", rec.Code, rec.Body.String())
	}
	var saved models.Signature
	if err := json.NewDecoder(rec.Body).Decode(&saved); err != nil {
		t.Fatalf("decode saved signature: %v", err)
	}
	return saved
}

// A signature written in Markdown is saved with the HTML its Markdown
// makes, so it works in every format, and keeps the Markdown, so the
// editor and compose know it as Markdown.
func TestSignatureWrittenInMarkdown(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	// A logo shown smaller than it is, as the editor writes it.
	logo := `<img src="data:image/png;base64,iVBORw0KGgo=" alt="Logo" width="120">`
	markdown := "**Alex Morgan**\nProduct designer\n" + logo
	saved := saveTestSignature(t, h, url.Values{"name": {"Work"}, "format": {"markdown"}, "text_body": {markdown}, "html_body": {"<p>Old HTML</p>"}})
	for _, want := range []string{"<strong>Alex Morgan</strong>", `src="data:image/png;base64,iVBORw0KGgo="`, `width="120"`} {
		if !strings.Contains(saved.HTMLBody, want) {
			t.Fatalf("HTML = %q, want %q", saved.HTMLBody, want)
		}
	}
	if strings.Contains(saved.HTMLBody, "Old HTML") {
		t.Fatalf("HTML = %q took the form's HTML", saved.HTMLBody)
	}
	if saved.TextBody != markdown || saved.Format != "markdown" {
		t.Fatalf("text = %q format = %q, want the Markdown", saved.TextBody, saved.Format)
	}
	if html := saveTestSignature(t, h, url.Values{"name": {"Home"}, "html_body": {"<p><b>Alex</b></p>"}}); html.Format != "" {
		t.Fatalf("HTML signature format = %q", html.Format)
	}

	// Compose learns which signature is which.
	req := httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/signatures?mode=new", nil)
	req.SetPathValue("id", "victim-account")
	rec := httptest.NewRecorder()
	h.handleAccountSignatures(rec, ownerRequest(req))
	var body struct {
		Signatures []models.Signature `json:"signatures"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode signatures: %v", err)
	}
	formats := map[string]string{}
	for _, sig := range body.Signatures {
		formats[sig.Name] = sig.Format
	}
	if formats["Work"] != "markdown" || formats["Home"] != "" {
		t.Fatalf("formats = %v", formats)
	}

	// The signatures dialog opens it in Markdown, with its Markdown.
	req = httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/signatures/manage", nil)
	req.SetPathValue("id", "victim-account")
	rec = httptest.NewRecorder()
	h.handleManageAccountSignatures(rec, ownerRequest(req))
	if got := rec.Body.String(); strings.Count(got, "data-signature-row-markdown=") != 1 || !strings.Contains(got, "**Alex Morgan**") {
		t.Fatalf("dialog rows don't carry the Markdown signature's Markdown: %q", got)
	}
}
