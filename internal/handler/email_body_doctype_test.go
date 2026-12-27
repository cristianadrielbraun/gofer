package handler

import (
	"context"
	"strings"
	"testing"
)

func TestBuildBodyDocumentUsesAlmostStandardsModeForFullDocuments(t *testing.T) {
	// HTML 4.01 Transitional with a system identifier selects almost standards
	// mode, which keeps images in table cells free of a gap underneath.
	const almostStandards = `<!DOCTYPE html PUBLIC "-//W3C//DTD HTML 4.01 Transitional//EN" "http://www.w3.org/TR/html4/loose.dtd">`
	const missingDoctype = `<html><head><style>div{height:100%!important;width:100%!important}.copy{line-height:100%}img{width:200px;height:100px}</style></head><body><div class="copy">Message</div><img src="cid:logo" width="200" height="100"></body></html>`
	const existingDoctype = `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd"><html><head></head><body>Message</body></html>`
	const commentBeforeDoctype = `<!-- lead --><!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd"><html><head></head><body>Message</body></html>`
	const fakeDoctypeComment = `<!-- <!doctype html> --><html><head></head><body>Message</body></html>`
	resize := []byte(`<script>resize()</script>`)

	for _, tc := range []struct {
		name     string
		body     string
		theme    string
		original bool
		wantDoc  string
		countDoc bool
		preserve bool
	}{
		{name: "normal full document", body: missingDoctype, wantDoc: almostStandards + "<html>", countDoc: true, preserve: true},
		{name: "dark full document", body: missingDoctype, theme: "dark", wantDoc: almostStandards + "<html>", countDoc: true, preserve: true},
		{name: "original full document", body: missingDoctype, original: true, wantDoc: almostStandards + "<html>", countDoc: true, preserve: true},
		{name: "preserves existing doctype", body: existingDoctype, wantDoc: `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN"`, countDoc: true},
		{name: "preserves doctype after comment", body: commentBeforeDoctype, wantDoc: `<!-- lead --><!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN"`, countDoc: true},
		{name: "does not trust comment text", body: fakeDoctypeComment, wantDoc: almostStandards + "<!-- <!doctype html> -->"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			theme := tc.theme
			if theme == "" {
				theme = "light"
			}
			got := string(buildBodyDocument(context.Background(), []byte(tc.body), resize, theme, "", "", "", tc.original, 14, ""))
			if !strings.HasPrefix(got, tc.wantDoc) {
				t.Fatalf("document starts with %q, want %q", got[:min(len(got), 48)], tc.wantDoc)
			}
			if tc.countDoc && strings.Count(strings.ToLower(got), "<!doctype") != 1 {
				t.Fatalf("document has %d doctypes, want exactly one", strings.Count(strings.ToLower(got), "<!doctype"))
			}
			if tc.preserve {
				for _, css := range []string{`height:100%!important;width:100%!important`, `.copy{line-height:100%}`, `img{width:200px;height:100px}`} {
					if !strings.Contains(got, css) {
						t.Fatalf("message CSS was changed: %s", got)
					}
				}
				if !strings.Contains(got, `width="200" height="100"`) {
					t.Fatalf("image dimensions were changed: %s", got)
				}
			}
		})
	}
}

func TestHasLeadingHTMLDoctype(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
		want bool
	}{
		{name: "doctype", doc: `<!DOCTYPE html><html></html>`, want: true},
		{name: "whitespace and BOM", doc: "\ufeff \r\n<!doctype html><html></html>", want: true},
		{name: "comment before doctype", doc: `<!-- lead --><!doctype html><html></html>`, want: true},
		{name: "fake doctype in comment", doc: `<!-- <!doctype html> --><html></html>`},
		{name: "wrong doctype name", doc: `<!doctypex><html></html>`},
		{name: "content before doctype", doc: `<html><!doctype html></html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasLeadingHTMLDoctype(tc.doc); got != tc.want {
				t.Fatalf("hasLeadingHTMLDoctype(%q) = %v, want %v", tc.doc, got, tc.want)
			}
		})
	}
}

func TestBuildBodyDocumentFragmentKeepsStandardsWrapper(t *testing.T) {
	got := string(buildBodyDocument(context.Background(), []byte(`<div>Message</div>`), nil, "light", "", "", "", false, 14, ""))
	if !strings.HasPrefix(got, "<!DOCTYPE html><html>") {
		t.Fatalf("fragment wrapper = %q, want standards document", got[:min(len(got), 48)])
	}
}

// Wide mail is limited by the reader's pane. Limits relative to the parent, and
// fixed table layout, also change newsletters that already fit.
func TestBuildBodyDocumentLimitsWideContentToThePane(t *testing.T) {
	const paneLimit = `max-width:calc(100vw - 16px)`
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "fragment", body: `<table width="600"><tr><td><img src="cid:logo" width="600"></td></tr></table>`},
		{name: "full document", body: `<html><head></head><body><table width="600"><tr><td><img src="cid:logo" width="600"></td></tr></table></body></html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := func(original bool, textSize int) string {
				return string(buildBodyDocument(context.Background(), []byte(tc.body), nil, "light", "", "", "", original, textSize, ""))
			}
			got := build(false, 14)
			for _, rule := range []string{
				`:where(table[width]:not([width$="%"])){` + paneLimit + `}`,
				`:where(img[width]:not([height])){` + paneLimit + `}`,
				`html{overflow-x:auto!important;overflow-y:hidden!important}body{overflow:visible!important}`,
			} {
				if !strings.Contains(got, rule) {
					t.Errorf("document is missing %q", rule)
				}
			}
			if strings.Contains(got, "table-layout") {
				t.Error("document changes how the message's tables lay out their columns")
			}
			if phone := build(false, narrowEmailBodyTextSize); !strings.Contains(phone, `html{overflow-x:auto!important;overflow-y:auto!important}`) {
				t.Error("phone document does not scroll in its own frame")
			}

			// Original mode keeps the sender's sizes and only scrolls.
			original := build(true, 14)
			if strings.Contains(original, paneLimit) {
				t.Error("Original mode changes the message's sizes")
			}
			if !strings.Contains(original, `html{overflow-x:auto!important;overflow-y:hidden!important}`) {
				t.Error("Original mode cannot scroll sideways")
			}
		})
	}
}

// Some letters change size in lower case: Ⱥ and bytes that aren't UTF-8 grow,
// the Kelvin sign shrinks. Gofer's styles and scripts still go right before
// </head> and </body>, and the message opens.
func TestMessageViewWithLettersThatChangeSizeInLowerCase(t *testing.T) {
	resize := []byte(`<script>resize()</script>`)
	for name, letter := range map[string]string{"grow": "\u023a", "not UTF-8": "\xff", "shrink": "\u212a"} {
		text := strings.Repeat(letter, 200)
		body := "<!DOCTYPE html><html><head><title>" + text + "</title></HEAD><BODY class=\"copy\"><p>" + text + "</p></BODY></html>"
		for _, original := range []bool{false, true} {
			got := string(buildBodyDocument(t.Context(), []byte(body), resize, "light", "", "", "", original, 14, ""))
			// The normal view's script for colors comes first.
			before := "<style>@media screen{"
			if !original {
				before = "<script"
			}
			if !strings.Contains(got, "<p>"+text+"</p>"+before) || !strings.HasSuffix(got, "</script></BODY></html>") {
				t.Errorf("%s, original %v: Gofer's scripts are not right before </body>", name, original)
			}
			if !original && !strings.Contains(got, "<title>"+text+"</title><style>:root{") {
				t.Errorf("%s: Gofer's styles are not right before </head>", name)
			}
		}
		printed := string(insertAfterBodyOpen([]byte(body), []byte("<header>From</header>")))
		if !strings.Contains(printed, `<BODY class="copy"><header>From</header><p>`) {
			t.Errorf("%s: the printed header is not at the start of the body", name)
		}
	}
}
