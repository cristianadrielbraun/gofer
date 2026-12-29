package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	mailautodiscover "github.com/cristianadrielbraun/gofer/internal/mail/autodiscover"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// aliceMailServer is the server alice's and bob's accounts are on, as the
// dialog's form sends it.
func aliceMailServer(change ...string) url.Values {
	form := url.Values{"domain": {"example.com"}, "provider": {"imap"}, "username_format": {"local"},
		"imap_host": {"imap.example.com"}, "imap_port": {"993"}, "imap_tls_mode": {"tls"},
		"smtp_host": {"smtp.example.com"}, "smtp_port": {"465"}, "smtp_tls_mode": {"tls"}}
	for i := 0; i < len(change); i += 2 {
		form.Set(change[i], change[i+1])
	}
	return form
}

// approveAliceServer approves that server for signing in, without the
// console.
func approveAliceServer(t *testing.T, f *ownedAdminDiagnosticFixture) {
	t.Helper()
	if _, err := f.system.Write().Exec(`INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format)
		VALUES ('example.com', 'imap', 'imap.example.com', 993, 'tls', 'smtp.example.com', 465, 'tls', 'local')`); err != nil {
		t.Fatal(err)
	}
}

// sendMailServer sends a dialog's form as the page drawn for it would.
func sendMailServer(t *testing.T, f *ownedAdminDiagnosticFixture, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return ownedSecurityPost(t, f, f.request(path).Body.String(), path, form)
}

func approvedMailServers(t *testing.T, f *ownedAdminDiagnosticFixture) []auth.ApprovedMailLoginServer {
	t.Helper()
	servers, err := f.manager.ListMailLoginServers(t.Context(), "administrator", f.session.ID)
	if err != nil {
		t.Fatal(err)
	}
	return servers
}

func TestAdminAddsChangesAndRemovesAMailServer(t *testing.T) {
	f := adminMailSignInFixture(t)
	wantInPage(t, "empty card", f.request(views.AdminSignInPath).Body.String(),
		[]string{"Mail servers people sign in with", "No mail server is approved yet.", views.AdminMailServerAddPath}, nil)

	added := sendMailServer(t, f, views.AdminMailServerAddPath, aliceMailServer("domain", " Example.COM "))
	if added.Code != http.StatusSeeOther || added.Header().Get("Location") != views.AdminSignInPath {
		t.Fatalf("add = %d %s", added.Code, added.Body)
	}
	turnMailSignInOnForTest(t, f, "alice")
	edit, remove := views.AdminMailServerPath("example.com", views.AdminMailServerEdit), views.AdminMailServerPath("example.com", views.AdminMailServerRemove)
	wantInPage(t, "card", f.request(views.AdminSignInPath).Body.String(),
		[]string{`data-admin-mail-server="example.com"`, "imap.example.com:993 · TLS", "smtp.example.com:465 · TLS", "Username like alex<", "1 person signs in", edit, remove},
		[]string{"No mail server is approved yet."})

	wantInPage(t, "edit dialog", f.request(edit).Body.String(),
		[]string{"Mail server of example.com", `value="imap.example.com"`, "Nobody is signed out."}, nil)
	// The domain of a server that's changed is the one in its address.
	changed := sendMailServer(t, f, edit, aliceMailServer("domain", "example.org", "imap_host", "imap.example.net"))
	if changed.Code != http.StatusSeeOther {
		t.Fatalf("change = %d %s", changed.Code, changed.Body)
	}
	if servers := approvedMailServers(t, f); len(servers) != 1 || servers[0].Domain != "example.com" || servers[0].IMAPHost != "imap.example.net" {
		t.Fatalf("servers = %+v", servers)
	}

	wantInPage(t, "remove dialog", f.request(remove).Body.String(), []string{"Remove the mail server of example.com?", "and still can."}, nil)
	if removed := sendMailServer(t, f, remove, url.Values{}); removed.Code != http.StatusSeeOther {
		t.Fatalf("remove = %d %s", removed.Code, removed.Body)
	}
	if servers := approvedMailServers(t, f); len(servers) != 0 || !f.manager.MailLoginWorks(t.Context(), "alice") {
		t.Fatalf("servers left = %+v, alice signs in = %t", servers, f.manager.MailLoginWorks(t.Context(), "alice"))
	}
	if gone := f.request(edit); gone.Code != http.StatusSeeOther || gone.Header().Get("Location") != views.AdminSignInPath {
		t.Fatalf("dialog of a server that's gone = %d %v", gone.Code, gone.Header())
	}
}

func TestAdminMailServerSaysWhatIsWrong(t *testing.T) {
	f := adminMailSignInFixture(t)
	for name, test := range map[string]struct {
		form url.Values
		want []string
	}{
		"domain":   {aliceMailServer("domain", "not a domain"), []string{"Enter a domain, such as example.com.", `value="not a domain"`}},
		"wildcard": {aliceMailServer("domain", "*.example.com"), []string{"Enter a domain, such as example.com."}},
		"port":     {aliceMailServer("imap_port", "70000"), []string{`id="admin-mail-server-imap-error"`, "a port from 1 to 65535", `value="70000"`}},
		"smtp":     {aliceMailServer("smtp_host", ""), []string{`id="admin-mail-server-smtp-error"`}},
		"jmap":     {aliceMailServer("provider", "jmap", "jmap_session_url", "ftp://jmap.example.com"), []string{`id="admin-mail-server-jmap-error"`}},
	} {
		answer := sendMailServer(t, f, views.AdminMailServerAddPath, test.form)
		if answer.Code != http.StatusConflict {
			t.Fatalf("%s = %d", name, answer.Code)
		}
		wantInPage(t, name, answer.Body.String(), test.want, []string{"data-admin-mail-server-refusal"})
	}
	approveAliceServer(t, f)
	again := sendMailServer(t, f, views.AdminMailServerAddPath, aliceMailServer())
	wantInPage(t, "a second server", again.Body.String(), []string{"This domain already has a mail server."}, nil)
	if servers := approvedMailServers(t, f); len(servers) != 1 {
		t.Fatalf("servers = %+v", servers)
	}
}

// Approving a server doesn't let anyone use one their policies refuse, so
// one nobody can use isn't approved.
func TestAdminMailServerFollowsThePolicies(t *testing.T) {
	set := func(t *testing.T, f *ownedAdminDiagnosticFixture, policyID, key, value string) {
		t.Helper()
		if _, err := f.system.Write().Exec(`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, policy.DefaultID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.system.Write().Exec(`INSERT OR REPLACE INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP)`, policyID, key, value); err != nil {
			t.Fatal(err)
		}
	}
	for name, test := range map[string]struct {
		key, value string
		form       url.Values
		want       string
	}{
		"server":      {policy.MailAllowedServers.Key, `["*.example.net"]`, aliceMailServer(), "No policy lets people connect to imap.example.com."},
		"domain":      {policy.MailAllowedDomains.Key, `["example.net"]`, aliceMailServer(), "No policy lets people add mail accounts with addresses at example.com."},
		"type":        {policy.MailAccountTypes.Key, `["jmap"]`, aliceMailServer(), "No policy lets people add IMAP accounts."},
		"private":     {"", "", aliceMailServer("imap_host", "10.0.0.8"), "10.0.0.8:993 is on a private network, and no policy allows it."},
		"unencrypted": {"", "", aliceMailServer("imap_host", "10.0.0.9", "imap_port", "143", "imap_tls_mode", "plaintext"), "No policy allows an unencrypted connection to 10.0.0.9:143."},
	} {
		t.Run(name, func(t *testing.T) {
			f := adminMailSignInFixture(t)
			if err := f.system.AddPrivateTargetException(t.Context(), "imap", "10.0.0.9", 143, "administrator"); err != nil {
				t.Fatal(err)
			}
			if test.key != "" {
				set(t, f, policy.DefaultID, test.key, test.value)
			}
			answer := sendMailServer(t, f, views.AdminMailServerAddPath, test.form)
			if answer.Code != http.StatusConflict {
				t.Fatalf("add = %d", answer.Code)
			}
			wantInPage(t, "answer", answer.Body.String(),
				[]string{"data-admin-mail-server-refusal", test.want, `href="` + views.AdminPolicyPath(policy.DefaultID, views.AdminPolicyTabAccounts) + `"`}, nil)
			if servers := approvedMailServers(t, f); len(servers) != 0 {
				t.Fatalf("servers = %+v", servers)
			}
		})
	}
	t.Run("someone's own policy", func(t *testing.T) {
		f := adminMailSignInFixture(t)
		set(t, f, policy.DefaultID, policy.MailAllowedServers.Key, `["*.example.net"]`)
		for _, statement := range []string{
			`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
			`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-office', 'user', 'alice', CURRENT_TIMESTAMP)`,
		} {
			if _, err := f.system.Write().Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
		set(t, f, "p-office", policy.MailAllowedServers.Key, `["*.example.com"]`)
		if answer := sendMailServer(t, f, views.AdminMailServerAddPath, aliceMailServer()); answer.Code != http.StatusSeeOther {
			t.Fatalf("add = %d %s", answer.Code, answer.Body)
		}
	})
	t.Run("an exception", func(t *testing.T) {
		f := adminMailSignInFixture(t)
		if err := f.system.AddPrivateTargetException(t.Context(), "imap", "10.0.0.8", 143, "administrator"); err != nil {
			t.Fatal(err)
		}
		if err := f.system.AddPlaintextTransportException(t.Context(), "imap", "10.0.0.8", 143, "administrator"); err != nil {
			t.Fatal(err)
		}
		form := aliceMailServer("imap_host", "10.0.0.8", "imap_port", "143", "imap_tls_mode", "plaintext")
		if answer := sendMailServer(t, f, views.AdminMailServerAddPath, form); answer.Code != http.StatusSeeOther {
			t.Fatalf("add = %d %s", answer.Code, answer.Body)
		}
		wantInPage(t, "card", f.request(views.AdminSignInPath).Body.String(), []string{"10.0.0.8:143"}, nil)
	})
}

var mailServerFieldsProof = regexp.MustCompile(`_csrf&#34;:&#34;([^&]+)&#34;`)

// Choosing a type or an encryption draws the fields again with what was
// typed, and saves nothing.
func TestAdminMailServerFieldsAreDrawnAgain(t *testing.T) {
	f := adminMailSignInFixture(t)
	proof := mailServerFieldsProof.FindStringSubmatch(f.request(views.AdminMailServerAddPath).Body.String())
	if proof == nil {
		t.Fatal("the fields can't be drawn again")
	}
	draw := func(form url.Values) string {
		t.Helper()
		form.Set("_csrf", proof[1])
		r := httptest.NewRequest(http.MethodPost, views.AdminMailServerFieldsPath, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "gofer_session", Value: f.session.Token})
		w := httptest.NewRecorder()
		f.http.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("fields = %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	wantInPage(t, "JMAP fields", draw(aliceMailServer("provider", "jmap")), []string{`data-admin-mail-server-fields="jmap"`, `name="jmap_session_url"`, `value="example.com"`}, []string{`name="imap_host"`, "<html"})
	wantInPage(t, "IMAP fields after JMAP", draw(url.Values{"domain": {"example.com"}, "provider": {"imap"}}), []string{`name="imap_port"`, `value="993"`, `value="465"`}, []string{"data-admin-mail-server-unencrypted"})
	wantInPage(t, "unencrypted", draw(aliceMailServer("smtp_tls_mode", "plaintext")), []string{"data-admin-mail-server-unencrypted", `value="imap.example.com"`}, nil)
	wantInPage(t, "a domain that isn't one", draw(aliceMailServer("domain", "alex@", "find", "1")), []string{"Enter a domain, such as example.com."}, nil)
	if servers := approvedMailServers(t, f); len(servers) != 0 {
		t.Fatalf("servers = %+v", servers)
	}
}

func TestAdminMailServerTakesTheFirstSettingsWithAPassword(t *testing.T) {
	gmail := mailautodiscover.Candidate{Provider: "gmail", IMAPHost: "imap.gmail.com", SMTPHost: "smtp.gmail.com"}
	oauth := mailautodiscover.Candidate{Provider: "imap", AuthMethod: "oauth2", IMAPHost: "imap.example.net", SMTPHost: "smtp.example.net"}
	password := mailautodiscover.Candidate{Provider: "imap", Username: "alex", IMAPHost: "mail.example.com", IMAPPort: 143, IMAPTLSMode: "starttls", SMTPHost: "send.example.com", SMTPPort: 587, SMTPTLSMode: "starttls"}
	form := views.AdminMailServerForm{IMAPHost: "typed.example.com"}
	if adminMailServerFormFound(&form, "alex", []mailautodiscover.Candidate{gmail, oauth}) || form.IMAPHost != "typed.example.com" {
		t.Fatalf("settings without a password = %+v", form)
	}
	if !adminMailServerFormFound(&form, "alex", []mailautodiscover.Candidate{gmail, oauth, password}) ||
		form.IMAPHost != "mail.example.com" || form.IMAPPort != "143" || form.IMAPTLSMode != "starttls" || form.SMTPHost != "send.example.com" || form.SMTPPort != "587" ||
		form.UsernameFormat != auth.MailUsernameLocal {
		t.Fatalf("form = %+v", form)
	}
	password.Username = "alex@example.com"
	if !adminMailServerFormFound(&form, "alex", []mailautodiscover.Candidate{password}) || form.UsernameFormat != auth.MailUsernameAddress {
		t.Fatalf("form = %+v", form)
	}
}

func TestAdminMailServersFollowTheRole(t *testing.T) {
	f := adminMailSignInFixture(t)
	approveAliceServer(t, f)
	page := f.request(views.AdminMailServerAddPath).Body.String()
	edit := views.AdminMailServerPath("example.com", views.AdminMailServerEdit)
	if _, err := f.system.Write().Exec(`UPDATE admin_role_assignments SET role = 'auditor' WHERE user_id = 'administrator'`); err != nil {
		t.Fatal(err)
	}
	wantInPage(t, "card", f.request(views.AdminSignInPath).Body.String(), []string{`data-admin-mail-server="example.com"`}, []string{views.AdminMailServerAddPath, edit})
	for _, path := range []string{views.AdminMailServerAddPath, edit} {
		if response := f.request(path); response.Code != http.StatusForbidden {
			t.Fatalf("auditor opens %s = %d", path, response.Code)
		}
	}
	if response := ownedSecurityPost(t, f, page, views.AdminMailServerAddPath, aliceMailServer("domain", "example.org")); response.Code != http.StatusForbidden {
		t.Fatalf("auditor adds a server = %d", response.Code)
	}
	if servers := approvedMailServers(t, f); len(servers) != 1 {
		t.Fatalf("servers = %+v", servers)
	}
}

// An account that signs its person in can move to the approved server and
// says so wherever it's shown.
func TestAdminSeesAMailAccountOnAnotherServerThanTheApprovedOne(t *testing.T) {
	f := adminMailSignInFixture(t)
	if _, err := f.system.Write().Exec(`INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format)
		VALUES ('example.com', 'imap', 'imap.example.net', 993, 'tls', 'smtp.example.net', 465, 'tls', 'local')`); err != nil {
		t.Fatal(err)
	}
	wantInPage(t, "dialog", f.request(views.AdminMailSignInPath("alice", f.accounts["alice"].ID, false)).Body.String(),
		[]string{"data-admin-mail-sign-in-other-server", "imap.example.net:993", `name="reference"`}, []string{"data-admin-mail-sign-in-approved"})
}

// A group with a policy, for the ones new people are put in.
func addFieldTeam(t *testing.T, f *ownedAdminDiagnosticFixture) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-field', 'Field team', 'field team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-field', 'Field rules', 'field rules', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-field', 'group', 'g-field', CURRENT_TIMESTAMP)`,
	} {
		if _, err := f.system.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func setFieldPolicy(t *testing.T, f *ownedAdminDiagnosticFixture, key, value string) {
	t.Helper()
	if _, err := f.system.Write().Exec(`INSERT OR REPLACE INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-field', ?, ?, CURRENT_TIMESTAMP)`, key, value); err != nil {
		t.Fatal(err)
	}
}

func TestAdminLetsNewPeopleJoinOnAMailServer(t *testing.T) {
	f := adminMailSignInFixture(t)
	addFieldTeam(t, f)
	wantInPage(t, "add dialog", f.request(views.AdminMailServerAddPath).Body.String(),
		[]string{"Let new people join", `name="new_people"`, `name="new_people_group"`, "Field team"}, nil)
	if added := sendMailServer(t, f, views.AdminMailServerAddPath, aliceMailServer()); added.Code != http.StatusSeeOther {
		t.Fatalf("add = %d %s", added.Code, added.Body)
	}
	if servers := approvedMailServers(t, f); servers[0].NewPeople {
		t.Fatal("new people can join on a server that was only approved")
	}
	wantInPage(t, "card", f.request(views.AdminSignInPath).Body.String(), nil, []string{"New people can join"})

	edit := views.AdminMailServerPath("example.com", views.AdminMailServerEdit)
	if changed := sendMailServer(t, f, edit, aliceMailServer("new_people", "1", "new_people_group", "g-field")); changed.Code != http.StatusSeeOther {
		t.Fatalf("switch on = %d %s", changed.Code, changed.Body)
	}
	if servers := approvedMailServers(t, f); !servers[0].NewPeople || servers[0].NewPeopleGroupID != "g-field" {
		t.Fatalf("servers = %+v", servers)
	}
	wantInPage(t, "card", f.request(views.AdminSignInPath).Body.String(), []string{"New people can join, in the group Field team"}, nil)
	wantInPage(t, "edit dialog", f.request(edit).Body.String(), []string{`name="new_people_group" value="g-field"`}, nil)

	// The group can't go while people are put in it.
	path := "/admin/groups/g-field/delete"
	refused := ownedSecurityPost(t, f, f.request("/admin/groups/g-field/settings").Body.String(), path, url.Values{"version": {"1"}})
	wantInPage(t, "deleting the group", refused.Body.String(), []string{"new people who join with an address at example.com are put in it"}, nil)
	if refused.Code != http.StatusConflict {
		t.Fatalf("deleting the group = %d", refused.Code)
	}

	if changed := sendMailServer(t, f, edit, aliceMailServer("new_people_group", "g-field")); changed.Code != http.StatusSeeOther {
		t.Fatalf("switch off = %d %s", changed.Code, changed.Body)
	}
	if servers := approvedMailServers(t, f); servers[0].NewPeople || servers[0].NewPeopleGroupID != "" {
		t.Fatalf("servers = %+v", servers)
	}
	gone := sendMailServer(t, f, edit, aliceMailServer("new_people", "1", "new_people_group", "g-gone"))
	wantInPage(t, "a group that's gone", gone.Body.String(), []string{`id="admin-mail-server-group-error"`, "This group is gone."}, nil)
}

// A server new people could never sign in at isn't saved, whatever other
// people's policies let them do.
func TestAdminMailServerFollowsThePoliciesOfNewPeople(t *testing.T) {
	for name, test := range map[string]struct{ key, value, want string }{
		"sign-in methods": {policy.SignInMethods.Key, `["password"]`, "The policies for new people don&#39;t let them sign in with a mail account."},
		"servers":         {policy.MailAllowedServers.Key, `["*.example.net"]`, "The policies for new people don&#39;t let them connect to imap.example.com."},
		"domains":         {policy.MailAllowedDomains.Key, `["example.net"]`, "The policies for new people don&#39;t let them add mail accounts with addresses at example.com."},
	} {
		t.Run(name, func(t *testing.T) {
			f := adminMailSignInFixture(t)
			addFieldTeam(t, f)
			setFieldPolicy(t, f, test.key, test.value)
			refused := sendMailServer(t, f, views.AdminMailServerAddPath, aliceMailServer("new_people", "1", "new_people_group", "g-field"))
			if refused.Code != http.StatusConflict {
				t.Fatalf("add = %d", refused.Code)
			}
			// What was chosen stays chosen.
			wantInPage(t, "answer", refused.Body.String(), []string{"data-admin-mail-server-refusal", test.want, `name="new_people_group" value="g-field"`}, nil)
			// Without the group its policy doesn't count.
			if added := sendMailServer(t, f, views.AdminMailServerAddPath, aliceMailServer("new_people", "1")); added.Code != http.StatusSeeOther {
				t.Fatalf("add without the group = %d %s", added.Code, added.Body)
			}
		})
	}
}
