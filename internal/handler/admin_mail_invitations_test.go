package handler

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// sendInvitation sends the Users page's invite dialog.
func sendInvitation(t *testing.T, f *ownedAdminDiagnosticFixture, form url.Values) (int, string) {
	t.Helper()
	return sendInvitationForm(t, f, adminUsersPath, adminUserInvitationPath, form)
}

// sendInvitationForm sends the form for path that page has. A form that is
// taken answers with the page that shows its result.
func sendInvitationForm(t *testing.T, f *ownedAdminDiagnosticFixture, page, path string, form url.Values) (int, string) {
	t.Helper()
	form.Set(auth.CSRFFormFieldName, csrfProofFromForm(t, f.request(page).Body.String(), path))
	answer := postAdminResult(t, f.http, path, form, &http.Cookie{Name: "gofer_session", Value: f.session.Token})
	return answer.Code, answer.Body.String()
}

func danaByMail(change ...string) url.Values {
	form := url.Values{"role": {"user"}, "name": {"Dana Ruiz"}, "username": {"dana"}, "join": {"mail"}, "address": {"dana@example.com"}}
	for i := 0; i < len(change); i += 2 {
		form.Set(change[i], change[i+1])
	}
	return form
}

var danaInvitationPath = regexp.MustCompile(`/admin/users/invitations/[A-Za-z0-9_-]{43}/rotate`)

// inviteDanaByMail sets dana up with her mail account and returns the page
// with the result, her person page and the address that changes how she joins.
func inviteDanaByMail(t *testing.T, f *ownedAdminDiagnosticFixture) (result, page, rotate string) {
	t.Helper()
	code, result := sendInvitation(t, f, danaByMail())
	if code != http.StatusOK {
		t.Fatalf("invite = %d %s", code, result)
	}
	var id string
	if err := f.system.Read().QueryRowContext(t.Context(), `SELECT id FROM users WHERE username = 'dana'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	page = views.AdminUserPagePath(id, views.AdminUserTabOverview, "")
	rotate = danaInvitationPath.FindString(f.request(page).Body.String())
	if rotate == "" {
		t.Fatalf("dana's page at %s doesn't offer to change how she joins: %d %s", page, f.request(page).Code, f.request(page).Body)
	}
	return result, page, rotate
}

func TestAdminInvitesSomeoneWithTheirMailAccount(t *testing.T) {
	f := adminMailSignInFixture(t)
	choice := []string{`name="join"`, `name="address"`}
	wantInPage(t, "invite dialog without an approved server", f.request(adminUsersPath).Body.String(),
		[]string{"Create invitation", "private, single-use enrollment token"}, choice)
	approveAliceServer(t, f)
	wantInPage(t, "invite dialog", f.request(adminUsersPath).Body.String(),
		append(choice, "How they join", `data-admin-invitation-mail-server="example.com"`, "imap.example.com:993 · TLS checks their password, with the part before the @", "Domains with an approved server: example.com"),
		[]string{"Create invitation"})

	result, page, rotate := inviteDanaByMail(t, f)
	revoke := strings.TrimSuffix(rotate, "/rotate") + "/revoke"
	wantInPage(t, "result", result, []string{"data-admin-invitation-mail-result", "dana can sign in now", "/login\n", "Mail address: dana@example.com",
		"Waiting for first sign-in", "Change how they join", revoke}, []string{"Invitation token:", "I saved the invitation"})
	wantInPage(t, "person", f.request(page).Body.String(), []string{"Waiting for first sign-in", "data-admin-user-mail-setup", "dana@example.com", "Since "}, nil)
	wantInPage(t, "approved server", f.request(views.AdminSignInPath).Body.String(), []string{"0 people sign in", "1 person is waiting for their first sign-in"}, nil)
	wantInPage(t, "remove dialog", f.request(views.AdminMailServerPath("example.com", views.AdminMailServerRemove)).Body.String(), []string{"until this domain has an approved server again"}, nil)
	wantInPage(t, "edit dialog", f.request(views.AdminMailServerPath("example.com", views.AdminMailServerEdit)).Body.String(), []string{"which will be at the server saved here"}, nil)
	wantInPage(t, "activity", f.request(views.AdminAuditActivityPath).Body.String(), []string{"Invited dana to join with the mail account dana@example.com (imap.example.com:993"}, nil)

	wantInPage(t, "revoke dialog", f.request(revoke).Body.String(), []string{"no longer be able to join by signing in with dana@example.com"}, nil)
	if answer := ownedSecurityPost(t, f, f.request(revoke).Body.String(), revoke, url.Values{}); answer.Code != http.StatusSeeOther {
		t.Fatalf("revoke = %d %s", answer.Code, answer.Body)
	}
	wantInPage(t, "person after", f.request(page).Body.String(), nil, []string{"Waiting for first sign-in", "data-admin-user-mail-setup"})
}

func TestAdminInvitationSaysWhatIsWrongWithTheAddress(t *testing.T) {
	f := adminMailSignInFixture(t)
	approveAliceServer(t, f)
	turnMailSignInOnForTest(t, f, "alice")
	for address, problem := range map[string]string{
		"":                  "Enter a full mail address, such as name@example.com.",
		"dana":              "Enter a full mail address, such as name@example.com.",
		"dana@example.org":  "No mail server is approved for this address&#39;s domain.",
		"ALICE@example.com": "This address already signs someone else in, or is waiting to.",
	} {
		code, body := sendInvitation(t, f, danaByMail("address", address))
		if code != http.StatusBadRequest {
			t.Fatalf("invite with %q = %d", address, code)
		}
		wantInPage(t, "answer for "+address, body, []string{"data-admin-invitation-address-error>" + problem, `value="Dana Ruiz"`}, nil)
		if address != "" {
			wantInPage(t, "address after "+address, body, []string{`value="` + address + `"`}, nil)
		}
	}
	if code, _ := sendInvitation(t, f, danaByMail("join", "somehow")); code != http.StatusBadRequest {
		t.Fatalf("an unknown way to join = %d", code)
	}
	var invited int
	if err := f.system.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM users WHERE username = 'dana'`).Scan(&invited); err != nil || invited != 0 {
		t.Fatalf("dana was invited %d times, %v", invited, err)
	}
}

// The way someone joins can change until they have: another address, a link
// instead, and back. A refused address keeps the dialog open where it was.
func TestAdminChangesHowSomeoneJoins(t *testing.T) {
	f := adminMailSignInFixture(t)
	approveAliceServer(t, f)
	_, page, rotate := inviteDanaByMail(t, f)
	send := func(form url.Values) (int, string) {
		t.Helper()
		return sendInvitationForm(t, f, rotate, rotate, form)
	}
	dialog := f.request(rotate).Body.String()
	wantInPage(t, "dialog", dialog, []string{"Change how dana joins", "dana can join by signing in with dana@example.com.", `value="dana@example.com"`}, nil)

	for _, list := range []string{"", page} {
		code, body := send(url.Values{"join": {"mail"}, "address": {"dana@example.org"}, "list": {list}})
		if code != http.StatusBadRequest {
			t.Fatalf("a domain without a server = %d", code)
		}
		wantInPage(t, "refused", body, []string{"Change how dana joins", "data-admin-invitation-address-error", `value="dana@example.org"`}, nil)
		if onList := strings.Contains(body, `id="admin-users-results"`); onList != (list == "") {
			t.Fatalf("the dialog from %q is on the list: %t", list, onList)
		}
	}
	setup := func() (address string, tokens int) {
		t.Helper()
		if err := f.system.Read().QueryRowContext(t.Context(), `SELECT COALESCE((SELECT address FROM mail_login_setups), ''),
			(SELECT COUNT(*) FROM user_enrollment_tokens WHERE used_at IS NULL AND revoked_at IS NULL)`).Scan(&address, &tokens); err != nil {
			t.Fatal(err)
		}
		return address, tokens
	}
	if code, body := send(url.Values{"join": {"mail"}, "address": {"dana.ruiz@example.com"}}); code != http.StatusOK {
		t.Fatalf("another address = %d %s", code, body)
	}
	if address, tokens := setup(); address != "dana.ruiz@example.com" || tokens != 0 {
		t.Fatalf("set up with %q, %d links", address, tokens)
	}
	code, link := send(url.Values{"join": {"link"}, "address": {"dana.ruiz@example.com"}})
	if code != http.StatusOK {
		t.Fatalf("a link instead = %d %s", code, link)
	}
	if address, tokens := setup(); address != "" || tokens != 1 {
		t.Fatalf("set up with %q, %d links", address, tokens)
	}
	wantInPage(t, "link", link, []string{"Invitation token:"}, []string{"data-admin-user-mail-setup"})
	wantInPage(t, "dialog of a link", f.request(rotate).Body.String(), []string{"Rotate invitation?", "How they join"}, []string{"Rotate and show token"})
	if code, body := send(url.Values{"join": {"mail"}, "address": {"dana@example.com"}}); code != http.StatusOK {
		t.Fatalf("back to the mail account = %d %s", code, body)
	}
	if address, tokens := setup(); address != "dana@example.com" || tokens != 0 {
		t.Fatalf("set up with %q, %d links", address, tokens)
	}
	wantInPage(t, "activity", f.request(views.AdminAuditActivityPath).Body.String(), []string{"Changed the invitation for dana to the mail account dana@example.com"}, nil)

	// She can still be moved off a server that isn't approved any more.
	if _, err := f.system.Write().Exec(`DELETE FROM mail_login_servers`); err != nil {
		t.Fatal(err)
	}
	wantInPage(t, "dialog without a server", f.request(rotate).Body.String(), []string{"How they join", "No mail server is approved for this address&#39;s domain."}, []string{"Domains with an approved server"})
}

// An administrator is never offered a mail account: they have no mail.
func TestAdministratorsJoinWithALinkOnly(t *testing.T) {
	f := adminMailSignInFixture(t)
	approveAliceServer(t, f)
	wantInPage(t, "administrators", f.request(views.AdminAdministratorsPath).Body.String(), []string{`action="` + adminUserInvitationPath + `"`}, []string{`name="join"`, "How they join"})
	form := danaByMail("role", "administrator", "admin_role", "super_admin")
	_, _ = sendInvitation(t, f, form)
	var setups int
	if err := f.system.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM mail_login_setups`).Scan(&setups); err != nil || setups != 0 {
		t.Fatalf("%d administrators set up with a mail account, %v", setups, err)
	}
}

// Programs that read people from the Admin API see who waits, with no date.
func TestAdminAPISaysWhoWaitsForTheirFirstSignIn(t *testing.T) {
	f := adminMailSignInFixture(t)
	approveAliceServer(t, f)
	inviteDanaByMail(t, f)
	people, err := f.manager.ListAdministratorUsersForSession(t.Context(), "administrator", f.session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, person := range people {
		if person.Username != "dana" {
			continue
		}
		if invitation := adminAPIUserFrom(person).Invitation; invitation == nil || invitation.State != "mail" || invitation.ExpiresAt != nil {
			t.Fatalf("dana's invitation = %+v", invitation)
		}
		return
	}
	t.Fatal("dana isn't listed")
}
