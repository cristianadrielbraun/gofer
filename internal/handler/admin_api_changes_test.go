package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// apiSend sends a change to the admin API with body as JSON, or no body
// when it's "".
func apiSend(t *testing.T, stack http.Handler, method, path, token, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	request := httptest.NewRequest(method, auth.AdminAPIPath+path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("User-Agent", "hr-sync/2.1")
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	stack.ServeHTTP(response, request)
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s %s answered %d with no JSON: %q", method, path, response.Code, response.Body.String())
	}
	return response, answer
}

func apiErrorField(body map[string]any, field string) any {
	refusal, _ := body["error"].(map[string]any)
	fields, _ := refusal["fields"].(map[string]any)
	return fields[field]
}

func givePassword(t *testing.T, db *storage.DB, userID string) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO password_credentials (user_id, password_hash) VALUES (?, 'fixture-password-hash')`, userID); err != nil {
		t.Fatal(err)
	}
}

// apiChangesRecorded counts the changes Activity keeps as made with a
// token by the service account named label.
func apiChangesRecorded(t *testing.T, db *storage.DB, label, action string) int {
	t.Helper()
	var count int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE actor_kind = 'token' AND actor_label = ? AND action = ? AND token_id != ''`, label, action).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestAdminAPIChangesPeople(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe")
	givePassword(t, db, "alex.rowe")
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)

	// Inviting someone hands back their invitation, once.
	response, body := apiSend(t, stack, http.MethodPost, "/users", token, `{"username":"blake.hart","name":"Blake Hart"}`)
	invited, _ := body["data"].(map[string]any)
	invitation, _ := body["invitation"].(map[string]any)
	if response.Code != http.StatusCreated || invited["username"] != "blake.hart" || invited["status"] != "pending" ||
		response.Header().Get("Location") != auth.AdminAPIPath+"/users/"+invited["id"].(string) ||
		invitation["token"] == "" || invitation["token"] == nil ||
		!strings.HasSuffix(invitation["url"].(string), invitationEnrollmentPath) || invitation["expires_at"] == nil {
		t.Fatalf("invite = %d %v %v", response.Code, response.Header(), body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users", token, `{"username":"dana.cole"}`); response.Code != http.StatusBadRequest || apiErrorField(body, "name") == nil {
		t.Fatalf("invite without a name = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users", token, `{"username":"blake.hart","name":"Blake Again"}`); response.Code != http.StatusBadRequest || apiErrorField(body, "username") == nil {
		t.Fatalf("invite a taken username = %d %v", response.Code, body)
	}

	// Disabling, twice: the second changes nothing.
	response, body = apiSend(t, stack, http.MethodPost, "/users/alex.rowe/disable", token, "")
	person, _ := body["data"].(map[string]any)
	if response.Code != http.StatusOK || person["status"] != "disabled" || body["changed"] != true || body["sessions_ended"] == nil {
		t.Fatalf("disable = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users/alex.rowe/disable", token, ""); response.Code != http.StatusOK || body["changed"] != false {
		t.Fatalf("disable again = %d %v", response.Code, body)
	}

	// Deleting takes a disabled person and their username.
	addBulkPeople(t, db, "active", "casey.lin")
	if response, body := apiSend(t, stack, http.MethodDelete, "/users/casey.lin?confirm=casey.lin", token, ""); response.Code != http.StatusConflict || apiErrorCode(body) != "unavailable" ||
		body["error"].(map[string]any)["message"] != "Only a disabled person who uses Gofer for mail can be deleted. Disable them first." {
		t.Fatalf("delete someone active = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users/casey.lin/disable", token, ""); response.Code != http.StatusOK {
		t.Fatalf("disable casey = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodDelete, "/users/casey.lin?confirm=Casey", token, ""); response.Code != http.StatusBadRequest || apiErrorCode(body) != "confirmation" {
		t.Fatalf("delete with the wrong confirmation = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodDelete, "/users/casey.lin?confirm=casey.lin", token, ""); response.Code != http.StatusAccepted || body["deletion"] != "started" {
		t.Fatalf("delete = %d %v", response.Code, body)
	}

	// A deletion that stopped part-way starts again where it was.
	addBulkPeople(t, db, "disabled", "drew.park")
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE users SET deletion_pending = 1 WHERE id = 'drew.park'`); err != nil {
		t.Fatal(err)
	}
	if response, body := apiSend(t, stack, http.MethodDelete, "/users/drew.park?confirm=drew.park", token, ""); response.Code != http.StatusAccepted || body["deletion"] != "resumed" {
		t.Fatalf("delete again = %d %v", response.Code, body)
	}

	if response, body := apiSend(t, stack, http.MethodPost, "/users/alex.rowe/enable", token, ""); response.Code != http.StatusOK || body["data"].(map[string]any)["status"] != "active" || body["changed"] != true {
		t.Fatalf("enable = %d %v", response.Code, body)
	}

	// Two-step sign-in, with a passkey that counts.
	if response, body := apiSend(t, stack, http.MethodPut, "/users/alex.rowe/two-step", token, `{"passkey_counts":true}`); response.Code != http.StatusBadRequest || apiErrorField(body, "required") == nil {
		t.Fatalf("two-step without required = %d %v", response.Code, body)
	}
	response, body = apiSend(t, stack, http.MethodPut, "/users/alex.rowe/two-step", token, `{"required":true,"passkey_counts":true}`)
	twoStep, _ := body["data"].(map[string]any)["two_step"].(map[string]any)
	if response.Code != http.StatusOK || body["changed"] != true || twoStep["required"] != true || twoStep["passkey_counts"] != true {
		t.Fatalf("require two-step = %d %v", response.Code, body)
	}

	if response, body := apiSend(t, stack, http.MethodPost, "/users/alex.rowe/sign-out", token, ""); response.Code != http.StatusOK || body["changed"] != false || body["sessions_ended"] != float64(0) {
		t.Fatalf("sign out someone with no sessions = %d %v", response.Code, body)
	}
	var alex string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT id FROM users WHERE username = 'alex.rowe'`).Scan(&alex); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: alex, Name: "Laptop", Scopes: []string{"mail.read"}}); err != nil {
		t.Fatal(err)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users/alex.rowe/sign-out", token, ""); response.Code != http.StatusOK || body["changed"] != true || body["sessions_ended"] != float64(0) {
		t.Fatalf("sign out someone with only an AI access token = %d %v", response.Code, body)
	}

	response, body = apiSend(t, stack, http.MethodPost, "/users/alex.rowe/require-password-change", token, "")
	password, _ := body["data"].(map[string]any)["password"].(map[string]any)
	if response.Code != http.StatusOK || body["changed"] != true || password["change_required"] != true {
		t.Fatalf("require a password change = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users/"+invited["id"].(string)+"/require-password-change", token, ""); response.Code != http.StatusConflict || apiErrorCode(body) != "unavailable" {
		t.Fatalf("require a password change of someone without one = %d %v", response.Code, body)
	}

	response, body = apiSend(t, stack, http.MethodPost, "/users/alex.rowe/reset-token", token, "")
	reset, _ := body["reset"].(map[string]any)
	if response.Code != http.StatusCreated || reset["token"] == "" || reset["token"] == nil || !strings.HasSuffix(reset["url"].(string), credentialRedemptionPath) {
		t.Fatalf("reset token = %d %v", response.Code, body)
	}

	// Each change is in Activity, as made with the token.
	for _, action := range []string{"user.invited", "user.disabled", "user.enabled", "user.mfa_required", "user.password_change_required", "user.deletion_started"} {
		if apiChangesRecorded(t, db, "hr-sync", action) == 0 {
			t.Errorf("no %s by the token in Activity", action)
		}
	}
}

func TestAdminAPIChangesKeepToTheRole(t *testing.T) {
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

	// A role over one group reaches its people only, and invites into it.
	crewAccount, crew := apiServiceAccount(t, manager, sessionCookie, "crew-sync", authz.RoleUserAdmin, "g-crew")
	if response, body := apiSend(t, stack, http.MethodPost, "/users/blake.hart/disable", crew, ""); response.Code != http.StatusNotFound || apiErrorCode(body) != "not_found" {
		t.Fatalf("disable someone outside the group = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users", crew, `{"username":"casey.lin","name":"Casey Lin"}`); response.Code != http.StatusBadRequest || apiErrorField(body, "group") == nil {
		t.Fatalf("invite outside the group = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/users", crew, `{"username":"casey.lin","name":"Casey Lin","group":"g-crew"}`); response.Code != http.StatusCreated {
		t.Fatalf("invite into the group = %d %v", response.Code, body)
	}
	if response, _ := apiSend(t, stack, http.MethodPost, "/users/alex.rowe/disable", crew, ""); response.Code != http.StatusOK {
		t.Fatalf("disable someone in the group = %d", response.Code)
	}

	// A service account isn't one of the people.
	if response, _ := apiSend(t, stack, http.MethodPost, "/users/"+crewAccount.ID+"/disable", crew, ""); response.Code != http.StatusNotFound {
		t.Fatalf("disable a service account = %d", response.Code)
	}

	// The help desk can't invite or delete, and the refusals are kept.
	_, helpDesk := apiServiceAccount(t, manager, sessionCookie, "desk", authz.RoleHelpDesk)
	if response, body := apiSend(t, stack, http.MethodPost, "/users", helpDesk, `{"username":"drew.park","name":"Drew Park"}`); response.Code != http.StatusForbidden || apiErrorCode(body) != "forbidden" {
		t.Fatalf("help desk invites = %d %v", response.Code, body)
	}
	if response, _ := apiSend(t, stack, http.MethodDelete, "/users/alex.rowe?confirm=alex.rowe", helpDesk, ""); response.Code != http.StatusForbidden {
		t.Fatalf("help desk deletes = %d", response.Code)
	}
	if apiChangesRecorded(t, db, "desk", "access.denied") != 2 {
		t.Fatalf("help desk refusals recorded = %d", apiChangesRecorded(t, db, "desk", "access.denied"))
	}

	// An administrator's sign-in is reset from the console only, even by
	// a role that sees administrators and resets people.
	session, _ := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	_, everyone := apiServiceAccount(t, manager, sessionCookie, "security-sync", authz.RoleSecurityAdmin)
	if response, body := apiSend(t, stack, http.MethodPost, "/users/"+session.UserID+"/reset-token", everyone, ""); response.Code != http.StatusConflict || apiErrorCode(body) != "unavailable" {
		t.Fatalf("reset an administrator = %d %v", response.Code, body)
	}
}

func TestAdminAPIRefusesBodiesItDoesntTake(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe")
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)
	for name, body := range map[string]string{
		"unknown field": `{"username":"blake.hart","role":"super_admin"}`,
		"not JSON":      `username=blake.hart`,
		"two values":    `{"username":"blake.hart"} {"username":"casey.lin"}`,
		"a list":        `["blake.hart"]`,
		"too big":       `{"username":"` + strings.Repeat("b", adminAPIMaxBody) + `"}`,
	} {
		if response, answer := apiSend(t, stack, http.MethodPost, "/users", token, body); response.Code != http.StatusBadRequest || apiErrorField(answer, "body") == nil {
			t.Errorf("%s = %d %v", name, response.Code, answer)
		}
	}
	request := httptest.NewRequest(http.MethodPost, auth.AdminAPIPath+"/users", strings.NewReader(`{"username":"blake.hart"}`))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "text/plain")
	response := httptest.NewRecorder()
	stack.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("JSON sent as text = %d", response.Code)
	}
	if response, answer := apiSend(t, stack, http.MethodPost, "/users/alex.rowe/disable", token, `{"now":true}`); response.Code != http.StatusBadRequest || apiErrorField(answer, "body") == nil {
		t.Fatalf("disable with a field it doesn't take = %d %v", response.Code, answer)
	}
	var invited int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM users WHERE username = 'blake.hart'`).Scan(&invited); err != nil || invited != 0 {
		t.Fatalf("refused invitations created %d people, %v", invited, err)
	}
}

// The request guard leaves the API's address to it, and that is this
// address.
func TestAdminAPIPrefixMatchesTheGuard(t *testing.T) {
	if httpguard.AdminAPIPrefix != auth.AdminAPIPath+"/" {
		t.Fatalf("guard prefix %q, API at %q", httpguard.AdminAPIPrefix, auth.AdminAPIPath)
	}
}
