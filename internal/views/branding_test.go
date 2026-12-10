package views

import (
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

func renderBranded(t *testing.T, branding *Branding, component templ.Component) string {
	t.Helper()
	ctx := context.Background()
	if branding != nil {
		b := *branding
		ctx = WithBranding(ctx, func() Branding { return b })
	}
	ctx = auth.ContextWithUser(ctx, &auth.User{ID: "u-alex", Username: "alex", UserType: auth.UserTypeWebmail})
	ctx = auth.ContextWithSession(ctx, &auth.Session{ID: "s-alex", UserID: "u-alex"})
	var out strings.Builder
	if err := component.Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

var exampleBranding = Branding{
	ServerName:    "Example Co. mail",
	SignInMessage: "Maintenance on Saturday.\nUse your work username. <b>Thanks</b>",
	SupportHref:   "https://help.example.com",
}

// With nothing set, the pages look as they always have.
func TestBrandingUnsetChangesNothing(t *testing.T) {
	for name, page := range map[string]string{
		"sign-in":         renderBranded(t, nil, LoginPage(LoginPageData{})),
		"empty sign-in":   renderBranded(t, &Branding{}, LoginPage(LoginPageData{})),
		"forgot password": renderBranded(t, nil, PasswordResetRequestPage(PasswordResetRequestData{})),
		"menu":            renderBranded(t, nil, WebmailSidebarLogout()),
		"console":         renderBranded(t, nil, AdminShell(AdminShellPage{Section: AdminSectionUsers, Content: AdminUsersPage(AdminUsersData{})})),
	} {
		if strings.Contains(page, "data-branding-") {
			t.Errorf("the %s page shows branding with none set", name)
		}
	}
	if page := renderBranded(t, nil, LoginPage(LoginPageData{})); !strings.Contains(page, ">"+tagline()+"<") {
		t.Errorf("the sign-in page lost its tagline")
	}
}

func tagline() string { return i18n.T(context.Background(), "signin.tagline") }

// The sign-in page shows the server's name instead of the tagline, the
// message above the form as plain text, and where to get help.
func TestSignInPageShowsTheServersBranding(t *testing.T) {
	page := renderBranded(t, &exampleBranding, LoginPage(LoginPageData{}))
	for _, want := range []string{
		`data-branding-server-name>Example Co. mail</p>`,
		"Maintenance on Saturday.\nUse your work username. &lt;b&gt;Thanks&lt;/b&gt;",
		`href="https://help.example.com" target="_blank" rel="noopener noreferrer"`, "Get help",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the sign-in page lacks %q", want)
		}
	}
	if strings.Contains(page, ">"+tagline()+"<") {
		t.Error("the sign-in page shows the tagline as well as the server's name")
	}
	// The message keeps the line breaks it was written with.
	if !strings.Contains(page, "whitespace-pre-line") {
		t.Error("the message loses its line breaks")
	}
	if message, form := strings.Index(page, "data-branding-sign-in-message"), strings.Index(page, "data-login-form"); message < 0 || message > form {
		t.Error("the message isn't above the form")
	}

	forgot := renderBranded(t, &exampleBranding, PasswordResetRequestPage(PasswordResetRequestData{}))
	if !strings.Contains(forgot, `data-branding-support`) || strings.Contains(forgot, "data-branding-sign-in-message") {
		t.Error("the Forgot password page should offer help, and only that")
	}
}

// An email address opens the mail app, not a new tab, and the account
// menu offers it next to Sign out.
func TestSupportEmailInTheAccountMenu(t *testing.T) {
	branding := Branding{SupportHref: "mailto:help@example.com"}
	menu := renderBranded(t, &branding, WebmailSidebarLogout())
	if !strings.Contains(menu, `href="mailto:help@example.com"`) || strings.Contains(menu, `target="_blank"`) || !strings.Contains(menu, "Get help") {
		t.Errorf("the account menu = %q", menu)
	}
	if help, out := strings.Index(menu, "data-branding-support"), strings.Index(menu, "/auth/logout"); help < 0 || help > out {
		t.Error("Get help isn't next to Sign out")
	}

	console := renderBranded(t, &exampleBranding, AdminShell(AdminShellPage{Section: AdminSectionUsers, Content: AdminUsersPage(AdminUsersData{})}))
	if !strings.Contains(console, `data-branding-server-name>Example Co. mail</p>`) {
		t.Error("the console doesn't show the server's name")
	}
}
