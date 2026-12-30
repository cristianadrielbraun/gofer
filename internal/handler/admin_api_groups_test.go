package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func apiGroupVersion(t *testing.T, body map[string]any) string {
	t.Helper()
	group, _ := body["data"].(map[string]any)
	version, ok := group["version"].(float64)
	if !ok {
		t.Fatalf("no version in %v", body)
	}
	return strconv.Itoa(int(version))
}

func apiChangedUsernames(body map[string]any) []string {
	var names []string
	changed, _ := body["changed"].([]any)
	for _, person := range changed {
		names = append(names, person.(map[string]any)["username"].(string))
	}
	return names
}

func TestAdminAPIManagesGroups(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe", "blake.hart")
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
		VALUES ('u-casey', 'casey.lin', 'casey.lin', 'Casey Lin', 'active', 1, 'webmail', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)

	response, body := apiSend(t, stack, http.MethodPost, "/groups", token, `{"name":"Field team","description":"On site"}`)
	created, _ := body["data"].(map[string]any)
	id, _ := created["id"].(string)
	if response.Code != http.StatusCreated || created["name"] != "Field team" || created["members"] != float64(0) ||
		response.Header().Get("Location") != auth.AdminAPIPath+"/groups/"+id {
		t.Fatalf("create = %d %v %v", response.Code, response.Header(), body)
	}
	for name, sent := range map[string][2]string{
		"without a name":  {`{"description":"No name"}`, "name"},
		"a taken name":    {`{"name":"field team"}`, "name"},
		"a long name":     {`{"name":"` + strings.Repeat("x", 101) + `"}`, "name"},
		"with a version":  {`{"name":"Office","version":1}`, "version"},
		"a long overview": {`{"name":"Office","description":"` + strings.Repeat("x", 501) + `"}`, "description"},
	} {
		if response, body := apiSend(t, stack, http.MethodPost, "/groups", token, sent[0]); response.Code != http.StatusBadRequest || apiErrorField(body, sent[1]) == nil {
			t.Errorf("create %s = %d %v", name, response.Code, body)
		}
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/groups", token, `{"name":"Office"}`); response.Code != http.StatusCreated {
		t.Fatalf("create Office = %d %v", response.Code, body)
	}

	response, body = apiCall(t, stack, http.MethodGet, "/groups?limit=1", token)
	cursor, _ := body["next_cursor"].(string)
	if response.Code != http.StatusOK || body["matching"] != float64(2) || len(body["data"].([]any)) != 1 || cursor == "" {
		t.Fatalf("first page of groups = %d %v", response.Code, body)
	}
	if _, body := apiCall(t, stack, http.MethodGet, "/groups?limit=1&cursor="+cursor, token); len(body["data"].([]any)) != 1 || body["next_cursor"] != nil {
		t.Fatalf("second page of groups = %v", body)
	}

	// Renaming takes the version it was read at and keeps the rest.
	version := apiGroupVersion(t, map[string]any{"data": created})
	if response, body := apiSend(t, stack, http.MethodPatch, "/groups/"+id, token, `{"name":"Field crew"}`); response.Code != http.StatusBadRequest || apiErrorField(body, "version") == nil {
		t.Fatalf("rename without a version = %d %v", response.Code, body)
	}
	response, body = apiSend(t, stack, http.MethodPatch, "/groups/"+id, token, `{"name":"Field crew","version":`+version+`}`)
	if response.Code != http.StatusOK || body["data"].(map[string]any)["name"] != "Field crew" || body["data"].(map[string]any)["description"] != "On site" {
		t.Fatalf("rename = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPatch, "/groups/"+id, token, `{"name":"Old news","version":`+version+`}`); response.Code != http.StatusConflict || apiErrorCode(body) != "stale" {
		t.Fatalf("rename from an old version = %d %v", response.Code, body)
	}
	version = apiGroupVersion(t, body)

	// Members, added and taken out; someone already in isn't changed again.
	if response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, `{"user_ids":["alex.rowe","blake.hart","alex.rowe"]}`); response.Code != http.StatusOK ||
		!slices.Equal(apiChangedUsernames(body), []string{"alex.rowe", "blake.hart"}) || body["data"].(map[string]any)["members"] != float64(2) {
		t.Fatalf("add = %d %v", response.Code, body)
	}
	response, body = apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, `{"user_ids":["u-casey"]}`)
	if changed, _ := body["changed"].([]any); response.Code != http.StatusOK || len(changed) != 1 ||
		changed[0].(map[string]any)["id"] != "u-casey" || changed[0].(map[string]any)["username"] != "casey.lin" {
		t.Fatalf("add Casey = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members/remove", token, `{"user_ids":["u-casey"]}`); response.Code != http.StatusOK {
		t.Fatalf("remove Casey = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, `{"user_ids":["alex.rowe"]}`); response.Code != http.StatusOK || len(apiChangedUsernames(body)) != 0 {
		t.Fatalf("add again = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, `{"user_ids":["nobody.here"]}`); response.Code != http.StatusConflict || apiErrorCode(body) != "unavailable" {
		t.Fatalf("add nobody = %d %v", response.Code, body)
	}
	for name, sent := range map[string]string{"no one": `{"user_ids":[]}`, "blank": `{"user_ids":[" "]}`, "an odd accept": `{"user_ids":["alex.rowe"],"accept":["everything"]}`} {
		if response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, sent); response.Code != http.StatusBadRequest {
			t.Errorf("add %s = %d %v", name, response.Code, body)
		}
	}
	response, body = apiCall(t, stack, http.MethodGet, "/groups/"+id, token)
	var people []string
	for _, person := range body["data"].(map[string]any)["people"].([]any) {
		people = append(people, person.(map[string]any)["username"].(string))
	}
	if response.Code != http.StatusOK || !slices.Equal(people, []string{"alex.rowe", "blake.hart"}) {
		t.Fatalf("group = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members/remove", token, `{"user_ids":["blake.hart"]}`); response.Code != http.StatusOK || !slices.Equal(apiChangedUsernames(body), []string{"blake.hart"}) {
		t.Fatalf("remove = %d %v", response.Code, body)
	}

	if response, body := apiSend(t, stack, http.MethodDelete, "/groups/"+id+"?version=1", token, ""); response.Code != http.StatusConflict || apiErrorCode(body) != "stale" {
		t.Fatalf("delete from an old version = %d %v", response.Code, body)
	}
	if response, body := apiSend(t, stack, http.MethodDelete, "/groups/"+id, token, ""); response.Code != http.StatusBadRequest || apiErrorField(body, "version") == nil {
		t.Fatalf("delete without a version = %d %v", response.Code, body)
	}
	response, body = apiSend(t, stack, http.MethodDelete, "/groups/"+id+"?version="+version, token, "")
	deleted, _ := body["deleted"].(map[string]any)
	if response.Code != http.StatusOK || deleted["name"] != "Field crew" || deleted["members"] != float64(1) {
		t.Fatalf("delete = %d %v", response.Code, body)
	}
	if response, body := apiCall(t, stack, http.MethodGet, "/groups/"+id, token); response.Code != http.StatusNotFound || apiErrorCode(body) != "not_found" {
		t.Fatalf("deleted group = %d %v", response.Code, body)
	}

	for _, action := range []string{"group.created", "group.renamed", "group.members_added", "group.members_removed", "group.deleted"} {
		if apiChangesRecorded(t, db, "hr-sync", action) == 0 {
			t.Errorf("no %s by the token in Activity", action)
		}
	}

	// The help desk reads groups and changes none.
	_, desk := apiServiceAccount(t, manager, sessionCookie, "desk", authz.RoleHelpDesk)
	if response, _ := apiCall(t, stack, http.MethodGet, "/groups", desk); response.Code != http.StatusOK {
		t.Fatalf("help desk lists groups = %d", response.Code)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/groups", desk, `{"name":"Desk"}`); response.Code != http.StatusForbidden || apiErrorCode(body) != "forbidden" {
		t.Fatalf("help desk creates a group = %d %v", response.Code, body)
	}
}

// A change a group's policies carry to people waits until it's accepted,
// saying what it would take.
func TestAdminAPIGroupChangesWaitToBeAccepted(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe")
	if err := db.SaveWebPushSubscription(t.Context(), storage.WebPushSubscription{
		Endpoint: "https://push.example.test/alex", UserID: "alex.rowe", P256DH: "key", Auth: "secret", Revision: "0123456789abcdef0123456789abcdef",
	}); err != nil {
		t.Fatal(err)
	}
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)
	_, body := apiSend(t, stack, http.MethodPost, "/groups", token, `{"name":"Field team"}`)
	id := body["data"].(map[string]any)["id"].(string)

	// The group's policy turns off notifications.
	session, _ := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	service := admin.NewService(manager, nil)
	actor := admin.Actor{UserID: session.UserID, SessionID: session.ID}
	quiet, err := service.CreatePolicy(t.Context(), actor, "Quiet", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SetPolicyValues(t.Context(), actor, quiet.ID, quiet.Version, []policy.ValueChange{{Key: policy.WebPush.Key, JSON: json.RawMessage(`false`)}}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AssignPolicy(t.Context(), actor, quiet.ID, []policy.Target{{Kind: policy.TargetGroup, ID: id}}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil {
		t.Fatal(err)
	}

	response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, `{"user_ids":["alex.rowe"]}`)
	refusal, _ := body["error"].(map[string]any)
	details, _ := refusal["details"].(map[string]any)
	losses, _ := details["losses"].([]any)
	if response.Code != http.StatusConflict || refusal["code"] != "policy_impact" || len(losses) != 1 ||
		losses[0].(map[string]any)["what"] != "push_stop" || losses[0].(map[string]any)["people"] != float64(1) ||
		!strings.Contains(refusal["message"].(string), `"policy_impact" in accept`) {
		t.Fatalf("add without accepting = %d %v", response.Code, body)
	}
	var members int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM directory_group_members WHERE group_id = ?`, id).Scan(&members); err != nil || members != 0 {
		t.Fatalf("members before accepting = %d, %v", members, err)
	}
	if response, body := apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, `{"user_ids":["alex.rowe"],"accept":["policy_impact"]}`); response.Code != http.StatusOK || !slices.Equal(apiChangedUsernames(body), []string{"alex.rowe"}) {
		t.Fatalf("add accepting = %d %v", response.Code, body)
	}

	// More than one change takes can't accept it for them all.
	ids := []string{"alex.rowe"}
	for i := range admin.MaxBulkPeople {
		ids = append(ids, fmt.Sprintf("person-%03d", i))
	}
	addBulkPeople(t, db, "active", ids[1:]...)
	if err := db.SaveWebPushSubscription(t.Context(), storage.WebPushSubscription{
		Endpoint: "https://push.example.test/p0", UserID: "person-000", P256DH: "key", Auth: "secret", Revision: "0123456789abcdef0123456789abcdef",
	}); err != nil {
		t.Fatal(err)
	}
	list, _ := json.Marshal(map[string]any{"user_ids": ids, "accept": []string{"policy_impact"}})
	response, body = apiSend(t, stack, http.MethodPost, "/groups/"+id+"/members", token, string(list))
	if response.Code != http.StatusConflict || apiErrorCode(body) != "policy_impact" || !strings.Contains(body["error"].(map[string]any)["message"].(string), "200 at a time") {
		t.Fatalf("add many accepting = %d %v", response.Code, body)
	}
}

// A group new people are put in stays.
func TestAdminAPIKeepsTheGroupOfNewPeople(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)
	_, body := apiSend(t, stack, http.MethodPost, "/groups", token, `{"name":"Field team"}`)
	id := body["data"].(map[string]any)["id"].(string)
	if _, err := db.Write().Exec(`INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format, new_people, new_people_group_id)
		VALUES ('example.com', 'imap', 'imap.example.com', 993, 'tls', 'smtp.example.com', 465, 'tls', 'local', 1, ?)`, id); err != nil {
		t.Fatal(err)
	}
	response, body := apiSend(t, stack, http.MethodDelete, "/groups/"+id+"?version=1", token, "")
	if response.Code != http.StatusConflict || apiErrorCode(body) != "unavailable" || !strings.Contains(body["error"].(map[string]any)["message"].(string), "new people who join") {
		t.Fatalf("delete = %d %v", response.Code, body)
	}
}

// Each confirmation says what the change would do.
func TestAdminAPIConfirmationsSayWhatTheyWouldDo(t *testing.T) {
	for _, test := range []struct {
		err   error
		code  string
		field string
	}{
		{&auth.TwoFactorConfirmationError{Preview: auth.TwoFactorPreview{People: 3, WithoutApp: []auth.InstanceMFAPolicyPerson{{ID: "u-1", Username: "alex.rowe"}}, WithoutAppTotal: 2, SessionsToEnd: 4}}, "two_step", "without_app"},
		{&auth.SignInMethodsConfirmationError{Preview: auth.SignInMethodsPreview{People: 2, Blocked: []auth.InstanceMFAPolicyPerson{{ID: "u-1", Username: "alex.rowe"}}, BlockedTotal: 1, SessionsToEnd: 1}}, "sign_in_methods", "left_without_sign_in"},
	} {
		request := httptest.NewRequest(http.MethodPost, auth.AdminAPIPath+"/groups/g/members", nil)
		response := httptest.NewRecorder()
		if !writeAdminAPIConfirmation(response, request, fmt.Errorf("add: %w", test.err), false) {
			t.Fatalf("%s isn't a confirmation", test.code)
		}
		var body map[string]any
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		refusal, _ := body["error"].(map[string]any)
		details, _ := refusal["details"].(map[string]any)
		named, _ := details[test.field].([]any)
		if response.Code != http.StatusConflict || refusal["code"] != test.code || len(named) != 1 || named[0].(map[string]any)["username"] != "alex.rowe" || details["sessions_to_end"] == nil {
			t.Fatalf("%s = %d %v", test.code, response.Code, body)
		}
	}
	if writeAdminAPIConfirmation(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), errors.New("other"), false) {
		t.Fatal("another error counted as a confirmation")
	}
	fields := map[string]string{}
	accepted := adminAPIAcceptedFrom(httptest.NewRequest(http.MethodPost, "/", nil), []string{"two_step", "sign_in_methods", "policy_impact"}, true, fields)
	if len(fields) != 0 || !accepted.twoFactor.Confirmed || !accepted.twoFactor.SignOut || !accepted.signIn.Confirmed || !accepted.signIn.SignOut || !accepted.impact.Confirmed {
		t.Fatalf("accepted = %+v, %v", accepted, fields)
	}
	if none := adminAPIAcceptedFrom(httptest.NewRequest(http.MethodPost, "/", nil), nil, true, fields); none.twoFactor.Confirmed || none.signIn.Confirmed || none.impact.Confirmed {
		t.Fatalf("nothing accepted = %+v", none)
	}
}

// More than one change takes run as a background job.
func TestAdminAPIChangesManyGroupMembersInTheBackground(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	ids := make([]string, admin.MaxBulkPeople+5)
	for i := range ids {
		ids[i] = fmt.Sprintf("person-%03d", i)
	}
	addBulkPeople(t, db, "active", ids...)
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)
	_, body := apiSend(t, stack, http.MethodPost, "/groups", token, `{"name":"Everyone"}`)
	group := body["data"].(map[string]any)["id"].(string)

	list, _ := json.Marshal(map[string]any{"user_ids": ids})
	response, body := apiSend(t, stack, http.MethodPost, "/groups/"+group+"/members", token, string(list))
	job, _ := body["job"].(map[string]any)
	if response.Code != http.StatusAccepted || job["id"] == "" || job["id"] == nil || job["people"] != float64(len(ids)) {
		t.Fatalf("add many = %d %v", response.Code, body)
	}
	deadline := time.Now().Add(20 * time.Second)
	var members int
	for time.Now().Before(deadline) {
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM directory_group_members WHERE group_id = ?`, group).Scan(&members); err != nil {
			t.Fatal(err)
		}
		if members == len(ids) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if members != len(ids) {
		t.Fatalf("members after the job = %d, want %d", members, len(ids))
	}
	if apiChangesRecorded(t, db, "hr-sync", "group.members_added") != 2 {
		t.Fatalf("batches recorded = %d", apiChangesRecorded(t, db, "hr-sync", "group.members_added"))
	}
}
