package handler

import (
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// newAdminSearchFixture is a console with everything its search can list.
func newAdminSearchFixture(t *testing.T) *ownedAdminDiagnosticFixture {
	t.Helper()
	f := newOwnedAdminDiagnosticFixture(t)
	f.manager.Config().SignInProviders = []auth.SignInProviderSetup{{Method: policy.SignInGoogle}, {Method: policy.SignInMicrosoft}, {Method: policy.SignInOIDC}}
	network, err := httpguard.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	f.admin.SetNetworkConfig(network)
	f.admin.SetConfiguration([]models.ConfigSetting{{Name: "GOFER_ADDR", Group: models.ConfigGroupServer, Value: "127.0.0.1:9191", FromEnvironment: true}})
	return f
}

// For every role, each result opens a page the role may see, which has the
// setting the result is for.
func TestAdminSearchLeadsToWhatTheRoleAllows(t *testing.T) {
	f := newAdminSearchFixture(t)
	link := regexp.MustCompile(`<a href="([^"]+)"`)
	found := map[authz.Role]map[string]bool{}
	for _, role := range authz.Roles() {
		setAdministratorRole(t, f.system, role)
		search := f.request(views.AdminSearchPath)
		if search.Code != http.StatusOK {
			t.Fatalf("%s: search = %d %q", role, search.Code, search.Body.String())
		}
		pages := map[string]string{}
		found[role] = map[string]bool{}
		for _, match := range link.FindAllStringSubmatch(search.Body.String(), -1) {
			href := html.UnescapeString(match[1])
			found[role][href] = true
			path, anchor, _ := strings.Cut(href, "#")
			if _, loaded := pages[path]; !loaded {
				page := f.request(path)
				if page.Code != http.StatusOK {
					t.Errorf("%s: %s = %d", role, path, page.Code)
				}
				pages[path] = page.Body.String()
			}
			// Some pages ask the administrator to verify first, which the search
			// shows in place of the setting.
			if anchor != "" && !strings.Contains(pages[path], `data-setting-anchor="`+anchor+`"`) && !strings.Contains(pages[path], "data-security-step-up") {
				t.Errorf("%s: %s has no setting %q", role, path, anchor)
			}
		}
	}

	super, helpDesk := found[authz.RoleSuperAdmin], found[authz.RoleHelpDesk]
	for key := range adminPolicySettings {
		setting, _ := policy.Lookup(key)
		href := views.AdminDefaultPolicyTabPath(adminPolicyTabOf(setting)) + "#" + strings.NewReplacer(".", "-", "_", "-").Replace(key)
		if !super[href] {
			t.Errorf("a super administrator's search has no %s", href)
		}
		if helpDesk[href] {
			t.Errorf("help desk's search has %s", href)
		}
	}
	for href, want := range map[string]bool{
		"/admin/users": true, "/admin/activity": true, "/admin/account#passkeys": true,
		"/admin/policies": false, "/admin/activity#security-retention": false, "/admin/system/configuration#gofer-addr": false, "/admin/security/sign-in-setup#sign-in-oidc": false, "/admin/system/health#system-health-sync": false, "/admin/security/network#network-clients": false,
	} {
		if helpDesk[href] != want || !super[href] {
			t.Errorf("%s: help desk %v (want %v), super administrator %v", href, helpDesk[href], want, super[href])
		}
	}
}

// Once they have verified, the settings behind it are there too.
func TestAdminSearchFindsSettingsBehindVerification(t *testing.T) {
	_, _, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	search := getSecuritySettingsPath(t, stack, views.AdminSearchPath, sessionCookie).Body.String()
	for path, anchors := range map[string][]string{
		auth.ManagementAccountPath:   {"local-sign-in", "password", "passkeys", "authenticator-app", "recovery-codes", "sessions", "security-activity"},
		"/admin/activity":            {"security-retention"},
		views.AdminAuditActivityPath: {"audit-retention"},
	} {
		page := getSecuritySettingsPath(t, stack, path, sessionCookie).Body.String()
		for _, anchor := range anchors {
			if !strings.Contains(search, `href="`+path+"#"+anchor+`"`) || !strings.Contains(page, `data-setting-anchor="`+anchor+`"`) {
				t.Errorf("%s: %q isn't in the search and on the page", path, anchor)
			}
		}
	}
}

// The server's settings are found by their names. Their values stay out of
// the list.
func TestAdminSearchListsServerSettingsWithoutValues(t *testing.T) {
	body := newAdminSearchFixture(t).request(views.AdminSearchPath).Body.String()
	if !strings.Contains(body, `href="/admin/system/configuration#gofer-addr"`) || strings.Contains(body, "127.0.0.1:9191") {
		t.Fatalf("search = %q", body)
	}
}

func TestAdminSearchNeedsAnAdministrator(t *testing.T) {
	_, _, stack, _, _ := completedSecuritySettingsStack(t)
	response := httptest.NewRecorder()
	stack.ServeHTTP(response, httptest.NewRequest(http.MethodGet, views.AdminSearchPath, nil))
	if response.Code == http.StatusOK || strings.Contains(response.Body.String(), "/admin/users") {
		t.Fatalf("signed out: %d %q", response.Code, response.Body.String())
	}
}
