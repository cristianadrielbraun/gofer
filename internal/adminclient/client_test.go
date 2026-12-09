package adminclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "gofer_at_0123456789abcdef0123456789abcdef0123456789abcdef0123456789ab"

// fakeAPI answers like the admin API, from handlers by "METHOD path",
// and keeps what each request sent.
type fakeAPI struct {
	t        *testing.T
	mu       sync.Mutex
	answers  map[string]func(w http.ResponseWriter, r *http.Request, body map[string]any)
	requests []string
	bodies   []map[string]any
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	fake := &fakeAPI{t: t, answers: map[string]func(http.ResponseWriter, *http.Request, map[string]any){}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("%s %s sent Authorization %q", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		var body map[string]any
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("%s %s sent a body as %q", r.Method, r.URL, r.Header.Get("Content-Type"))
			}
			_ = json.Unmarshal(raw, &body)
		}
		key := r.Method + " " + strings.TrimPrefix(r.URL.Path, apiPath)
		fake.mu.Lock()
		fake.requests = append(fake.requests, r.Method+" "+strings.TrimPrefix(r.URL.RequestURI(), apiPath))
		fake.bodies = append(fake.bodies, body)
		answer := fake.answers[key]
		fake.mu.Unlock()
		if answer == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": "not_found", "message": "There's nothing here.", "request_id": "req-404"}})
			return
		}
		answer(w, r, body)
	}))
	t.Cleanup(server.Close)
	return fake, server
}

func (f *fakeAPI) on(key string, answer func(w http.ResponseWriter, r *http.Request, body map[string]any)) {
	f.answers[key] = answer
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func answering(status int, value any) func(http.ResponseWriter, *http.Request, map[string]any) {
	return func(w http.ResponseWriter, _ *http.Request, _ map[string]any) { writeJSON(w, status, value) }
}

// runAgainst runs a command against server, returning its exit code and
// what it wrote.
func runAgainst(t *testing.T, server *httptest.Server, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env := map[string]string{"GOFER_ADMIN_URL": server.URL, "GOFER_ADMIN_TOKEN": testToken}
	code := Run(t.Context(), args, func(name string) string { return env[name] }, server.Client(), strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func alex(status string) map[string]any {
	return map[string]any{"id": "u-alex", "username": "alex.rowe", "status": status, "kind": "user", "created_at": "2026-01-05T09:00:00Z", "last_sign_in_at": nil}
}

// The server and token come from settings, never the command line, and a
// token sent unencrypted across the network is warned about.
func TestConnectReadsTheServerAndToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(testToken+"\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		env     map[string]string
		problem string
		warns   bool
	}{
		"no server":        {map[string]string{"GOFER_ADMIN_TOKEN": testToken}, "set GOFER_ADMIN_URL", false},
		"not an address":   {map[string]string{"GOFER_ADMIN_URL": "mail.example.com", "GOFER_ADMIN_TOKEN": testToken}, "isn't a server's address", false},
		"another scheme":   {map[string]string{"GOFER_ADMIN_URL": "ftp://mail.example.com", "GOFER_ADMIN_TOKEN": testToken}, "isn't a server's address", false},
		"a query":          {map[string]string{"GOFER_ADMIN_URL": "https://mail.example.com/?x=1", "GOFER_ADMIN_TOKEN": testToken}, "isn't a server's address", false},
		"no token":         {map[string]string{"GOFER_ADMIN_URL": "https://mail.example.com"}, "set GOFER_ADMIN_TOKEN", false},
		"two tokens":       {map[string]string{"GOFER_ADMIN_URL": "https://mail.example.com", "GOFER_ADMIN_TOKEN": testToken, "GOFER_ADMIN_TOKEN_FILE": file}, "not both", false},
		"a missing file":   {map[string]string{"GOFER_ADMIN_URL": "https://mail.example.com", "GOFER_ADMIN_TOKEN_FILE": file + ".gone"}, "read GOFER_ADMIN_TOKEN_FILE", false},
		"a token file":     {map[string]string{"GOFER_ADMIN_URL": "https://mail.example.com/", "GOFER_ADMIN_TOKEN_FILE": file}, "", false},
		"http elsewhere":   {map[string]string{"GOFER_ADMIN_URL": "http://192.0.2.10:8090", "GOFER_ADMIN_TOKEN": testToken}, "", true},
		"http here":        {map[string]string{"GOFER_ADMIN_URL": "http://localhost:8090", "GOFER_ADMIN_TOKEN": testToken}, "", false},
		"http on loopback": {map[string]string{"GOFER_ADMIN_URL": "http://127.0.0.1:8090", "GOFER_ADMIN_TOKEN": testToken}, "", false},
	} {
		var warnings bytes.Buffer
		api, err := connect(func(key string) string { return test.env[key] }, nil, &warnings)
		switch {
		case test.problem != "" && (err == nil || !strings.Contains(err.Error(), test.problem)):
			t.Errorf("%s: err = %v, want %q", name, err, test.problem)
		case test.problem == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case test.problem == "" && api.token != testToken:
			t.Errorf("%s: token = %q", name, api.token)
		case (warnings.Len() > 0) != test.warns:
			t.Errorf("%s: warnings %q", name, warnings.String())
		}
	}
	api, _ := connect(func(key string) string {
		return map[string]string{"GOFER_ADMIN_URL": "https://mail.example.com/", "GOFER_ADMIN_TOKEN": testToken}[key]
	}, nil, io.Discard)
	if api.base != "https://mail.example.com"+apiPath || api.client == nil || api.client.Timeout == 0 {
		t.Fatalf("api = %+v", api)
	}
}

// Commands read their options wherever they are, and refuse what they
// don't take.
func TestParseCommands(t *testing.T) {
	c, err := parse([]string{"groups", "--json", "members", "add", "g-1", "u-1", "--accept=two_step, policy_impact", "u-2", "--sign-out"})
	if err != nil || !c.is("groups", "members", "add") || c.target != "g-1" || !slices.Equal(c.ids, []string{"u-1", "u-2"}) ||
		!slices.Equal(c.accept, []string{"two_step", "policy_impact"}) || !c.signOut || !c.json {
		t.Fatalf("members add = %+v, %v", c, err)
	}
	c, err = parse([]string{"users", "list", "--status", "active", "--search=alex"})
	if err != nil || c.options["status"] != "active" || c.options["search"] != "alex" {
		t.Fatalf("users list = %+v, %v", c, err)
	}
	for _, args := range [][]string{
		{"users"},
		{"users", "delete", "alex"},
		{"users", "show"},
		{"users", "show", "alex", "blake"},
		{"users", "show", "alex", "--search", "x"},
		{"users", "list", "--status"},
		{"users", "list", "--status", "a", "--status", "b"},
		{"users", "list", "--json=yes"},
		{"users", "invite", "--username", "alex.rowe"},
		{"users", "invite", "--name", "Alex Rowe"},
		{"groups", "members", "add", "g-1"},
		{"groups", "members", "add"},
		{"groups", "list", "--sign-out"},
	} {
		if _, err := parse(args); err == nil {
			t.Errorf("%v parsed", args)
		}
	}
	if c, err := parse([]string{"groups", "members", "remove", "g-1", "--file", "-"}); err != nil || c.file != "-" {
		t.Fatalf("--file = %+v, %v", c, err)
	}
}

// Help is the usage, and a command that doesn't parse says why.
func TestRunHelpAndUsage(t *testing.T) {
	_, server := newFakeAPI(t)
	if code, out, _ := runAgainst(t, server, "", "users", "--help"); code != 0 || !strings.Contains(out, "GOFER_ADMIN_TOKEN_FILE") {
		t.Fatalf("help = %d %q", code, out)
	}
	if code, _, errs := runAgainst(t, server, "", "users", "frobnicate"); code != exitUsage || !strings.Contains(errs, `unknown command "users frobnicate"`) {
		t.Fatalf("unknown = %d %q", code, errs)
	}
	if !IsCommand([]string{"users", "list"}) || !IsCommand([]string{"groups"}) || IsCommand([]string{"audit", "verify"}) || IsCommand(nil) {
		t.Fatal("IsCommand")
	}
}

// A list reads every page, with the filters asked for.
func TestUsersListReadsEveryPage(t *testing.T) {
	fake, server := newFakeAPI(t)
	fake.on("GET /users", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if r.URL.Query().Get("status") != "active" || r.URL.Query().Get("limit") != "200" {
			t.Errorf("query = %v", r.URL.Query())
		}
		if r.URL.Query().Get("cursor") == "" {
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{alex("active")}, "matching": 2, "next_cursor": "page-2"})
			return
		}
		blake := map[string]any{"id": "u-blake", "username": "blake\x1b[2Jhart", "status": "active", "last_sign_in_at": "2026-03-01T10:00:00Z"}
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{blake}, "matching": 2})
	})
	code, out, errs := runAgainst(t, server, "", "users", "list", "--status", "active")
	if code != 0 || !strings.Contains(out, "alex.rowe") || !strings.Contains(out, "never") || !strings.Contains(out, "blake?[2Jhart") || strings.Contains(out, "\x1b") {
		t.Fatalf("list = %d %q %q", code, out, errs)
	}
	if len(fake.requests) != 2 || !strings.Contains(fake.requests[1], "cursor=page-2") {
		t.Fatalf("requests = %v", fake.requests)
	}
	code, out, _ = runAgainst(t, server, "", "users", "list", "--status", "active", "--json")
	var people []map[string]any
	if err := json.Unmarshal([]byte(out), &people); code != 0 || err != nil || len(people) != 2 || people[1]["id"] != "u-blake" {
		t.Fatalf("list --json = %d %q %v", code, out, err)
	}
}

// A person is named by ID or by username.
func TestUsersShowFindsUsernames(t *testing.T) {
	fake, server := newFakeAPI(t)
	fake.on("GET /users/u-alex", answering(http.StatusOK, map[string]any{"data": json.RawMessage(
		`{"id":"u-alex","username":"alex.rowe","password":{"set":true},"groups":["Field team"],"last_sign_in_at":null}`,
	)}))
	fake.on("GET /users", answering(http.StatusOK, map[string]any{"data": []any{
		map[string]any{"id": "u-alexa", "username": "alex.rowes"}, alex("active"),
	}, "matching": 2}))
	code, out, errs := runAgainst(t, server, "", "users", "show", "ALEX.ROWE")
	if code != 0 || out != "id: u-alex\nusername: alex.rowe\npassword.set: true\ngroups: Field team\nlast_sign_in_at: -\n" {
		t.Fatalf("show = %d %q %q", code, out, errs)
	}
	if code, _, errs := runAgainst(t, server, "", "users", "show", "casey.lin"); code != exitFailed || !strings.Contains(errs, "There's nothing here.") || !strings.Contains(errs, "req-404") {
		t.Fatalf("unknown = %d %q", code, errs)
	}
}

// Disabling says what it did, including when nothing changed.
func TestUsersDisableSaysWhatItDid(t *testing.T) {
	fake, server := newFakeAPI(t)
	fake.on("GET /users/u-alex", answering(http.StatusOK, map[string]any{"data": alex("active")}))
	fake.on("POST /users/u-alex/disable", answering(http.StatusOK, map[string]any{"data": alex("disabled"), "changed": true, "sessions_ended": 2}))
	fake.on("POST /users/u-alex/enable", answering(http.StatusOK, map[string]any{"data": alex("active"), "changed": false}))
	if code, out, _ := runAgainst(t, server, "", "users", "disable", "u-alex"); code != 0 || out != "alex.rowe is disabled, and 2 sessions ended.\n" {
		t.Fatalf("disable = %d %q", code, out)
	}
	if code, out, _ := runAgainst(t, server, "", "users", "enable", "u-alex"); code != 0 || out != "alex.rowe already was enabled.\n" {
		t.Fatalf("enable = %d %q", code, out)
	}
}

// An invitation prints its link; a refusal names the fields at fault.
func TestUsersInvite(t *testing.T) {
	fake, server := newFakeAPI(t)
	fake.on("POST /users", func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		if body["username"] == "taken" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{
				"code": "invalid", "message": "Some fields need another look.", "fields": map[string]any{"username": "That username is taken."}, "request_id": "req-1",
			}})
			return
		}
		if body["name"] != "Alex Rowe" || body["group"] != "g-1" {
			t.Errorf("invite body = %v", body)
		}
		writeJSON(w, http.StatusCreated, map[string]any{"data": alex("pending"), "invitation": map[string]any{
			"url": "https://mail.example.com/invite/abc", "token": "abc", "expires_at": "2026-12-16T09:00:00Z",
		}})
	})
	code, out, _ := runAgainst(t, server, "", "users", "invite", "--username", "alex.rowe", "--name", "Alex Rowe", "--group", "g-1")
	if code != 0 || !strings.Contains(out, "Invited alex.rowe.") || !strings.HasSuffix(out, "\n  Address: https://mail.example.com/invite/abc\n  Code:    abc\n") {
		t.Fatalf("invite = %d %q", code, out)
	}
	code, _, errs := runAgainst(t, server, "", "users", "invite", "--username", "taken", "--name", "Someone")
	if code != exitFailed || !strings.Contains(errs, "username: That username is taken.") || !strings.Contains(errs, "(request req-1)") {
		t.Fatalf("taken = %d %q", code, errs)
	}
}

// An answer that isn't the API's, such as a proxy's error page, still
// says what came back and which request it was.
func TestRefusalWithoutABody(t *testing.T) {
	fake, server := newFakeAPI(t)
	fake.on("GET /groups", func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.Header().Set("X-Request-ID", "req-proxy")
		http.Error(w, "Bad gateway", http.StatusBadGateway)
	})
	if code, _, errs := runAgainst(t, server, "", "groups", "list"); code != exitFailed || !strings.Contains(errs, "the server answered 502") || !strings.Contains(errs, "(request req-proxy)") {
		t.Fatalf("502 = %d %q", code, errs)
	}
}

// A change that would take something from people changes nothing until
// it's run again accepting it.
func TestGroupMembersWaitToBeAccepted(t *testing.T) {
	fake, server := newFakeAPI(t)
	fake.on("GET /users", answering(http.StatusOK, map[string]any{"data": []any{alex("active")}, "matching": 1}))
	fake.on("POST /groups/g-1/members", func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		accepted, _ := body["accept"].([]any)
		if !slices.Contains(accepted, any("policy_impact")) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{
				"code": "policy_impact", "message": "This takes settings from people.", "request_id": "req-2",
				"details": map[string]any{"losses": []any{map[string]any{
					"setting": "web_push", "what": "push_stop", "count": 1, "people": 1, "examples": []any{map[string]any{"username": "alex.rowe"}},
				}}},
			}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": "g-1", "name": "Field team"},
			"changed": []any{map[string]any{"id": "u-alex", "username": "alex.rowe"}}})
	})
	code, out, errs := runAgainst(t, server, "", "groups", "members", "add", "g-1", "u-alex", "--accept", "two_step")
	if code != exitConfirm || out != "" || !strings.Contains(errs, "This takes settings from people.") ||
		!strings.Contains(errs, "web_push (push_stop): 1 person, such as alex.rowe") || !strings.Contains(errs, "--accept two_step,policy_impact") {
		t.Fatalf("unaccepted = %d %q %q", code, out, errs)
	}
	code, out, _ = runAgainst(t, server, "", "groups", "members", "add", "g-1", "u-alex", "--accept", "two_step,policy_impact", "--sign-out")
	if code != 0 || out != "Added 1 person, in Field team: alex.rowe\n" {
		t.Fatalf("accepted = %d %q", code, out)
	}
	if last := fake.bodies[len(fake.bodies)-1]; last["sign_out"] != true || !slices.Equal(last["user_ids"].([]any), []any{"u-alex"}) {
		t.Fatalf("sent = %v", last)
	}
}

// Members are named by ID or username, read from one list; a name that
// matches nobody stops the change before it's sent.
func TestGroupMembersByUsername(t *testing.T) {
	fake, server := newFakeAPI(t)
	fake.on("GET /users", func(w http.ResponseWriter, r *http.Request, _ map[string]any) {
		if r.URL.Query().Get("cursor") == "" {
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{alex("active")}, "matching": 2, "next_cursor": "2"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{map[string]any{"id": "u-blake", "username": "Blake.Hart"}}, "matching": 2})
	})
	fake.on("POST /groups/g-1/members", func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		if !slices.Equal(body["user_ids"].([]any), []any{"u-alex", "u-blake"}) && !slices.Equal(body["user_ids"].([]any), []any{"u-blake"}) {
			t.Errorf("sent %v", body["user_ids"])
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": "g-1", "name": "Field team"}, "changed": []any{}})
	})
	if code, out, errs := runAgainst(t, server, "", "groups", "members", "add", "g-1", "Alex.Rowe", "blake.hart"); code != 0 || !strings.Contains(out, "Nobody changed") {
		t.Fatalf("by username = %d %q %q", code, out, errs)
	}
	if code, _, errs := runAgainst(t, server, "", "groups", "members", "add", "g-1", "u-blake"); code != 0 {
		t.Fatalf("by ID = %d %q", code, errs)
	}
	var many []string
	for i := range 12 {
		many = append(many, fmt.Sprintf("ghost-%d", i))
	}
	posts := len(fake.requests)
	code, _, errs := runAgainst(t, server, "", append([]string{"groups", "members", "add", "g-1", "alex.rowe"}, many...)...)
	if code != exitFailed || !strings.Contains(errs, "ghost-0, ghost-1") || !strings.Contains(errs, "and 2 more; nothing changed") || strings.Contains(errs, "ghost-10") || strings.Contains(errs, "alex.rowe") {
		t.Fatalf("unknown = %d %q", code, errs)
	}
	for _, request := range fake.requests[posts:] {
		if strings.HasPrefix(request, "POST") {
			t.Fatalf("sent %s for unknown people", request)
		}
	}
}

// Each confirmation says who it reaches.
func TestWriteConfirmation(t *testing.T) {
	var out bytes.Buffer
	writeConfirmation(&out, "two_step", json.RawMessage(`{"people":3,"without_app":[{"username":"alex.rowe"}],"without_app_total":2,"sessions_to_end":4}`))
	writeConfirmation(&out, "sign_in_methods", json.RawMessage(`{"people":1,"left_without_sign_in":[{"username":"blake.hart"}],"left_without_sign_in_total":1,"sessions_to_end":0}`))
	want := "  3 people would need two-step sign-in.\n  Without an authenticator app yet: alex.rowe and 1 more\n  With --sign-out, 4 sessions would end.\n" +
		"  1 person would lose a way to sign in.\n  Left without any way to sign in: blake.hart\n"
	if out.String() != want {
		t.Fatalf("confirmation = %q", out.String())
	}
}

// More than 200 people change in a job the command follows to its end.
func TestGroupMembersFollowTheJob(t *testing.T) {
	pollEvery = time.Millisecond
	t.Cleanup(func() { pollEvery = time.Second })
	fake, server := newFakeAPI(t)
	var ids []string
	for i := range 205 {
		ids = append(ids, fmt.Sprintf("person-%03d", i))
	}
	people := []any{}
	for _, id := range ids {
		people = append(people, map[string]any{"id": id, "username": id})
	}
	fake.on("GET /users", answering(http.StatusOK, map[string]any{"data": people, "matching": len(people)}))
	polls := 0
	fake.on("POST /groups/g-1/members/remove", func(w http.ResponseWriter, _ *http.Request, body map[string]any) {
		if len(body["user_ids"].([]any)) != len(ids) {
			t.Errorf("sent %d ids", len(body["user_ids"].([]any)))
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"job": map[string]any{"id": "7", "people": len(ids)}})
	})
	fake.on("GET /jobs/7", func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		polls++
		if polls < 3 {
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": "7", "state": "running", "done": 100 * (polls - 1), "total": 205}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": "7", "state": "done", "done": 205, "total": 205},
			"result": map[string]any{"changed": 204, "left_out": []any{map[string]any{"id": "person-004", "username": "person-004", "reason": "unchanged"}}}})
	})
	code, out, errs := runAgainst(t, server, strings.Join(ids, "\n")+"\n\n", "groups", "members", "remove", "g-1", "--file", "-")
	if code != 0 || out != "Removed 204 people.\n  left out person-004: unchanged\n" || !strings.Contains(errs, "job 7") || !strings.Contains(errs, "100 of 205") {
		t.Fatalf("job = %d %q %q", code, out, errs)
	}

	// A job that fails says so; one that can't accept losses for so many
	// people doesn't suggest accepting them.
	fake.on("GET /jobs/7", answering(http.StatusOK, map[string]any{"data": map[string]any{"id": "7", "state": "failed", "error": "The database is busy."}}))
	if code, _, errs := runAgainst(t, server, strings.Join(ids, "\n"), "groups", "members", "remove", "g-1", "--file", "-"); code != exitFailed || !strings.Contains(errs, "The database is busy.") {
		t.Fatalf("failed job = %d %q", code, errs)
	}
	fake.on("POST /groups/g-1/members/remove", answering(http.StatusConflict, map[string]any{"error": map[string]any{
		"code": "policy_impact", "message": "Change them 200 at a time.", "details": map[string]any{"losses": []any{}},
	}}))
	if code, _, errs := runAgainst(t, server, strings.Join(ids, "\n"), "groups", "members", "remove", "g-1", "--file", "-", "--accept", "policy_impact"); code != exitConfirm || strings.Contains(errs, "run it again") {
		t.Fatalf("too many = %d %q", code, errs)
	}
}

// Text from the server can't reach the terminal as control characters.
func TestPrintable(t *testing.T) {
	if got := printable("a\x1b]0;x\x07b\u009bc é"); got != "a?]0;x?b?c é" {
		t.Fatalf("printable = %q", got)
	}
	if count(1, "person") != "1 person" || count(2, "person") != "2 people" || count(0, "session") != "0 sessions" {
		t.Fatal("count")
	}
}
