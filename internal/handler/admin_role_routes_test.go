package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// consoleRoute is a console route and the permission it was registered
// with.
type consoleRoute struct {
	pattern    string
	permission authz.Permission
}

func consoleRoutes(t *testing.T) []consoleRoute {
	t.Helper()
	var routes []consoleRoute
	(&Handler{}).registerConsoleRoutes(func(pattern string, permission authz.Permission, _ http.HandlerFunc) {
		routes = append(routes, consoleRoute{pattern, permission})
	})
	if len(routes) < 50 {
		t.Fatalf("only %d console routes", len(routes))
	}
	return routes
}

// setAdministratorRole gives every administrator role.
func setAdministratorRole(t *testing.T, db *storage.DB, role authz.Role) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE admin_role_assignments SET role = ?`, string(role)); err != nil {
		t.Fatal(err)
	}
}

// sessionCSRFProof is the proof a page would render for a form posting to
// path, from the session's cookie, as auth computes it.
func sessionCSRFProof(sessionToken, path string) string {
	key := hmac.New(sha256.New, []byte(sessionToken))
	key.Write([]byte("gofer-csrf-session-key-v1"))
	mac := hmac.New(sha256.New, key.Sum(nil))
	mac.Write([]byte("gofer-csrf-action-v1"))
	mac.Write([]byte{0})
	mac.Write([]byte("POST\x00" + path))
	return hex.EncodeToString(mac.Sum(nil))
}

// Every console page and action is open only to administrators whose role
// includes its permission: an administrator whose role doesn't is refused
// before anything is read or changed.
func TestEveryConsoleRouteChecksItsPermission(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	wildcard := regexp.MustCompile(`\{[^}]*\}`)
	refusals := 0
	for _, route := range consoleRoutes(t) {
		if _, known := authz.Lookup(route.permission); !known {
			t.Errorf("%s has no known permission (%q)", route.pattern, route.permission)
			continue
		}
		// A role without the permission. Every role may see the Overview
		// and the Activity, so those have no one to refuse.
		var without authz.Role
		for _, role := range authz.Roles() {
			if !authz.RoleAllows(role, route.permission) {
				without = role
				break
			}
		}
		if without == "" {
			if route.permission != authz.OverviewRead && route.permission != authz.ActivityRead {
				t.Errorf("%s: every role has %s", route.pattern, route.permission)
			}
			continue
		}
		setAdministratorRole(t, db, without)
		method, path, _ := strings.Cut(route.pattern, " ")
		path = strings.ReplaceAll(path, "{$}", "")
		path = wildcard.ReplaceAllString(path, "sample")
		var request *http.Request
		if method == http.MethodPost {
			form := url.Values{auth.CSRFFormFieldName: {sessionCSRFProof(sessionCookie.Value, path)}}
			request = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			request = httptest.NewRequest(method, path, nil)
		}
		request.AddCookie(sessionCookie)
		response := httptest.NewRecorder()
		stack.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "Your administrator role doesn't allow this.") {
			t.Errorf("%s %s as %s = %d %q", method, path, without, response.Code, response.Body.String())
			continue
		}
		refusals++
	}
	if refusals < 50 {
		t.Fatalf("only %d routes were refused", refusals)
	}
}

// The console shows each administrator the sections and actions their
// role allows, and nothing else.
func TestConsoleOffersWhatTheRoleAllows(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "role-mail-user")
	get := func(path string) string {
		t.Helper()
		response := getSecuritySettingsPath(t, stack, path, sessionCookie)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q", path, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	sections := func(body string) map[string]bool {
		found := map[string]bool{}
		for _, match := range regexp.MustCompile(`data-admin-navigation-label="([^"]+)"`).FindAllStringSubmatch(body, -1) {
			found[match[1]] = true
		}
		return found
	}

	setAdministratorRole(t, db, authz.RoleHelpDesk)
	overview := get("/admin/overview")
	nav := sections(overview)
	for section, want := range map[string]bool{
		"Overview": true, "Users": true, "Groups": true, "Activity": true,
		"Administrators": false, "Policies": false, "Mail security": false, "Avatars": false,
	} {
		if nav[section] != want {
			t.Errorf("help desk sees %s = %v, want %v (%v)", section, nav[section], want, nav)
		}
	}
	if !strings.Contains(overview, ">Active<") || strings.Contains(overview, `text-muted-foreground">Administrators</p>`) {
		t.Errorf("help desk's Overview cards: %s", overview)
	}
	users := get("/admin/users")
	for _, want := range []string{"/admin/users/role-mail-user/sign-out", "/admin/users/role-mail-user/credential-reset", "/admin/users/role-mail-user/status"} {
		if !strings.Contains(users, want) {
			t.Errorf("help desk isn't offered %s", want)
		}
	}
	for _, unwanted := range []string{"/admin/users/role-mail-user/mfa-policy", "/admin/users/role-mail-user/delete"} {
		if strings.Contains(users, unwanted) {
			t.Errorf("help desk is offered %s", unwanted)
		}
	}

	// An Operator sees no one, and the Overview still opens for them.
	setAdministratorRole(t, db, authz.RoleOperator)
	overview = get("/admin/overview")
	nav = sections(overview)
	if !nav["Overview"] || !nav["Avatars"] || nav["Users"] || nav["Groups"] {
		t.Errorf("operator's sections = %v", nav)
	}
	if strings.Contains(overview, ">Active<") || strings.Contains(overview, `data-admin-overview-item="reset_requests"`) {
		t.Errorf("operator's Overview counts people: %s", overview)
	}

	// A help desk can't open an administrator's page: to them it's like
	// someone who doesn't exist.
	setAdministratorRole(t, db, authz.RoleHelpDesk)
	var administratorID string
	if err := db.Read().QueryRow(`SELECT id FROM users WHERE user_type = 'management' LIMIT 1`).Scan(&administratorID); err != nil {
		t.Fatal(err)
	}
	missing := getSecuritySettingsPath(t, stack, "/admin/users/no-such-person", sessionCookie)
	response := getSecuritySettingsPath(t, stack, "/admin/users/"+administratorID, sessionCookie)
	if response.Code != missing.Code || response.Header().Get("Location") != missing.Header().Get("Location") || response.Code == http.StatusOK {
		t.Errorf("help desk opening an administrator's page = %d %q, someone missing = %d %q",
			response.Code, response.Header().Get("Location"), missing.Code, missing.Header().Get("Location"))
	}
}
