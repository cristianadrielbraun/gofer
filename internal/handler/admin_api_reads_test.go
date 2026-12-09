package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// apiDescribed checks that got has exactly the fields the API description
// gives schema, and every one it requires.
func apiDescribed(t *testing.T, schema string, got map[string]any) {
	t.Helper()
	raw, err := os.ReadFile("../../docs/admin-api.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	described, ok := doc.Components.Schemas[schema]
	if !ok {
		t.Fatalf("no %s schema", schema)
	}
	var keys, all []string
	for key := range got {
		keys = append(keys, key)
		if _, ok := described.Properties[key]; !ok {
			t.Errorf("%s answered %q, which isn't described", schema, key)
		}
	}
	for key := range described.Properties {
		all = append(all, key)
	}
	for _, key := range described.Required {
		if _, ok := got[key]; !ok {
			t.Errorf("%s left out %q, which is required", schema, key)
		}
	}
	sort.Strings(keys)
	sort.Strings(all)
	if t.Failed() {
		t.Logf("%s: answered %v, described %v", schema, keys, all)
	}
}

// Scripts read policies, which they can't change.
func TestAdminAPIReadsPolicies(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
		VALUES ('u-casey', 'casey.lin', 'casey.lin', 'Casey Lin', 'active', 1, 'webmail', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	session, _ := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	service := admin.NewService(manager, nil)
	actor := admin.Actor{UserID: session.UserID, SessionID: session.ID}
	quiet, err := service.CreatePolicy(t.Context(), actor, "Quiet", "No notifications")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SetPolicyValues(t.Context(), actor, quiet.ID, quiet.Version, []policy.ValueChange{{Key: policy.WebPush.Key, JSON: json.RawMessage(`false`), Locked: true}}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AssignPolicy(t.Context(), actor, quiet.ID, []policy.Target{{Kind: policy.TargetUser, ID: "u-casey"}}, auth.TwoFactorChoice{}, auth.SignInMethodsChoice{}, auth.PolicyImpactChoice{}); err != nil {
		t.Fatal(err)
	}
	_, token := apiServiceAccount(t, manager, sessionCookie, "reader", authz.RoleAuditor)

	response, body := apiCall(t, stack, http.MethodGet, "/policies", token)
	list, _ := body["data"].([]any)
	if response.Code != http.StatusOK || len(list) != 2 || body["matching"] != float64(2) {
		t.Fatalf("policies = %d %v", response.Code, body)
	}
	first, last := list[0].(map[string]any), list[1].(map[string]any)
	if first["name"] != "Quiet" || first["people"] != float64(1) || first["default"] != false ||
		!slices.Equal(first["settings"].([]any), []any{policy.WebPush.Key}) || last["default"] != true {
		t.Fatalf("policies = %v", list)
	}
	apiDescribed(t, "Policy", first)
	if response, body := apiCall(t, stack, http.MethodGet, "/policies?limit=1", token); response.Code != http.StatusOK || len(body["data"].([]any)) != 1 || body["next_cursor"] == nil {
		t.Fatalf("first page = %d %v", response.Code, body)
	} else if response, body := apiCall(t, stack, http.MethodGet, "/policies?limit=1&cursor="+body["next_cursor"].(string), token); response.Code != http.StatusOK ||
		body["data"].([]any)[0].(map[string]any)["default"] != true || body["next_cursor"] != nil {
		t.Fatalf("second page = %d %v", response.Code, body)
	}

	response, body = apiCall(t, stack, http.MethodGet, "/policies/"+quiet.ID, token)
	detail, _ := body["data"].(map[string]any)
	values, _ := detail["values"].([]any)
	assignments, _ := detail["assignments"].([]any)
	if response.Code != http.StatusOK || detail["description"] != "No notifications" || len(values) != 1 || len(assignments) != 1 {
		t.Fatalf("policy = %d %v", response.Code, body)
	}
	value, assignment := values[0].(map[string]any), assignments[0].(map[string]any)
	if value["key"] != policy.WebPush.Key || value["value"] != false || value["locked"] != true ||
		assignment["kind"] != "user" || assignment["id"] != "u-casey" || assignment["name"] == "" {
		t.Fatalf("policy = %v", detail)
	}
	apiDescribed(t, "PolicyDetail", detail)
	apiDescribed(t, "PolicyValue", value)
	apiDescribed(t, "PolicyAssignment", assignment)
	if response, body := apiCall(t, stack, http.MethodGet, "/policies/no-such-policy", token); response.Code != http.StatusNotFound || apiErrorCode(body) != "not_found" {
		t.Fatalf("unknown policy = %d %v", response.Code, body)
	}

	// An operator looks after the server, not policies.
	_, operator := apiServiceAccount(t, manager, sessionCookie, "monitor", authz.RoleOperator)
	if response, body := apiCall(t, stack, http.MethodGet, "/policies", operator); response.Code != http.StatusForbidden {
		t.Fatalf("operator's policies = %d %v", response.Code, body)
	}
}

// Scripts read Activity, filtered as they ask, a page at a time.
func TestAdminAPIReadsActivity(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe", "blake.hart")
	_, changer := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)
	for _, path := range []string{"/users/alex.rowe/disable", "/users/blake.hart/disable", "/users/alex.rowe/enable"} {
		if response, body := apiSend(t, stack, http.MethodPost, path, changer, ""); response.Code != http.StatusOK {
			t.Fatalf("%s = %d %v", path, response.Code, body)
		}
	}
	reader, token := apiServiceAccount(t, manager, sessionCookie, "reader", authz.RoleAuditor)

	response, body := apiCall(t, stack, http.MethodGet, "/activity?action=user.disabled", token)
	events, _ := body["data"].([]any)
	if response.Code != http.StatusOK || len(events) != 2 {
		t.Fatalf("disabled = %d %v", response.Code, body)
	}
	newest := events[0].(map[string]any)
	actor, _ := newest["actor"].(map[string]any)
	target, _ := newest["target"].(map[string]any)
	if newest["action"] != "user.disabled" || newest["outcome"] != "success" || actor["kind"] != "token" || actor["label"] != "hr-sync" ||
		actor["token_id"] == nil || target["kind"] != "user" || target["id"] != "blake.hart" || newest["user_agent"] != "hr-sync/2.1" {
		t.Fatalf("newest = %v", newest)
	}
	apiDescribed(t, "Event", newest)

	// The kind, the target and a time each narrow it; a page goes on from
	// where the last one ended.
	if _, body := apiCall(t, stack, http.MethodGet, "/activity?kind=user&target=alex.rowe", token); len(body["data"].([]any)) != 2 {
		t.Fatalf("Alex's = %v", body)
	}
	_, body = apiCall(t, stack, http.MethodGet, "/activity?kind=user&limit=2", token)
	if len(body["data"].([]any)) != 2 || body["next_cursor"] == nil {
		t.Fatalf("first page = %v", body)
	}
	_, rest := apiCall(t, stack, http.MethodGet, "/activity?kind=user&limit=2&cursor="+url.QueryEscape(body["next_cursor"].(string)), token)
	if len(rest["data"].([]any)) == 0 || rest["data"].([]any)[0].(map[string]any)["id"] == body["data"].([]any)[1].(map[string]any)["id"] {
		t.Fatalf("second page = %v", rest)
	}
	future := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if _, body := apiCall(t, stack, http.MethodGet, "/activity?since="+future, token); len(body["data"].([]any)) != 0 {
		t.Fatalf("since an hour from now = %v", body)
	}
	if _, body := apiCall(t, stack, http.MethodGet, "/activity?until="+future+"&actor="+reader.ID, token); len(body["data"].([]any)) != 0 {
		t.Fatalf("the reader's own = %v", body)
	}

	// A refused attempt is there too, and outcome finds it.
	_, helpDesk := apiServiceAccount(t, manager, sessionCookie, "desk", authz.RoleHelpDesk)
	apiSend(t, stack, http.MethodPost, "/groups", helpDesk, `{"name":"Nope"}`)
	for _, query := range []string{"outcome=denied", "kind=access"} {
		_, body := apiCall(t, stack, http.MethodGet, "/activity?"+query, token)
		events, _ := body["data"].([]any)
		if len(events) != 1 || events[0].(map[string]any)["actor"].(map[string]any)["label"] != "desk" {
			t.Fatalf("%s = %v", query, body)
		}
		// What it changed is an empty list, never null.
		if changes, ok := events[0].(map[string]any)["changes"].(map[string]any); !ok || len(changes) != 0 {
			t.Fatalf("%s changes = %v", query, events[0])
		}
	}

	for query, field := range map[string]string{
		"kind=people":                    "kind",
		"kind=user&action=user.disabled": "kind",
		"action=user.":                   "action",
		"action=user":                    "action",
		"outcome=maybe":                  "outcome",
		"since=yesterday":                "since",
		"until=2026-01-01":               "until",
		"cursor=nope":                    "cursor",
		"cursor=" + adminAPICursor(2):    "cursor",
		"limit=0":                        "limit",
		fmt.Sprintf("limit=%d", 1+adminAPIMaxLimit): "limit",
	} {
		if response, body := apiCall(t, stack, http.MethodGet, "/activity?"+query, token); response.Code != http.StatusBadRequest || apiErrorField(body, field) == nil {
			t.Errorf("%s = %d %v", query, response.Code, body)
		}
	}
}

// The event cursor is the log's own position, and nothing else passes.
func TestAdminAPIEventCursor(t *testing.T) {
	if before, ok := adminAPIEventCursorBefore(adminAPIEventCursor(42)); !ok || before != 42 {
		t.Fatalf("42 = %d %v", before, ok)
	}
	for _, cursor := range []string{adminAPIEventCursor(0), adminAPICursor(42), "YjotMQ", "YjowNDI", "!"} {
		if _, ok := adminAPIEventCursorBefore(cursor); ok {
			t.Errorf("%q was taken", cursor)
		}
	}
}

// Scripts read System health and the Jobs page, and follow the jobs they
// start.
func TestAdminAPIReadsHealthAndJobs(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	ids := make([]string, admin.MaxBulkPeople+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("person-%03d", i)
	}
	addBulkPeople(t, db, "active", ids...)
	_, operator := apiServiceAccount(t, manager, sessionCookie, "monitor", authz.RoleOperator)

	response, body := apiCall(t, stack, http.MethodGet, "/health", operator)
	health, _ := body["data"].(map[string]any)
	if response.Code != http.StatusOK || health["people"].(map[string]any)["total"] != float64(len(ids)) {
		t.Fatalf("health = %d %v", response.Code, body)
	}
	apiDescribed(t, "Health", health)
	if storage, _ := health["storage"].(map[string]any); storage["schema_version"] == nil || storage["system_database_bytes"] == nil {
		t.Fatalf("storage = %v", health["storage"])
	}

	_, hr := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)
	for _, path := range []string{"/health", "/jobs"} {
		if response, body := apiCall(t, stack, http.MethodGet, path, hr); response.Code != http.StatusForbidden {
			t.Fatalf("user admin's %s = %d %v", path, response.Code, body)
		}
	}

	_, body = apiSend(t, stack, http.MethodPost, "/groups", hr, `{"name":"Everyone"}`)
	group := body["data"].(map[string]any)["id"].(string)
	list, _ := json.Marshal(map[string]any{"user_ids": ids})
	_, body = apiSend(t, stack, http.MethodPost, "/groups/"+group+"/members", hr, string(list))
	id, _ := body["job"].(map[string]any)["id"].(string)
	if id == "" {
		t.Fatalf("no job: %v", body)
	}

	// Whoever started it follows it to the end, and sees what it did.
	var job map[string]any
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		response, body = apiCall(t, stack, http.MethodGet, "/jobs/"+id, hr)
		if response.Code != http.StatusOK {
			t.Fatalf("job = %d %v", response.Code, body)
		}
		job, _ = body["data"].(map[string]any)
		if job["state"] != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	result, _ := body["result"].(map[string]any)
	if job["state"] != "done" || job["done"] != float64(len(ids)) || job["started_by"] != "hr-sync" || job["finished_at"] == nil ||
		result["changed"] != float64(len(ids)) || len(result["left_out"].([]any)) != 0 {
		t.Fatalf("finished job = %v", body)
	}
	apiDescribed(t, "Job", job)
	apiDescribed(t, "JobResult", result)

	// Someone else's job is the Jobs page's.
	_, desk := apiServiceAccount(t, manager, sessionCookie, "desk", authz.RoleHelpDesk)
	if response, body := apiCall(t, stack, http.MethodGet, "/jobs/"+id, desk); response.Code != http.StatusForbidden {
		t.Fatalf("someone else's job = %d %v", response.Code, body)
	}
	response, body = apiCall(t, stack, http.MethodGet, "/jobs/"+id, operator)
	if response.Code != http.StatusOK || body["data"].(map[string]any)["id"] != id || body["result"] != nil {
		t.Fatalf("operator's view = %d %v", response.Code, body)
	}
	response, body = apiCall(t, stack, http.MethodGet, "/jobs", operator)
	if response.Code != http.StatusOK || len(body["data"].([]any)) == 0 || !slices.ContainsFunc(body["data"].([]any), func(job any) bool { return job.(map[string]any)["id"] == id }) {
		t.Fatalf("jobs = %d %v", response.Code, body)
	}

	// The list comes a page at a time, newest first.
	_, body = apiSend(t, stack, http.MethodPost, "/groups/"+group+"/members/remove", hr, string(list))
	second, _ := body["job"].(map[string]any)["id"].(string)
	_, first := apiCall(t, stack, http.MethodGet, "/jobs?limit=1", operator)
	if len(first["data"].([]any)) != 1 || first["data"].([]any)[0].(map[string]any)["id"] != second || first["next_cursor"] == nil || first["matching"].(float64) < 2 {
		t.Fatalf("first page = %v", first)
	}
	_, rest := apiCall(t, stack, http.MethodGet, "/jobs?limit=200&cursor="+first["next_cursor"].(string), operator)
	if !slices.ContainsFunc(rest["data"].([]any), func(job any) bool { return job.(map[string]any)["id"] == id }) || rest["next_cursor"] != nil {
		t.Fatalf("second page = %v", rest)
	}
	if _, whole := apiCall(t, stack, http.MethodGet, fmt.Sprintf("/jobs?limit=%d", int(first["matching"].(float64))), operator); whole["next_cursor"] != nil {
		t.Fatalf("every job in one page = %v", whole)
	}
	if response, body := apiCall(t, stack, http.MethodGet, "/jobs?limit=0", operator); response.Code != http.StatusBadRequest || apiErrorField(body, "limit") == nil {
		t.Fatalf("limit 0 = %d %v", response.Code, body)
	}
	if response, body := apiCall(t, stack, http.MethodGet, "/jobs/no-such-job", operator); response.Code != http.StatusNotFound {
		t.Fatalf("unknown job = %d %v", response.Code, body)
	}
}
