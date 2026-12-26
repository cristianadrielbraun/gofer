package handler

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func csrfProofForSession(t *testing.T, manager *auth.Manager, sessionToken, action string) string {
	t.Helper()
	probe := manager.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, auth.CSRFToken(r.Context(), http.MethodPost, action))
	}))
	probePath := "/settings/security"
	if session, err := manager.GetSessionByToken(t.Context(), sessionToken); err == nil && session != nil {
		if user, err := manager.GetUserByID(t.Context(), session.UserID); err == nil && user != nil && user.IsManagement() {
			probePath = "/admin/account"
		}
	}
	request := httptest.NewRequest(http.MethodGet, probePath, nil)
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: sessionToken})
	recorder := httptest.NewRecorder()
	probe.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || len(recorder.Body.String()) != 64 {
		t.Fatalf("CSRF proof probe = status:%d token:%q", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func csrfProofFromForm(t *testing.T, body, action string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)<form[^>]*action="` + regexp.QuoteMeta(action) + `"[^>]*>.*?<input type="hidden" name="_csrf" value="([0-9a-f]{64})">`)
	match := pattern.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("rendered page omitted CSRF proof for %q", action)
	}
	return match[1]
}

// Every action of the admin console is refused without the proof that its
// own page asked for it, whatever the administrator may do.
func TestEveryConsoleActionNeedsItsCSRFProof(t *testing.T) {
	_, _, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	wildcard := regexp.MustCompile(`\{[^}]*\}`)
	actions := 0
	for _, route := range consoleRoutes(t) {
		method, path, _ := strings.Cut(route.pattern, " ")
		if method == http.MethodGet {
			continue
		}
		actions++
		path = wildcard.ReplaceAllString(path, "sample")
		request := httptest.NewRequest(method, path, nil)
		request.AddCookie(sessionCookie)
		response := httptest.NewRecorder()
		stack.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "invalid CSRF token") {
			t.Errorf("%s %s without a CSRF proof = %d %q", method, path, response.Code, response.Body.String())
		}
	}
	if actions < 30 {
		t.Fatalf("only %d console actions", actions)
	}
}

// The diagnostics pages' buttons carry the proof the console asks for. An
// owner's Settings show the same pages at addresses that don't ask.
func TestConsoleDiagnosticsButtonsCarryTheirCSRFProof(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	for path, page := range map[string]string{
		"/admin/avatar-backfill/recheck": views.AdminAvatarsPath,
		"/admin/avatar-backfill/cancel":  views.AdminAvatarsPath,
		"/admin/contacts/backfill":       views.AdminContactsPath,
	} {
		if got := csrfProofFromForm(t, f.request(page).Body.String(), path); got != sessionCSRFProof(f.session.Token, path) {
			t.Errorf("%s: the proof for %s is another action's", page, path)
		}
	}
	form := url.Values{auth.CSRFFormFieldName: {csrfProofFromForm(t, f.request(views.AdminAvatarsPath).Body.String(), "/admin/avatar-backfill/cancel")}}
	request := httptest.NewRequest(http.MethodPost, "/admin/avatar-backfill/cancel", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: f.session.Token})
	response := httptest.NewRecorder()
	f.http.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Errorf("stopping the avatar check from its page = %d %q", response.Code, response.Body.String())
	}

	// The update check asks through htmx, and its answer replaces the
	// button, so each one brings the proof along.
	health := html.UnescapeString(f.request(views.AdminSystemHealthPath).Body.String())
	if want := `hx-vals="{"_csrf": "` + sessionCSRFProof(f.session.Token, views.AdminSystemHealthUpdateCheckPath) + `"}"`; !strings.Contains(health, want) {
		t.Errorf("System health's update check is missing %s", want)
	}
}

func TestAdminSecurityFormsRequireRenderedSessionCSRFProof(t *testing.T) {
	handler, db := newAccountOwnershipTestHandler(t)
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, auth_version,
			user_type, is_admin, created_at, updated_at
		) VALUES ('management-admin', 'management-admin', 'management-admin',
			'Management Admin', 'active', 1, 'management', 1, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert management administrator: %v", err)
	}
	giveAdministratorsRoles(t, db.Write())
	manager := auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, db)
	handler.auth = manager
	session, err := manager.CreateAuthenticatedSession(
		t.Context(), "management-admin", "test-agent",
		auth.AuthenticationMethodPassword, auth.AssuranceLevelMultiFactor,
	)
	if err != nil {
		t.Fatalf("CreateAuthenticatedSession() error = %v", err)
	}
	if steppedUp, err := manager.RecordSessionStepUp(
		t.Context(), session.UserID, session.ID, auth.AuthenticationMethodTOTP,
	); err != nil || !steppedUp {
		t.Fatalf("RecordSessionStepUp() = %t, %v", steppedUp, err)
	}
	seeded := storage.OutboundProxy{ID: storage.NewOutboundProxyID(), Name: "Office", Type: "http", Host: "proxy.example.test", Port: 3128}
	if err := db.SaveOutboundProxy(t.Context(), seeded, "management-admin"); err != nil {
		t.Fatalf("seed proxy: %v", err)
	}
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	stack := manager.Middleware(mux)

	request := httptest.NewRequest(http.MethodGet, "/admin/security", nil)
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("admin security page status = %d body=%q", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), session.Token) {
		t.Fatal("admin security page exposed the raw session bearer")
	}
	const action = "/admin/security/proxies"
	actions := []string{
		action,
		"/admin/security/proxies/" + seeded.ID + "/delete",
	}
	proofs := map[string]string{}
	seenProofs := map[string]bool{}
	for _, formAction := range actions {
		proofs[formAction] = csrfProofFromForm(t, recorder.Body.String(), formAction)
		if seenProofs[proofs[formAction]] {
			t.Fatalf("rendered CSRF proof was reused across actions: %q", formAction)
		}
		seenProofs[proofs[formAction]] = true
	}
	proof := proofs[action]

	form := url.Values{"name": {"Lab"}, "type": {"http"}, "host": {"proxy.lab.test"}, "port": {"8080"}}
	labProxies := func() int {
		t.Helper()
		var count int
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM outbound_proxies WHERE name = 'Lab'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	request = httptest.NewRequest(http.MethodPost, action, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	recorder = httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("missing-proof mutation status = %d, want 403", recorder.Code)
	}
	if labProxies() != 0 {
		t.Fatal("proxy saved by a rejected mutation")
	}

	form.Set(auth.CSRFFormFieldName, proof)
	request = httptest.NewRequest(http.MethodPost, action, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	recorder = httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("valid-proof mutation status = %d body=%q", recorder.Code, recorder.Body.String())
	}
	if labProxies() != 1 {
		t.Fatal("proxy not saved by a valid mutation")
	}
}

func TestAdminProxyMutationsRequireRecentStrongStepUp(t *testing.T) {
	handler, db := newAccountOwnershipTestHandler(t)
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, auth_version,
			user_type, is_admin, created_at, updated_at
		) VALUES ('management-admin', 'management-admin', 'management-admin',
			'Management Admin', 'active', 1, 'management', 1, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	giveAdministratorsRoles(t, db.Write())
	manager := auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, db)
	handler.auth = manager
	session, err := manager.CreateAuthenticatedSession(
		t.Context(), "management-admin", "admin browser",
		auth.AuthenticationMethodPassword, auth.AssuranceLevelMultiFactor,
	)
	if err != nil {
		t.Fatal(err)
	}
	seeded := storage.OutboundProxy{ID: storage.NewOutboundProxyID(), Name: "Office", Type: "http", Host: "proxy.example.test", Port: 3128}
	if err := db.SaveOutboundProxy(t.Context(), seeded, "management-admin"); err != nil {
		t.Fatal(err)
	}
	deletePath := "/admin/security/proxies/" + seeded.ID + "/delete"
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	stack := manager.Middleware(mux)

	pageRequest := httptest.NewRequest(http.MethodGet, "/admin/security", nil)
	pageRequest.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	// The page asks for verification when a change is sent (admin.js); the
	// server still refuses changes from the stale session below.
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-admin-security-verification`) ||
		!strings.Contains(page.Body.String(), `href="/admin/login"`) ||
		!strings.Contains(page.Body.String(), `method="post" data-step-up`) ||
		strings.Contains(page.Body.String(), "Recent administrator verification required") {
		t.Fatalf("stale admin security page = %d %q", page.Code, page.Body.String())
	}

	tests := []struct {
		path string
		form url.Values
	}{
		{path: "/admin/security/proxies", form: url.Values{"name": {"Lab"}, "type": {"http"}, "host": {"proxy.lab.test"}, "port": {"8080"}}},
		{path: deletePath, form: url.Values{}},
	}
	post := func(test struct {
		path string
		form url.Values
	}) *httptest.ResponseRecorder {
		t.Helper()
		test.form.Set(auth.CSRFFormFieldName, csrfProofFromForm(t, page.Body.String(), test.path))
		request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
		recorder := httptest.NewRecorder()
		stack.ServeHTTP(recorder, request)
		return recorder
	}
	staleRedirect := ""
	for index, test := range tests {
		recorder := post(test)
		if recorder.Code != http.StatusSeeOther || (!strings.HasPrefix(recorder.Header().Get("Location"), "/admin/security?") ||
			!strings.Contains(recorder.Header().Get("Location"), "verification_required=1") || !adminFlashFailed(t, recorder)) {
			t.Fatalf("stale mutation %q = %d %q", test.path, recorder.Code, recorder.Header().Get("Location"))
		}
		if index == 0 {
			staleRedirect = recorder.Header().Get("Location")
		}
	}
	stalePageRequest := httptest.NewRequest(http.MethodGet, staleRedirect, nil)
	stalePageRequest.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	stalePage := httptest.NewRecorder()
	stack.ServeHTTP(stalePage, stalePageRequest)
	if stalePage.Code != http.StatusOK ||
		!strings.Contains(stalePage.Body.String(), `id="admin-security-verification-dialog" role="dialog" tabindex="-1" data-base-ui-focusable data-slot="dialog-content" data-templ-default-open`) {
		t.Fatalf("stale mail-security redirect did not open verification dialog = %d %q", stalePage.Code, stalePage.Body.String())
	}
	assertOnlySeeded := func(t *testing.T) {
		t.Helper()
		var names []string
		rows, err := db.Read().Query(`SELECT name FROM outbound_proxies ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			names = append(names, name)
		}
		rows.Close()
		if strings.Join(names, ",") != "Office" {
			t.Fatalf("proxies after rejected mutation = %v", names)
		}
	}
	assertOnlySeeded(t)

	if steppedUp, err := manager.RecordSessionStepUp(
		t.Context(), session.UserID, session.ID, auth.AuthenticationMethodPassword,
	); err != nil || !steppedUp {
		t.Fatalf("RecordSessionStepUp(password) = %t, %v", steppedUp, err)
	}
	if recorder := post(tests[0]); recorder.Code != http.StatusSeeOther || (!strings.Contains(recorder.Header().Get("Location"), "verification_required=1") || !adminFlashFailed(t, recorder)) {
		t.Fatalf("weak admin step-up mutation = %d %q", recorder.Code, recorder.Header().Get("Location"))
	}
	assertOnlySeeded(t)

	if steppedUp, err := manager.RecordSessionStepUp(
		t.Context(), session.UserID, session.ID, auth.AuthenticationMethodTOTP,
	); err != nil || !steppedUp {
		t.Fatalf("RecordSessionStepUp(TOTP) = %t, %v", steppedUp, err)
	}
	recorder := post(tests[0])
	if recorder.Code != http.StatusSeeOther || adminFlashFailed(t, recorder) ||
		adminFlashMessage(t, recorder) != "Saved the proxy Lab. Accounts are reconnecting." {
		t.Fatalf("strong admin step-up mutation = %d %q flash=%q", recorder.Code, recorder.Header().Get("Location"), adminFlashMessage(t, recorder))
	}
}

func TestLogoutRequiresSessionCSRFBeforeRevocation(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("new auth session test database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	manager := auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, db)
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (id, username, username_normalized, name, status, auth_version, created_at, updated_at)
		VALUES ('user-id', 'user', 'user', 'User', 'active', 1, ?, ?)`, now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	session, err := manager.CreateSession(t.Context(), "user-id", "test-agent")
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	handler := &Handler{auth: manager}
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	stack := manager.Middleware(mux)

	request := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("missing-proof logout status = %d, want 403", recorder.Code)
	}
	if current, err := manager.GetSessionByToken(t.Context(), session.Token); err != nil || current == nil {
		t.Fatalf("session after rejected logout = %#v, %v", current, err)
	}

	proof := csrfProofForSession(t, manager, session.Token, "/auth/logout")
	form := url.Values{auth.CSRFFormFieldName: {proof}}
	request = httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	recorder = httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != "/login" {
		t.Fatalf("valid-proof logout = %d %q", recorder.Code, recorder.Header().Get("Location"))
	}
	if current, err := manager.GetSessionByToken(t.Context(), session.Token); err != nil || current != nil {
		t.Fatalf("session after valid logout = %#v, %v", current, err)
	}
}
