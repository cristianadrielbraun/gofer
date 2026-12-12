package handler

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/adminclient"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// "gofer admin users" and "gofer admin groups" work against the API as it
// is: what they send is what it takes, and they read what it answers.
func TestAdminCLIAgainstTheAPI(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "alex.rowe", "blake.hart")
	_, token := apiServiceAccount(t, manager, sessionCookie, "hr-sync", authz.RoleUserAdmin)
	server := httptest.NewServer(stack)
	t.Cleanup(server.Close)
	run := func(stdin string, args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		env := map[string]string{"GOFER_ADMIN_URL": server.URL, "GOFER_ADMIN_TOKEN": token}
		code := adminclient.Run(t.Context(), args, func(name string) string { return env[name] }, server.Client(), strings.NewReader(stdin), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	if code, out, errs := run("", "users", "list", "--status", "active"); code != 0 || !strings.Contains(out, "alex.rowe") || !strings.Contains(out, "blake.hart") {
		t.Fatalf("list = %d %q %q", code, out, errs)
	}
	if code, out, errs := run("", "users", "disable", "blake.hart"); code != 0 || out != "blake.hart is disabled.\n" {
		t.Fatalf("disable = %d %q %q", code, out, errs)
	}
	if code, out, errs := run("", "users", "show", "blake.hart"); code != 0 || !strings.Contains(out, "status: disabled\n") {
		t.Fatalf("show = %d %q %q", code, out, errs)
	}
	code, out, errs := run("", "users", "invite", "--username", "casey.lin", "--name", "Casey Lin")
	if code != 0 || !strings.Contains(out, "Invited casey.lin.") || !strings.Contains(out, "Address: https://gofer.example/account/enroll\n") || !strings.Contains(out, "Code:    ") {
		t.Fatalf("invite = %d %q %q", code, out, errs)
	}

	_, body := apiSend(t, stack, "POST", "/groups", token, `{"name":"Field team"}`)
	group := body["data"].(map[string]any)["id"].(string)
	if code, out, errs := run("alex.rowe\nblake.hart\n", "groups", "members", "add", group, "--file", "-"); code != 0 || out != "Added 2 people, in Field team: alex.rowe, blake.hart\n" {
		t.Fatalf("add = %d %q %q", code, out, errs)
	}
	if code, out, errs := run("", "groups", "list"); code != 0 || !strings.Contains(out, "Field team") || !strings.Contains(out, group) {
		t.Fatalf("groups = %d %q %q", code, out, errs)
	}
	ids := make([]string, 205)
	for i := range ids {
		ids[i] = fmt.Sprintf("person-%03d", i)
	}
	addBulkPeople(t, db, "active", ids...)
	code, out, errs = run(strings.Join(ids, "\n"), "groups", "members", "add", group, "--file", "-")
	if code != 0 || out != "Added 205 people.\n" || !strings.Contains(errs, "in the background") {
		t.Fatalf("add many = %d %q %q", code, out, errs)
	}
	if apiChangesRecorded(t, db, "hr-sync", "user.disabled") != 1 {
		t.Fatal("the disable isn't in Activity under the service account")
	}
}
