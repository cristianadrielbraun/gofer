package handler

import (
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/directory"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPManageFoldersIdentitiesSettings(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	ctx := t.Context()
	// From addresses for shared mailboxes are made only once chosen.
	if err := db.MergeUISettings(ctx, "owner", map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "victim-account", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeSettings, MCPScopeMailRead, MCPScopeMailOrganize}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, r := mcpCall[map[string]any](t, session, tool, args)
		return out, r.IsError, mcpResultText(r)
	}

	if _, isErr, text := call("set_appearance", map[string]any{"folder_id": "own-inbox", "color": "#22c55e"}); isErr {
		t.Fatalf("set_appearance: %s", text)
	}
	if _, isErr, text := call("set_appearance", map[string]any{"folder_id": "support-inbox", "color": "#3b82f6", "icon": "heart"}); isErr {
		t.Fatalf("set_appearance with an icon: %s", text)
	}
	folders, _ := mcpCall[mcpListFoldersOut](t, session, "list_folders", map[string]any{"account_id": "victim-account"})
	for _, f := range folders.Folders {
		if f.ID == "own-inbox" && f.Color != "#22c55e" {
			t.Fatalf("color not saved: %+v", f)
		}
	}
	if _, isErr, _ := call("set_appearance", map[string]any{"folder_id": "attacker-inbox", "color": "#000000"}); !isErr {
		t.Fatal("changed another user's folder")
	}
	if _, isErr, _ := call("rename_folder", map[string]any{"folder_id": "attacker-inbox", "name": "x"}); !isErr {
		t.Fatal("renamed another user's folder")
	}
	if _, isErr, text := call("delete_folder", map[string]any{"folder_id": "own-inbox"}); !isErr || !strings.Contains(text, "confirm") {
		t.Fatalf("delete without confirm: %s", text)
	}
	if _, isErr, text := call("empty_folder", map[string]any{"folder_id": "own-inbox"}); !isErr || !strings.Contains(text, "confirm") {
		t.Fatalf("empty without confirm: %s", text)
	}

	out, isErr, text := call("save_identity", map[string]any{"account_id": "victim-account", "name": "Ana Sales", "email": "sales@example.com"})
	if isErr {
		t.Fatalf("save_identity: %s", text)
	}
	var salesID, supportID string
	for _, i := range out["identities"].([]any) {
		identity := i.(map[string]any)
		switch identity["email"] {
		case "sales@example.com":
			salesID = identity["id"].(string)
		case "support@example.com":
			supportID = identity["id"].(string)
			if identity["shared_mailbox"] != "support@example.com" || identity["state"] != "active" {
				t.Fatalf("shared identity = %+v", identity)
			}
		}
	}
	if salesID == "" || supportID == "" {
		t.Fatalf("identities = %+v", out)
	}
	if _, isErr, text := call("save_identity", map[string]any{"account_id": "victim-account", "email": "not an address"}); !isErr {
		t.Fatalf("saved a bad address: %s", text)
	}
	if out, isErr, text := call("set_default_identity", map[string]any{"account_id": "victim-account", "identity_id": salesID}); isErr || !strings.Contains(text, `"default":true`) {
		t.Fatalf("set_default_identity: %+v %s", out, text)
	}
	if _, isErr, text := call("set_shared_identity_enabled", map[string]any{"account_id": "victim-account", "identity_id": supportID, "enabled": false}); isErr || !strings.Contains(text, `"state":"disabled"`) {
		t.Fatalf("turn off shared identity: %s", text)
	}

	if _, isErr, text := call("save_signature", map[string]any{"name": "Work", "text_body": "Ana\nExample Ltd"}); isErr {
		t.Fatalf("save_signature: %s", text)
	}
	sigs, _ := mcpCall[mcpSignaturesOut](t, session, "list_signatures", nil)
	if len(sigs.Signatures) != 1 || sigs.Signatures[0].Name != "Work" {
		t.Fatalf("signatures = %+v", sigs)
	}

	settings, _ := mcpCall[mcpSettingsOut](t, session, "update_settings", map[string]any{"settings": map[string]string{"shared_mailboxes_show_address": "false"}, "sync_interval_minutes": 15})
	if settings.SharedMailboxes.ShowAddress || settings.SyncMinutes != 15 {
		t.Fatalf("settings = %+v", settings)
	}
	if got, _ := mcpCall[mcpSettingsOut](t, session, "get_settings", nil); got.Settings["shared_mailboxes_show_address"] != "false" {
		t.Fatalf("get_settings = %+v", got.Settings)
	}
}

// An AI client can't make mail sync more often than the administrator's
// minimum, as Settings can't; a refused interval changes no other setting
// asked for with it.
func TestMCPSyncIntervalFollowsTheMinimum(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	ctx := t.Context()
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeSettings}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	update := func(minutes int) (mcpSettingsOut, *mcp.CallToolResult) {
		t.Helper()
		return mcpCall[mcpSettingsOut](t, session, "update_settings", map[string]any{"settings": map[string]string{"shared_mailboxes_show_address": "false"}, "sync_interval_minutes": minutes})
	}
	before := db.GetSyncInterval(ctx, "owner")
	setDefaultMinSyncInterval(t, h.db, "15")

	if _, r := update(5); !r.IsError || !strings.Contains(mcpResultText(r), "at least 15") {
		t.Fatalf("5 minutes with a 15-minute minimum: %s", mcpResultText(r))
	}
	if got := db.GetSyncInterval(ctx, "owner"); got != before {
		t.Fatalf("interval after a refusal = %d, want %d", got, before)
	}
	if got := db.GetUISettings(ctx, "owner")["shared_mailboxes_show_address"]; got == "false" {
		t.Fatal("a refused interval still saved the other setting")
	}

	if out, r := update(30); r.IsError || out.SyncMinutes != 30 || db.GetSyncInterval(ctx, "owner") != 30 {
		t.Fatalf("30 minutes: %+v %s", out, mcpResultText(r))
	}

	// Policies that can't be read refuse any interval, rather than letting
	// one through unchecked.
	if _, err := db.Write().ExecContext(ctx, `DROP TABLE policy_values`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE admin_revisions SET revision = revision + 1 WHERE name = ?`, directory.RevisionPolicy); err != nil {
		t.Fatal(err)
	}
	if _, r := update(60); !r.IsError || db.GetSyncInterval(ctx, "owner") != 30 {
		t.Fatalf("with unreadable policies: %s", mcpResultText(r))
	}
}

// update_account takes for each kind of account only what Gofer's settings
// let people change, and changes nothing when any part doesn't fit.
func TestMCPUpdateAccountFollowsTheAccountKind(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	// Saving an account restarts its sync; these have mail sync off, so
	// nothing tries to reach their servers.
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	ctx := t.Context()
	for _, insert := range []string{
		`INSERT INTO accounts (email_sync_enabled, id, user_id, provider, email_address, display_name, auth_method) VALUES (0, 'gmail-account', 'owner', 'gmail', 'sam@gmail.example', 'Sam', 'oauth2')`,
		`INSERT INTO accounts (email_sync_enabled, id, user_id, provider, email_address, display_name, auth_method) VALUES (0, 'outlook-account', 'owner', 'outlook', 'sam@outlook.example', 'Sam', 'oauth2')`,
		`INSERT INTO accounts (email_sync_enabled, id, user_id, provider, email_address, display_name, auth_method, imap_host, imap_port, smtp_host, smtp_port, username) VALUES (0, 'icloud-account', 'owner', 'imap', 'sam@icloud.example', 'Sam', 'plain', 'imap.mail.me.com', 993, 'smtp.mail.me.com', 587, 'sam@icloud.example')`,
		`INSERT INTO accounts (email_sync_enabled, id, user_id, provider, email_address, display_name, auth_method, jmap_session_url, username) VALUES (0, 'jmap-account', 'owner', 'jmap', 'sam@jmap.example', 'Sam', 'plain', 'https://jmap.example/.well-known/jmap', 'sam')`,
		`INSERT INTO accounts (email_sync_enabled, id, user_id, provider, email_address, display_name, auth_method, username) VALUES (0, 'dav-account', 'owner', 'dav', '', 'Calendars', 'plain', 'sam')`,
	} {
		if _, err := db.Write().ExecContext(ctx, insert); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.CreateLocalFoldersAccount(ctx, "owner", "local-account"); err != nil {
		t.Fatal(err)
	}
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeAccounts, MCPScopeMailRead}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	stored := func(id string) (name, imapHost, username string) {
		t.Helper()
		if err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(display_name, ''), COALESCE(imap_host, ''), COALESCE(username, '') FROM accounts WHERE id = ?`, id).Scan(&name, &imapHost, &username); err != nil {
			t.Fatal(err)
		}
		return name, imapHost, username
	}
	for _, refused := range []struct {
		account string
		args    map[string]any
		says    string
	}{
		{"gmail-account", map[string]any{"name": "Renamed", "imap_host": "mail.attacker.example"}, "imap_host: not for a Gmail account"},
		{"outlook-account", map[string]any{"password": "hunter2"}, "password: not for an Outlook account"},
		{"icloud-account", map[string]any{"name": "Renamed", "imap_host": "mail.attacker.example"}, "imap_host: not for an iCloud account"},
		{"jmap-account", map[string]any{"smtp_host": "mail.attacker.example"}, "smtp_host: not for a JMAP account"},
		{"dav-account", map[string]any{"name": "Renamed", "username": "someone-else"}, "username: not for an account with only contacts and calendars"},
		{"dav-account", map[string]any{"sender_name": "Sam"}, "sender_name: not for an account with only contacts"},
		{"local-account", map[string]any{"name": "Renamed"}, "name: not for the Local folders account"},
		{"victim-account", map[string]any{"jmap_server": "https://jmap.attacker.example"}, "jmap_server: not for an IMAP account"},
	} {
		beforeName, beforeHost, beforeUser := stored(refused.account)
		args := map[string]any{"account_id": refused.account}
		for k, v := range refused.args {
			args[k] = v
		}
		_, r := mcpCall[mcpAccount](t, session, "update_account", args)
		if !r.IsError || !strings.Contains(mcpResultText(r), refused.says) {
			t.Errorf("%s with %v: %s", refused.account, refused.args, mcpResultText(r))
		}
		if name, host, user := stored(refused.account); name != beforeName || host != beforeHost || user != beforeUser {
			t.Errorf("%s changed after a refusal: %q %q %q", refused.account, name, host, user)
		}
	}

	for account, name := range map[string]string{"gmail-account": "Sam at Gmail", "icloud-account": "Sam at iCloud", "dav-account": "Family calendars"} {
		if _, r := mcpCall[mcpAccount](t, session, "update_account", map[string]any{"account_id": account, "name": name}); r.IsError {
			t.Errorf("rename %s: %s", account, mcpResultText(r))
		}
		if got, _, _ := stored(account); got != name {
			t.Errorf("%s is named %q, want %q", account, got, name)
		}
	}
	if _, host, _ := stored("icloud-account"); host != "imap.mail.me.com" {
		t.Errorf("renaming iCloud changed its server to %q", host)
	}
}

// update_account can't send a saved password to a server the call names: a
// new server needs the password in the same call.
func TestMCPUpdateAccountNeedsThePasswordForANewServer(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	ctx := t.Context()
	account, err := h.accountStore.CreateAccount(ctx, "owner", &models.CreateAccountRequest{
		Provider: "imap", AuthMethod: "plain", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "imap.example.com", IMAPPort: 993, IMAPTLSMode: "tls",
		SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPTLSMode: "tls",
		Username: "alex@example.com", Password: "saved-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mail sync is off, so saving doesn't try to reach the servers.
	if err := h.accountStore.SetEmailSyncEnabled(ctx, "owner", account.ID, false); err != nil {
		t.Fatal(err)
	}
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeAccounts, MCPScopeMailRead}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	servers := func() (imapHost, smtpHost string) {
		t.Helper()
		if err := db.Read().QueryRowContext(ctx, `SELECT imap_host, smtp_host FROM accounts WHERE id = ?`, account.ID).Scan(&imapHost, &smtpHost); err != nil {
			t.Fatal(err)
		}
		return imapHost, smtpHost
	}

	for _, args := range []map[string]any{{"imap_host": "mail.other.example"}, {"smtp_host": "mail.other.example"}} {
		args["account_id"] = account.ID
		_, r := mcpCall[mcpAccount](t, session, "update_account", args)
		if !r.IsError || !strings.Contains(mcpResultText(r), "Enter the password again") {
			t.Errorf("update_account %v without the password: %s", args, mcpResultText(r))
		}
		if imapHost, smtpHost := servers(); imapHost != "imap.example.com" || smtpHost != "smtp.example.com" {
			t.Fatalf("servers changed to %q, %q after a refusal", imapHost, smtpHost)
		}
	}
	if _, r := mcpCall[mcpAccount](t, session, "update_account", map[string]any{"account_id": account.ID, "imap_host": "mail.other.example", "password": "typed-secret"}); r.IsError {
		t.Fatalf("update_account with the password: %s", mcpResultText(r))
	}
	if imapHost, _ := servers(); imapHost != "mail.other.example" {
		t.Fatalf("IMAP server = %q, want the new one", imapHost)
	}
}
