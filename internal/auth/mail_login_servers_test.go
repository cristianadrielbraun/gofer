package auth

import (
	"errors"
	"slices"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// approvedTestServer is where newMailLoginAccounts's people have their
// example.com mailboxes, by the part of the address before the @.
func approvedTestServer() MailLoginServer {
	return MailLoginServer{Domain: "example.com", Provider: "imap", UsernameFormat: MailUsernameLocal,
		IMAPHost: "mail.example.com", IMAPPort: 993, IMAPTLSMode: "tls",
		SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPTLSMode: "tls"}
}

func approveMailServer(t *testing.T, manager *Manager, administrator *Session, server MailLoginServer) {
	t.Helper()
	if _, err := manager.AddMailLoginServer(t.Context(), "administrator", administrator.ID, server); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedMailServerLetsHelpDeskTurnLoginAccountsOn(t *testing.T) {
	for name, test := range map[string]struct {
		role    authz.Role
		groups  []string
		server  func(*MailLoginServer)
		account func(*MailLogin)
		none    bool
		want    error
	}{
		"help desk":                              {role: authz.RoleHelpDesk},
		"user administrator":                     {role: authz.RoleUserAdmin},
		"help desk of their group":               {role: authz.RoleHelpDesk, groups: []string{"g-field"}},
		"help desk of another group":             {role: authz.RoleHelpDesk, groups: []string{"g-office"}, want: ErrMailLoginTargetInvalid},
		"auditor":                                {role: authz.RoleAuditor, want: authz.ErrForbidden},
		"no server approved":                     {role: authz.RoleHelpDesk, none: true, want: authz.ErrForbidden},
		"another domain's server":                {role: authz.RoleHelpDesk, server: func(s *MailLoginServer) { s.Domain = "example.org" }, want: authz.ErrForbidden},
		"another server":                         {role: authz.RoleHelpDesk, account: func(l *MailLogin) { l.IMAPHost = "mail.example.net" }, want: authz.ErrForbidden},
		"another port":                           {role: authz.RoleHelpDesk, account: func(l *MailLogin) { l.IMAPPort = 1993 }, want: authz.ErrForbidden},
		"no encryption":                          {role: authz.RoleHelpDesk, account: func(l *MailLogin) { l.IMAPTLSMode = "plaintext" }, want: authz.ErrForbidden},
		"someone else's mailbox":                 {role: authz.RoleHelpDesk, account: func(l *MailLogin) { l.Username = "sam" }, want: authz.ErrForbidden},
		"the whole address as username":          {role: authz.RoleHelpDesk, account: func(l *MailLogin) { l.Username = "pavel@example.com" }, want: authz.ErrForbidden},
		"security administrator, another server": {role: authz.RoleSecurityAdmin, account: func(l *MailLogin) { l.IMAPHost = "mail.example.net" }},
	} {
		t.Run(name, func(t *testing.T) {
			manager, accounts, administrator := newMailLoginAccounts(t)
			if !test.none {
				server := approvedTestServer()
				if test.server != nil {
					test.server(&server)
				}
				approveMailServer(t, manager, administrator, server)
			}
			if test.account != nil {
				login := accounts.accounts["pavel pavel-mail"]
				test.account(&login)
				accounts.accounts["pavel pavel-mail"] = login
			}
			for _, group := range []string{"g-field", "g-office"} {
				execTestSQL(t, manager, `INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, group, group, group)
			}
			execTestSQL(t, manager, `INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'pavel', CURRENT_TIMESTAMP)`)
			limitAdministrator(t, manager, test.role, test.groups...)
			if _, err := turnMailLoginOn(t, manager, accounts, administrator, "pavel", "pavel-mail"); !errors.Is(err, test.want) {
				t.Fatalf("turn on = %v, want %v", err, test.want)
			}
			if (len(accounts.checked) > 0) != (test.want == nil) {
				t.Fatalf("the saved password was tried at %q", accounts.checked)
			}
		})
	}
}

// The approval has to hold when the change is made, not only when it was
// asked for.
func TestApprovalThatEndsWhileTheServerIsAskedDoesNotCount(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	approveMailServer(t, manager, administrator, approvedTestServer())
	limitAdministrator(t, manager, authz.RoleHelpDesk)
	accounts.during = func() { execTestSQL(t, manager, `DELETE FROM mail_login_servers`) }
	if _, err := turnMailLoginOn(t, manager, accounts, administrator, "pavel", "pavel-mail"); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("turn on = %v", err)
	}
	if address := mailLoginAddress(t, manager, "pavel"); address != "" {
		t.Fatalf("login account = %q", address)
	}
}

func TestLoginAccountFollowsItsOwnerToTheApprovedServer(t *testing.T) {
	for name, test := range map[string]struct {
		move   func(*MailLogin)
		none   bool
		during string
		want   bool
	}{
		"moved to the approved server":         {want: true},
		"no server is approved":                {none: true},
		"moved to another server":              {move: func(l *MailLogin) { l.IMAPHost = "elsewhere.example.net" }},
		"moved to someone else's mailbox":      {move: func(l *MailLogin) { l.Username = "sam" }},
		"the approval ends during a sign-in":   {during: `DELETE FROM mail_login_servers`},
		"the account's own address is another": {move: func(l *MailLogin) { l.Address = "ines@club.example" }, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			manager, accounts, administrator := newMailLoginAccounts(t)
			if !test.none {
				server := approvedTestServer()
				server.IMAPHost = "new.example.com"
				approveMailServer(t, manager, administrator, server)
			}
			// It was turned on for ines.m at mail.example.com.
			moved := accounts.accounts["ines ines-mail"]
			moved.IMAPHost, moved.Username = "new.example.com", "ines"
			if test.move != nil {
				test.move(&moved)
			}
			accounts.accounts["ines ines-mail"] = moved
			if test.during != "" {
				accounts.during = func() { execTestSQL(t, manager, test.during) }
			}
			if works := manager.MailLoginWorks(t.Context(), "ines"); works != (test.want || test.during != "") {
				t.Fatalf("login account works = %t", works)
			}
			_, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword)
			if test.want != (err == nil) || err != nil && !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("sign-in = %v, want it to work: %t", err, test.want)
			}
			login, readErr := manager.MailLoginOf(t.Context(), "ines")
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !test.want {
				if login.IMAPHost != "mail.example.com" || login.Username != "ines.m" || len(accounts.saved) != 0 {
					t.Fatalf("login account = %+v, saved %q", login, accounts.saved)
				}
				if test.during == "" && len(accounts.checked) != 0 {
					t.Fatalf("the password went to %q", accounts.checked)
				}
				return
			}
			if login.IMAPHost != "new.example.com" || login.Username != "ines" || login.Address != "Ines@Example.com" || login.LastUsedAt == nil ||
				!slices.Equal(accounts.checked, []string{"ines-mail ines@new.example.com"}) {
				t.Fatalf("login account = %+v, asked %q", login, accounts.checked)
			}
			// It's the login account at the new server now, approved or not.
			if err := manager.RemoveMailLoginServer(t.Context(), "administrator", administrator.ID, "example.com"); err != nil {
				t.Fatal(err)
			}
			if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil {
				t.Fatalf("sign-in after the server was removed = %v", err)
			}
		})
	}
}

// Changing or removing an approved server signs nobody out and turns nothing
// off.
func TestApprovedServerChangeLeavesLoginAccountsOn(t *testing.T) {
	manager, _, administrator := newMailLoginAccounts(t)
	approveMailServer(t, manager, administrator, approvedTestServer())
	result, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	other := approvedTestServer()
	other.IMAPHost = "new.example.com"
	if _, err := manager.ChangeMailLoginServer(t.Context(), "administrator", administrator.ID, other); err != nil {
		t.Fatal(err)
	}
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil {
		t.Fatalf("sign-in after the change = %v", err)
	}
	if err := manager.RemoveMailLoginServer(t.Context(), "administrator", administrator.ID, "example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil || !sessionWorks(t, manager, result.Session) {
		t.Fatalf("sign-in after the removal = %v", err)
	}
}

func TestMailLoginServersAreListedChangedAndRecorded(t *testing.T) {
	manager, _, administrator := newMailLoginAccounts(t)
	ctx := t.Context()
	server := approvedTestServer()
	server.Domain, server.IMAPHost = " Example.COM. ", "MAIL.example.com."
	added, err := manager.AddMailLoginServer(ctx, "administrator", administrator.ID, server)
	if err != nil || added != approvedTestServer() {
		t.Fatalf("added = %+v, %v", added, err)
	}
	if _, err := manager.AddMailLoginServer(ctx, "administrator", administrator.ID, server); !errors.Is(err, ErrMailLoginServerExists) {
		t.Fatalf("added twice = %v", err)
	}
	// A domain that ends like another one isn't it.
	short := approvedTestServer()
	short.Domain = "ample.com"
	approveMailServer(t, manager, administrator, short)
	servers, err := manager.ListMailLoginServers(ctx, "administrator", administrator.ID)
	if err != nil || len(servers) != 2 || servers[0].Domain != "ample.com" || servers[0].People != 0 ||
		servers[1].MailLoginServer != approvedTestServer() || servers[1].People != 1 || servers[1].UpdatedAt.IsZero() {
		t.Fatalf("servers = %+v, %v", servers, err)
	}
	// Saving it as it is changes and records nothing.
	if _, err := manager.ChangeMailLoginServer(ctx, "administrator", administrator.ID, approvedTestServer()); err != nil {
		t.Fatal(err)
	}
	jmap := MailLoginServer{Domain: "example.com", Provider: "jmap", JMAPSessionURL: "jmap.example.com", UsernameFormat: MailUsernameAddress}
	changed, err := manager.ChangeMailLoginServer(ctx, "administrator", administrator.ID, jmap)
	if err != nil || changed.JMAPSessionURL != "https://jmap.example.com/.well-known/jmap" {
		t.Fatalf("changed = %+v, %v", changed, err)
	}
	if err := manager.RemoveMailLoginServer(ctx, "administrator", administrator.ID, "example.com"); err != nil {
		t.Fatal(err)
	}
	if err := manager.RemoveMailLoginServer(ctx, "administrator", administrator.ID, "example.com"); !errors.Is(err, ErrMailLoginServerNotFound) {
		t.Fatalf("removed twice = %v", err)
	}
	if _, err := manager.ChangeMailLoginServer(ctx, "administrator", administrator.ID, jmap); !errors.Is(err, ErrMailLoginServerNotFound) {
		t.Fatalf("changed after it was removed = %v", err)
	}
	for action, want := range map[string]int{"added": 2, "changed": 1, "removed": 1} {
		page, err := audit.List(ctx, manager.db.Read(), audit.Filter{Action: "security.mail_login_server_" + action}, 0, 0)
		if err != nil || len(page.Records) != want {
			t.Fatalf("%s records = %+v, %v", action, page.Records, err)
		}
		if action == "changed" {
			change := page.Records[0].Changes["server"]
			if change.From != "mail.example.com:993" || change.To != "https://jmap.example.com/.well-known/jmap" || page.Records[0].Changes["smtp"].From != "smtp.example.com:465" {
				t.Fatalf("changes = %+v", page.Records[0].Changes)
			}
		}
	}

	limitAdministrator(t, manager, authz.RoleHelpDesk)
	if _, err := manager.AddMailLoginServer(ctx, "administrator", administrator.ID, approvedTestServer()); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("help desk added = %v", err)
	}
	if err := manager.RemoveMailLoginServer(ctx, "administrator", administrator.ID, "ample.com"); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("help desk removed = %v", err)
	}
	if _, err := manager.ListMailLoginServers(ctx, "administrator", administrator.ID); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("help desk listed = %v", err)
	}
}

func TestMailLoginServerIsCheckedBeforeItIsSaved(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*MailLoginServer)
		want   MailLoginServerField
	}{
		"no domain":             {func(s *MailLoginServer) { s.Domain = "" }, MailLoginServerDomain},
		"an address":            {func(s *MailLoginServer) { s.Domain = "alex@example.com" }, MailLoginServerDomain},
		"every subdomain":       {func(s *MailLoginServer) { s.Domain = "*.example.com" }, MailLoginServerDomain},
		"no IMAP server":        {func(s *MailLoginServer) { s.IMAPHost = "" }, MailLoginServerIMAP},
		"an address for a name": {func(s *MailLoginServer) { s.IMAPHost = "mail.example.com/inbox" }, MailLoginServerIMAP},
		"a port too high":       {func(s *MailLoginServer) { s.IMAPPort = 70000 }, MailLoginServerIMAP},
		"unknown encryption":    {func(s *MailLoginServer) { s.SMTPTLSMode = "maybe" }, MailLoginServerSMTP},
		"no SMTP server":        {func(s *MailLoginServer) { s.SMTPHost = "" }, MailLoginServerSMTP},
		"another kind":          {func(s *MailLoginServer) { s.Provider = "gmail" }, MailLoginServerProvider},
		"an unknown username":   {func(s *MailLoginServer) { s.UsernameFormat = "" }, MailLoginServerUsername},
		"no JMAP server":        {func(s *MailLoginServer) { s.Provider = "jmap" }, MailLoginServerJMAP},
		"a JMAP server with a password": {func(s *MailLoginServer) {
			s.Provider, s.JMAPSessionURL = "jmap", "https://alex:secret@example.com/jmap"
		}, MailLoginServerJMAP},
		"another address for JMAP": {func(s *MailLoginServer) { s.Provider, s.JMAPSessionURL = "jmap", "ftp://example.com" }, MailLoginServerJMAP},
	} {
		server := approvedTestServer()
		test.change(&server)
		var invalid *MailLoginServerInvalidError
		if _, err := NormalizeMailLoginServer(server); !errors.As(err, &invalid) || invalid.Field != test.want {
			t.Errorf("%s: %v, want the %s refused", name, err, test.want)
		}
	}
}

func TestJMAPLoginAccountIsApprovedByItsServer(t *testing.T) {
	server, err := NormalizeMailLoginServer(MailLoginServer{Domain: "example.com", Provider: "jmap", JMAPSessionURL: "jmap.example.com", UsernameFormat: MailUsernameAddress})
	if err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]bool{
		"https://jmap.example.com/session":           true,
		"https://JMAP.example.com:443/api/session":   true,
		"http://jmap.example.com/session":            false,
		"https://jmap.example.com:8443/session":      false,
		"https://jmap.example.com.evil.test/session": false,
	} {
		login := MailLogin{Address: "Alex@Example.com", Username: "alex@example.com", Provider: "jmap", JMAPSessionURL: address}
		if got := server.Has(login); got != want {
			t.Errorf("%s approved = %t, want %t", address, got, want)
		}
	}
}
