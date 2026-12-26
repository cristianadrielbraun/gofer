package handler

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"testing"
)

var leavingPagePattern = regexp.MustCompile(`<meta http-equiv="refresh" content="0;url=([^"]*)">`)

// outsideAddress is where the page of redirectFormOutside sends the browser,
// or nil when rec isn't that page.
func outsideAddress(t *testing.T, rec *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	refresh := leavingPagePattern.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || refresh == nil {
		return nil
	}
	if location := rec.Header().Get("Location"); location != "" {
		t.Fatalf("a form is redirected to %q, which browsers refuse", location)
	}
	address, err := url.Parse(html.UnescapeString(refresh[1]))
	if err != nil {
		t.Fatal(err)
	}
	return address
}

// mustOutsideAddress is outsideAddress for a form that has to lead outside.
func mustOutsideAddress(t *testing.T, rec *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	address := outsideAddress(t, rec)
	if address == nil {
		t.Fatalf("the form doesn't lead to another site: %d %q %q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	return address
}

func TestFormsLeadOutsideThroughAPageOfTheirOwn(t *testing.T) {
	answer := func(method, address string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		redirectFormOutside(rec, httptest.NewRequest(method, "/oauth/authorize", nil), address, http.StatusFound)
		return rec
	}
	for address, title := range map[string]string{
		`https://sign-in.example/authorize?state=a&scope="mail"`: "Opening sign-in.example",
		"notes-app://callback?code=abc&state=xyz":                "Opening the app",
	} {
		rec := answer(http.MethodPost, address)
		if got := mustOutsideAddress(t, rec).String(); got != address {
			t.Errorf("the page opens %q, want %q", got, address)
		}
		page := rec.Body.String()
		link := regexp.MustCompile(`<a href="([^"]*)"[^>]*data-leaving-link`).FindStringSubmatch(page)
		if link == nil || html.UnescapeString(link[1]) != address {
			t.Errorf("Continue leads to %q, want %q", link, address)
		}
		if !regexp.MustCompile(`<h1[^>]*>` + title + `</h1>`).MatchString(page) {
			t.Errorf("no title %q in %s", title, page)
		}
		if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("headers = %v", rec.Header())
		}
	}
	// Within Gofer, and after a link, a redirect does.
	for address, method := range map[string]string{"/settings/accounts?error=proxy_unavailable": http.MethodPost, "https://sign-in.example/": http.MethodGet} {
		if rec := answer(method, address); rec.Code != http.StatusFound || rec.Header().Get("Location") != address {
			t.Errorf("%s to %s = %d %q", method, address, rec.Code, rec.Header().Get("Location"))
		}
	}
}
