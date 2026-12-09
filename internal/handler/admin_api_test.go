package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// apiCall sends one request to the admin API, with token as its bearer
// token when there is one.
func apiCall(t *testing.T, stack http.Handler, method, path, token string, headers ...string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	request := httptest.NewRequest(method, auth.AdminAPIPath+path, nil)
	request.Header.Set("User-Agent", "hr-sync/2.1")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response := httptest.NewRecorder()
	stack.ServeHTTP(response, request)
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s %s answered %d with no JSON: %q", method, path, response.Code, response.Body.String())
	}
	return response, body
}

func apiErrorCode(body map[string]any) string {
	refusal, _ := body["error"].(map[string]any)
	code, _ := refusal["code"].(string)
	return code
}

// apiServiceAccount makes a service account with role, over groupIDs or
// everyone, and a token for it, as the signed-in administrator.
func apiServiceAccount(t *testing.T, manager *auth.Manager, sessionCookie *http.Cookie, name string, role authz.Role, groupIDs ...string) (auth.ServiceAccount, string) {
	t.Helper()
	session, err := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	if err != nil || session == nil {
		t.Fatalf("administrator session = %v, %v", session, err)
	}
	account, err := manager.CreateServiceAccount(t.Context(), auth.CreateServiceAccountOptions{
		ActorUserID: session.UserID, ActorSessionID: session.ID, Name: name, Role: role, GroupIDs: groupIDs,
	})
	if err != nil {
		t.Fatalf("create service account %s: %v", name, err)
	}
	token, err := manager.CreateAPIToken(t.Context(), auth.CreateAPITokenOptions{
		ActorUserID: session.UserID, ActorSessionID: session.ID, ServiceAccountID: account.ID, Name: "Nightly", Lifetime: 30 * 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("create token for %s: %v", name, err)
	}
	return account, token.Token
}

func apiUsernames(t *testing.T, body map[string]any) []string {
	t.Helper()
	data, ok := body["data"].([]any)
	if !ok {
		t.Fatalf("no data in %v", body)
	}
	var names []string
	for _, item := range data {
		names = append(names, item.(map[string]any)["username"].(string))
	}
	return names
}

func TestAdminAPIListsAndShowsPeople(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe", "blake.hart")
	addBulkPeople(t, db, "disabled", "casey.lin")
	for _, statement := range []string{
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-crew', 'Crew', 'crew', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-crew', 'alex.rowe', CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleHelpDesk)

	// No token, or a session cookie instead of one, signs nothing in.
	response, body := apiCall(t, stack, http.MethodGet, "/users", "")
	if response.Code != http.StatusUnauthorized || apiErrorCode(body) != "unauthorized" || response.Header().Get("WWW-Authenticate") == "" ||
		response.Header().Get("X-Request-ID") == "" || body["error"].(map[string]any)["request_id"] != response.Header().Get("X-Request-ID") {
		t.Fatalf("without a token = %d %v %v", response.Code, response.Header(), body)
	}
	request := httptest.NewRequest(http.MethodGet, auth.AdminAPIPath+"/users", nil)
	request.AddCookie(sessionCookie)
	withCookie := httptest.NewRecorder()
	stack.ServeHTTP(withCookie, request)
	if withCookie.Code != http.StatusUnauthorized {
		t.Fatalf("with the console's cookie = %d %q", withCookie.Code, withCookie.Body.String())
	}
	if response, _ := apiCall(t, stack, http.MethodGet, "/users", "gofer_at_"+strings.Repeat("0", 64)); response.Code != http.StatusUnauthorized {
		t.Fatalf("with an unknown token = %d", response.Code)
	}
	// Two tokens are none.
	twice := httptest.NewRequest(http.MethodGet, auth.AdminAPIPath+"/users", nil)
	twice.Header.Add("Authorization", "Bearer "+token)
	twice.Header.Add("Authorization", "Bearer "+token)
	twiceResponse := httptest.NewRecorder()
	stack.ServeHTTP(twiceResponse, twice)
	if twiceResponse.Code != http.StatusUnauthorized {
		t.Fatalf("with two Authorization headers = %d", twiceResponse.Code)
	}
	// A request ID that could garble the log is replaced.
	if response, _ := apiCall(t, stack, http.MethodGet, "/users", "", "X-Request-ID", "two words"); response.Header().Get("X-Request-ID") == "two words" || response.Header().Get("X-Request-ID") == "" {
		t.Fatalf("odd request ID answered as %q", response.Header().Get("X-Request-ID"))
	}

	response, body = apiCall(t, stack, http.MethodGet, "/users", token, "X-Request-ID", "nightly-42")
	if response.Code != http.StatusOK || !slices.Equal(apiUsernames(t, body), []string{"alex.rowe", "blake.hart", "casey.lin"}) ||
		body["matching"] != float64(3) || body["next_cursor"] != nil || response.Header().Get("X-Request-ID") != "nightly-42" ||
		!strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("list = %d %v %v", response.Code, response.Header(), body)
	}

	// Pages follow each other by cursor.
	response, body = apiCall(t, stack, http.MethodGet, "/users?limit=2", token)
	cursor, _ := body["next_cursor"].(string)
	if !slices.Equal(apiUsernames(t, body), []string{"alex.rowe", "blake.hart"}) || cursor == "" {
		t.Fatalf("first page = %v", body)
	}
	response, body = apiCall(t, stack, http.MethodGet, "/users?limit=2&cursor="+cursor, token)
	if !slices.Equal(apiUsernames(t, body), []string{"casey.lin"}) || body["next_cursor"] != nil {
		t.Fatalf("second page = %v", body)
	}

	for query, want := range map[string][]string{
		"status=disabled": {"casey.lin"},
		"search=blak":     {"blake.hart"},
		"group=g-crew":    {"alex.rowe"},
	} {
		if response, body := apiCall(t, stack, http.MethodGet, "/users?"+query, token); response.Code != http.StatusOK || !slices.Equal(apiUsernames(t, body), want) {
			t.Errorf("list with %s = %d %v", query, response.Code, body)
		}
	}
	for query, field := range map[string]string{
		"status=sleeping": "status", "limit=0": "limit", "limit=201": "limit", "limit=two": "limit",
		"cursor=not-ours": "cursor", "cursor=" + adminAPICursor(-1): "cursor",
	} {
		response, body := apiCall(t, stack, http.MethodGet, "/users?"+query, token)
		fields, _ := body["error"].(map[string]any)["fields"].(map[string]any)
		if response.Code != http.StatusBadRequest || apiErrorCode(body) != "invalid" || fields[field] == nil {
			t.Errorf("list with %s = %d %v", query, response.Code, body)
		}
	}

	if _, err := db.Write().ExecContext(t.Context(), `UPDATE users SET mfa_required = 1 WHERE id = 'alex.rowe'`); err != nil {
		t.Fatal(err)
	}
	response, body = apiCall(t, stack, http.MethodGet, "/users/alex.rowe", token)
	person, _ := body["data"].(map[string]any)
	twoStep, _ := person["two_step"].(map[string]any)
	if response.Code != http.StatusOK || person["username"] != "alex.rowe" || person["kind"] != "user" || person["status"] != "active" ||
		twoStep["required"] != true || twoStep["set_up"] != false {
		t.Fatalf("one person = %d %v", response.Code, body)
	}
	if response, body := apiCall(t, stack, http.MethodGet, "/users/nobody.here", token); response.Code != http.StatusNotFound || apiErrorCode(body) != "not_found" {
		t.Fatalf("nobody = %d %v", response.Code, body)
	}

	// Refusals are said in the request's language.
	response, body = apiCall(t, stack, http.MethodGet, "/users?limit=0", token, "Accept-Language", "es")
	if message := body["error"].(map[string]any)["message"]; message != i18n.Translate(i18n.Locale("es"), "admin.api.error.invalid") {
		t.Fatalf("Spanish refusal = %v", body)
	}
	if response, body := apiCall(t, stack, http.MethodDelete, "/users", token); response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, POST" || apiErrorCode(body) != "method_not_allowed" {
		t.Fatalf("DELETE /users = %d %v %v", response.Code, response.Header(), body)
	}
	if response, body := apiCall(t, stack, http.MethodGet, "/groups-of-nothing", token); response.Code != http.StatusNotFound || apiErrorCode(body) != "not_found" {
		t.Fatalf("unknown address = %d %v", response.Code, body)
	}

	// A token was used: its page says so, with the program it came from.
	var client string
	if err := db.Read().QueryRow(`SELECT COALESCE(last_used_client, '') FROM api_tokens`).Scan(&client); err != nil || client != "hr-sync/2.1" {
		t.Fatalf("last used client = %q, %v", client, err)
	}
}

func TestAdminAPIKeepsToTheServiceAccountsRole(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe", "blake.hart")
	for _, statement := range []string{
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-crew', 'Crew', 'crew', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-crew', 'alex.rowe', CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}

	// A role over one group sees that group's people only.
	_, crew := apiServiceAccount(t, manager, sessionCookie, "crew-sync", authz.RoleHelpDesk, "g-crew")
	if response, body := apiCall(t, stack, http.MethodGet, "/users", crew); response.Code != http.StatusOK || !slices.Equal(apiUsernames(t, body), []string{"alex.rowe"}) {
		t.Fatalf("scoped list = %d %v", response.Code, body)
	}
	if response, _ := apiCall(t, stack, http.MethodGet, "/users/blake.hart", crew); response.Code != http.StatusNotFound {
		t.Fatalf("someone outside the group = %d", response.Code)
	}

	// A role that can't see people is refused, and the refusal is kept.
	_, operator := apiServiceAccount(t, manager, sessionCookie, "monitor", authz.RoleOperator)
	if response, body := apiCall(t, stack, http.MethodGet, "/users", operator); response.Code != http.StatusForbidden || apiErrorCode(body) != "forbidden" {
		t.Fatalf("operator's list = %d %v", response.Code, body)
	}
	var refused int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'access.denied' AND actor_kind = 'token' AND actor_label = 'monitor' AND token_id != ''`).Scan(&refused); err != nil || refused != 1 {
		t.Fatalf("refusals recorded = %d, %v", refused, err)
	}

	// Disabling the service account, or revoking the token, stops it.
	session, _ := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	account, token := apiServiceAccount(t, manager, sessionCookie, "payroll", authz.RoleAuditor)
	if response, _ := apiCall(t, stack, http.MethodGet, "/users", token); response.Code != http.StatusOK {
		t.Fatalf("before disabling = %d", response.Code)
	}
	if err := manager.SetServiceAccountDisabled(t.Context(), session.UserID, session.ID, account.ID, true); err != nil {
		t.Fatal(err)
	}
	if response, _ := apiCall(t, stack, http.MethodGet, "/users", token); response.Code != http.StatusUnauthorized {
		t.Fatalf("disabled service account = %d", response.Code)
	}
}

func TestAdminAPIRateLimits(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	window := newAdminAPIWindow(3)
	window.now = func() time.Time { return now }
	for range 3 {
		if wait := window.take("token-1"); wait != 0 {
			t.Fatalf("within the limit waits %s", wait)
		}
		now = now.Add(10 * time.Second)
	}
	if wait := window.take("token-1"); wait != 30*time.Second {
		t.Fatalf("past the limit waits %s, want until the first falls out", wait)
	}
	if wait := window.take("token-2"); wait != 0 {
		t.Fatalf("another token waits %s", wait)
	}
	now = now.Add(30 * time.Second)
	if wait := window.take("token-1"); wait != 0 {
		t.Fatalf("a minute after the first, waits %s", wait)
	}
	if wait := window.take("token-1"); wait != 10*time.Second {
		t.Fatalf("right after, waits %s, want until the second falls out", wait)
	}
	for range 3 {
		window.add("198.51.100.7")
	}
	if wait := window.wait("198.51.100.7"); wait != time.Minute {
		t.Fatalf("failures wait %s", wait)
	}
	now = now.Add(2 * time.Minute)
	if wait := window.wait("198.51.100.7"); wait != 0 || len(window.seen) != 0 {
		t.Fatalf("old failures still wait %s, %d keys kept", wait, len(window.seen))
	}

	// The API answers 429 with how long to wait.
	manager, _, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleAuditor)
	saved := adminAPITokens
	adminAPITokens = newAdminAPIWindow(1)
	t.Cleanup(func() { adminAPITokens = saved })
	if response, _ := apiCall(t, stack, http.MethodGet, "/users", token); response.Code != http.StatusOK {
		t.Fatalf("first request = %d", response.Code)
	}
	response, body := apiCall(t, stack, http.MethodGet, "/users", token)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "60" || apiErrorCode(body) != "rate_limited" {
		t.Fatalf("second request = %d %v %v", response.Code, response.Header(), body)
	}

	// An address that keeps sending wrong tokens is turned away, even
	// with a right one, until a minute has passed.
	savedFailures := adminAPIFailures
	adminAPIFailures = newAdminAPIWindow(2)
	t.Cleanup(func() { adminAPIFailures = savedFailures })
	for _, wrong := range []string{"gofer_at_wrong", ""} {
		if response, _ := apiCall(t, stack, http.MethodGet, "/users", wrong); response.Code != http.StatusUnauthorized {
			t.Fatalf("token %q = %d", wrong, response.Code)
		}
	}
	adminAPITokens = newAdminAPIWindow(10)
	if response, body := apiCall(t, stack, http.MethodGet, "/users", token); response.Code != http.StatusTooManyRequests || apiErrorCode(body) != "rate_limited" {
		t.Fatalf("after wrong tokens = %d %v", response.Code, body)
	}
}

// The API description says what the API does: every route is in it and
// nothing else, and what it says a person looks like is what comes back.
func TestAdminAPIMatchesItsDescription(t *testing.T) {
	raw, err := os.ReadFile("../../docs/admin-api.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OpenAPI string                               `json:"openapi"`
		Servers []struct{ URL string }               `json:"servers"`
		Paths   map[string]map[string]map[string]any `json:"paths"`
		Comps   struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
				Required   []string       `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("docs/admin-api.json doesn't parse: %v", err)
	}
	if doc.OpenAPI != "3.1.0" || len(doc.Servers) != 1 || doc.Servers[0].URL != auth.AdminAPIPath {
		t.Fatalf("description header = %q %v", doc.OpenAPI, doc.Servers)
	}
	var routes, described []string
	for _, route := range (&Handler{}).adminAPIRoutes() {
		routes = append(routes, route.method+" "+route.path)
	}
	for path, operations := range doc.Paths {
		for method := range operations {
			described = append(described, strings.ToUpper(method)+" "+path)
		}
	}
	sort.Strings(routes)
	sort.Strings(described)
	if !slices.Equal(routes, described) {
		t.Fatalf("routes %v, described %v", routes, described)
	}

	// Every refusal code has words in every language.
	var errorSchema struct {
		Properties struct {
			Error struct {
				Properties struct {
					Code struct {
						Enum []string `json:"enum"`
					} `json:"code"`
				} `json:"properties"`
			} `json:"error"`
		} `json:"properties"`
	}
	schemas := map[string]json.RawMessage{}
	var components struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	_ = json.Unmarshal(raw, &components)
	schemas = components.Components.Schemas
	if err := json.Unmarshal(schemas["Error"], &errorSchema); err != nil || len(errorSchema.Properties.Error.Properties.Code.Enum) == 0 {
		t.Fatalf("Error schema = %s, %v", schemas["Error"], err)
	}
	codes := errorSchema.Properties.Error.Properties.Code.Enum
	for _, code := range []string{"follow_up_failed", "try_later", "unauthorized", "method_not_allowed", "rate_limited", "internal"} {
		if !slices.Contains(codes, code) {
			t.Errorf("refusal %q isn't described", code)
		}
	}
	for code := range adminAPIRefusals {
		if !slices.Contains(codes, string(code)) {
			t.Errorf("refusal %q isn't described", code)
		}
	}
	for _, code := range errorSchema.Properties.Error.Properties.Code.Enum {
		key := "admin.api.error." + code
		if message := i18n.Translate(i18n.English, key); message == key || message == "" {
			t.Errorf("refusal %q has no message", code)
		}
	}

	// What comes back has exactly the described fields.
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe")
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleAuditor)
	_, list := apiCall(t, stack, http.MethodGet, "/users", token)
	_, one := apiCall(t, stack, http.MethodGet, "/users/alex.rowe", token)
	_, changer := apiServiceAccount(t, manager, sessionCookie, "desk", authz.RoleUserAdmin)
	_, changed := apiSend(t, stack, http.MethodPost, "/users/alex.rowe/disable", changer, "")
	for name, got := range map[string]map[string]any{
		"User":       list["data"].([]any)[0].(map[string]any),
		"UserDetail": one["data"].(map[string]any),
		"Changed":    changed,
	} {
		schema := doc.Comps.Schemas[name]
		var keys, described []string
		for key := range got {
			keys = append(keys, key)
		}
		for key := range schema.Properties {
			described = append(described, key)
		}
		sort.Strings(keys)
		sort.Strings(described)
		required := slices.Clone(schema.Required)
		sort.Strings(required)
		// A person's fields are always there; a change's sessions_ended
		// only when the change ends sessions.
		if name == "Changed" {
			required = described
		}
		if !slices.Equal(keys, described) || !slices.Equal(required, described) {
			t.Errorf("%s: answered %v, described %v, required %v", name, keys, described, required)
		}
	}
}
