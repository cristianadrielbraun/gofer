package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// In managed mode, pages read the Default policy's server name, sign-in
// message and support link, an email address becoming a mailto: link.
// With nothing set, they read nothing to show.
func TestBrandingMiddlewareReadsTheDefaultPolicy(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	var seen views.Branding
	page := f.admin.BrandingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = views.BrandingFrom(r.Context())
	}))
	show := func() views.Branding {
		t.Helper()
		seen = views.Branding{ServerName: "unset"}
		page.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/login", nil))
		return seen
	}
	if got := show(); got != (views.Branding{}) {
		t.Fatalf("with nothing set, branding = %+v", got)
	}

	// Set after the first read, so the cached settings must be read again.
	setTestPolicyValue(t, f.system, policy.ServerName, `"Example Co. mail"`)
	setTestPolicyValue(t, f.system, policy.SignInMessage, `"Maintenance on Saturday.\nUse your work username."`)
	setTestPolicyValue(t, f.system, policy.SupportLink, `"help@example.com"`)
	want := views.Branding{ServerName: "Example Co. mail", SignInMessage: "Maintenance on Saturday.\nUse your work username.", SupportHref: "mailto:help@example.com"}
	if got := show(); got != want {
		t.Fatalf("branding = %+v, want %+v", got, want)
	}

	// Personal mode has no administrators: its pages show none of it, even
	// with values stored.
	f.admin.auth = auth.NewManager(&auth.Config{Enabled: true, Mode: auth.ModePersonal, BaseURL: "https://gofer.example"}, f.system,
		auth.Dependencies{BucketHashKey: []byte("branding-personal-test-key")})
	if got := show(); got != (views.Branding{}) {
		t.Fatalf("in personal mode, branding = %+v", got)
	}
}
