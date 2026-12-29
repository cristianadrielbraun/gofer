package config

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func newAccountStoreTestStore(t *testing.T) (*storage.DB, *AccountStore) {
	t.Helper()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	store, err := NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	return db, store
}

func seedAccountStoreTestUser(t *testing.T, ctx context.Context, db *storage.DB) {
	t.Helper()
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
}

func secureAccountStoreTestRequest(email string) *models.CreateAccountRequest {
	return &models.CreateAccountRequest{
		Provider:     "imap",
		EmailAddress: email,
		DisplayName:  "Secure Mail",
		IMAPHost:     "imap.example.com",
		IMAPPort:     993,
		IMAPTLSMode:  "tls",
		SMTPHost:     "smtp.example.com",
		SMTPPort:     465,
		SMTPTLSMode:  "tls",
		Username:     email,
		Password:     "secret",
		AuthMethod:   "plain",
	}
}

func TestCreateAccountRejectsUnencryptedMailTransport(t *testing.T) {
	tests := []struct {
		name string
		edit func(*models.CreateAccountRequest)
	}{
		{name: "IMAP", edit: func(req *models.CreateAccountRequest) { req.IMAPTLSMode = "none" }},
		{name: "SMTP", edit: func(req *models.CreateAccountRequest) { req.SMTPTLSMode = "none" }},
		{name: "unknown mode", edit: func(req *models.CreateAccountRequest) { req.SMTPTLSMode = "optional" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			db, store := newAccountStoreTestStore(t)
			seedAccountStoreTestUser(t, ctx, db)
			req := secureAccountStoreTestRequest(strings.ToLower(tt.name) + "@example.com")
			tt.edit(req)

			if _, err := store.CreateAccount(ctx, "default", req); err == nil || !strings.Contains(err.Error(), "requires an encrypted connection") {
				t.Fatalf("CreateAccount() error = %v, want TLS requirement", err)
			}
			var accounts int
			if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&accounts); err != nil {
				t.Fatalf("count accounts: %v", err)
			}
			if accounts != 0 {
				t.Fatalf("accounts = %d, want rejected request not persisted", accounts)
			}
		})
	}
}

func TestUpdateAccountRejectsUnencryptedMailTransport(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	account, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("update@example.com"))
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}

	err = store.UpdateAccount(ctx, account.ID, &models.CreateAccountRequest{Provider: "imap", SMTPTLSMode: "none"})
	if err == nil || !strings.Contains(err.Error(), "requires an encrypted connection") {
		t.Fatalf("UpdateAccount() error = %v, want TLS requirement", err)
	}
	var smtpTLSMode string
	if err := db.Read().QueryRowContext(ctx, `SELECT smtp_tls_mode FROM accounts WHERE id = ?`, account.ID).Scan(&smtpTLSMode); err != nil {
		t.Fatalf("query SMTP TLS mode: %v", err)
	}
	if smtpTLSMode != "tls" {
		t.Fatalf("smtp_tls_mode = %q, want existing secure value preserved", smtpTLSMode)
	}
}

func TestGetConfigBlocksStoredUnencryptedMailTransport(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (
			id, user_id, provider, email_address,
			imap_host, imap_port, imap_tls_mode,
			smtp_host, smtp_port, smtp_tls_mode,
			username, auth_method
		) VALUES (
			'unsafe', 'default', 'imap', 'unsafe@example.com',
			'imap.example.com', 143, 'none',
			'smtp.example.com', 25, 'none',
			'unsafe@example.com', 'plain'
		)`); err != nil {
		t.Fatalf("insert unsafe account: %v", err)
	}

	if _, err := store.GetConfig(ctx, "unsafe"); err == nil || !strings.Contains(err.Error(), "requires an encrypted connection") {
		t.Fatalf("GetConfig() error = %v, want TLS requirement", err)
	}
}

func TestAccountStoreAllowsOnlyApprovedPlaintextEndpoint(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	if err := db.AddPlaintextTransportException(ctx, "imap", "mail.test", 1143, "default"); err != nil {
		t.Fatalf("AddPlaintextTransportException() error = %v", err)
	}
	req := secureAccountStoreTestRequest("plaintext@example.com")
	req.IMAPHost = "mail.test"
	req.IMAPPort = 1143
	req.IMAPTLSMode = "plaintext"

	account, err := store.CreateAccount(ctx, "default", req)
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	cfg, err := store.GetConfig(ctx, account.ID)
	if err != nil {
		t.Fatalf("GetConfig() error = %v", err)
	}
	if cfg.IMAPTLSMode != "plaintext" || !cfg.IMAPAllowPlaintext {
		t.Fatalf("IMAP plaintext policy = mode %q allowed %v", cfg.IMAPTLSMode, cfg.IMAPAllowPlaintext)
	}

	if err := db.RemoveServerException(ctx, models.MailSecurityExceptionPlaintextTransport, "imap://mail.test:1143", "default"); err != nil {
		t.Fatalf("RemoveServerException() error = %v", err)
	}
	if _, err := store.GetConfig(ctx, account.ID); err == nil || !strings.Contains(err.Error(), "admin-approved server exception") {
		t.Fatalf("GetConfig() after revoke error = %v, want exception requirement", err)
	}
}

func TestAccountStoreRejectsOAuthOverApprovedPlaintextEndpoint(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	if err := db.AddPlaintextTransportException(ctx, "imap", "mail.test", 1143, "default"); err != nil {
		t.Fatalf("AddPlaintextTransportException() error = %v", err)
	}
	req := secureAccountStoreTestRequest("oauth-plaintext@example.com")
	req.IMAPHost = "mail.test"
	req.IMAPPort = 1143
	req.IMAPTLSMode = "plaintext"
	req.AuthMethod = "oauth2"

	if _, err := store.CreateAccount(ctx, "default", req); err == nil || !strings.Contains(err.Error(), "OAuth authentication is not allowed") {
		t.Fatalf("CreateAccount() error = %v, want OAuth plaintext rejection", err)
	}
}

func TestCreateAccountPurgesPendingDeletingAccount(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	email := "user@gmail.com"
	accountID := generateAccountID(email)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, display_name, is_deleting)
		VALUES (?, 'default', 'gmail', ?, 'Old Gmail', 1)`, accountID, email); err != nil {
		t.Fatalf("insert deleting account: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO folders (id, account_id, remote_id, name)
		VALUES ('old_inbox', ?, 'INBOX', 'Inbox')`, accountID); err != nil {
		t.Fatalf("insert old folder: %v", err)
	}

	account, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider:     "gmail",
		EmailAddress: email,
		DisplayName:  "Fresh Gmail",
		Username:     email,
		AuthMethod:   "oauth2",
	})
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	if account.ID != accountID {
		t.Fatalf("account.ID = %q, want %q", account.ID, accountID)
	}

	var isDeleting int
	var displayName string
	if err := db.Read().QueryRowContext(ctx, `SELECT is_deleting, display_name FROM accounts WHERE id = ?`, accountID).Scan(&isDeleting, &displayName); err != nil {
		t.Fatalf("query account: %v", err)
	}
	if isDeleting != 0 || displayName != "Fresh Gmail" {
		t.Fatalf("account state = deleting %d name %q, want active Fresh Gmail", isDeleting, displayName)
	}

	var folderCount int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE account_id = ?`, accountID).Scan(&folderCount); err != nil {
		t.Fatalf("query folders: %v", err)
	}
	if folderCount != 0 {
		t.Fatalf("folderCount = %d, want old folders purged", folderCount)
	}
}

func TestOutlookAccountCreateAndUpdateClearMailTransportSettings(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	account, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider:     "outlook",
		EmailAddress: "person@outlook.com",
		DisplayName:  "Person Outlook",
		IMAPHost:     "outlook.office365.com",
		IMAPPort:     993,
		IMAPTLSMode:  "tls",
		SMTPHost:     "smtp-mail.outlook.com",
		SMTPPort:     587,
		SMTPTLSMode:  "starttls",
		Username:     "person@outlook.com",
		Password:     "_oauth2_",
		AuthMethod:   "oauth2",
	})
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}

	var imapHost, imapTLS, smtpHost, smtpTLS, username, smtpUsername, authMethod string
	var imapPort, smtpPort int
	if err := db.Read().QueryRowContext(ctx, `
		SELECT imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username, smtp_username, auth_method
		FROM accounts WHERE id = ?`, account.ID,
	).Scan(&imapHost, &imapPort, &imapTLS, &smtpHost, &smtpPort, &smtpTLS, &username, &smtpUsername, &authMethod); err != nil {
		t.Fatalf("query created account: %v", err)
	}
	if imapHost != "" || imapPort != 0 || imapTLS != "" || smtpHost != "" || smtpPort != 0 || smtpTLS != "" || username != "" || smtpUsername != "" || authMethod != "oauth2" {
		t.Fatalf("created Outlook transport fields = imap %q/%d/%q smtp %q/%d/%q user %q smtp_user %q auth %q, want Graph-only fields", imapHost, imapPort, imapTLS, smtpHost, smtpPort, smtpTLS, username, smtpUsername, authMethod)
	}

	if err := store.UpdateAccount(ctx, account.ID, &models.CreateAccountRequest{
		Provider:     "outlook",
		IMAPHost:     "legacy-imap.example.com",
		IMAPPort:     993,
		IMAPTLSMode:  "tls",
		SMTPHost:     "legacy-smtp.example.com",
		SMTPPort:     587,
		SMTPTLSMode:  "starttls",
		Username:     "legacy-user",
		SmtpUsername: "legacy-smtp-user",
		AuthMethod:   "plain",
	}); err != nil {
		t.Fatalf("UpdateAccount() error = %v", err)
	}
	if err := db.Read().QueryRowContext(ctx, `
		SELECT imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username, smtp_username, auth_method
		FROM accounts WHERE id = ?`, account.ID,
	).Scan(&imapHost, &imapPort, &imapTLS, &smtpHost, &smtpPort, &smtpTLS, &username, &smtpUsername, &authMethod); err != nil {
		t.Fatalf("query updated account: %v", err)
	}
	if imapHost != "" || imapPort != 0 || imapTLS != "" || smtpHost != "" || smtpPort != 0 || smtpTLS != "" || username != "" || smtpUsername != "" || authMethod != "oauth2" {
		t.Fatalf("updated Outlook transport fields = imap %q/%d/%q smtp %q/%d/%q user %q smtp_user %q auth %q, want Graph-only fields", imapHost, imapPort, imapTLS, smtpHost, smtpPort, smtpTLS, username, smtpUsername, authMethod)
	}
}

func TestGetAccountByIDIgnoresDeletingAccount(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, is_deleting)
		VALUES ('acc_deleting', 'default', 'gmail', 'user@gmail.com', 1)`); err != nil {
		t.Fatalf("insert deleting account: %v", err)
	}

	account, err := store.GetAccountByID(ctx, "acc_deleting")
	if err != nil {
		t.Fatalf("GetAccountByID() error = %v", err)
	}
	if account != nil {
		t.Fatalf("GetAccountByID() = %#v, want nil for deleting account", account)
	}
}

func TestCalendarSyncConfigTracksSelectedSources(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address)
		VALUES ('calendar-account', 'default', 'gmail', 'calendar@example.com');
		INSERT INTO calendar_sources (id, user_id, account_id, provider, remote_id, name)
		VALUES ('calendar-source', 'default', 'calendar-account', 'gmail', 'primary', 'Primary')`); err != nil {
		t.Fatalf("insert calendar source: %v", err)
	}

	cfg, err := store.GetCalendarSyncConfig(ctx, "default", "calendar-account")
	if err != nil {
		t.Fatalf("GetCalendarSyncConfig() error = %v", err)
	}
	if !cfg.Enabled || cfg.SourceCount != 1 || cfg.SelectedSourceCount != 1 {
		t.Fatalf("calendar config = %#v, want one selected source", cfg)
	}

	if err := store.SetCalendarSyncEnabled(ctx, "default", "calendar-account", false); err != nil {
		t.Fatalf("SetCalendarSyncEnabled(false) error = %v", err)
	}
	cfg, err = store.GetCalendarSyncConfig(ctx, "default", "calendar-account")
	if err != nil {
		t.Fatalf("GetCalendarSyncConfig() after disable error = %v", err)
	}
	if cfg.Enabled || cfg.SourceCount != 1 || cfg.SelectedSourceCount != 0 {
		t.Fatalf("calendar config after disable = %#v, want no selected sources", cfg)
	}
}

func TestGetAccountByIDForUserScopesByUserAndDeletingState(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users (id, username, username_normalized, name) VALUES ('other', 'other', 'other', 'Other')`); err != nil {
		t.Fatalf("insert other user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, email_address, is_deleting)
		VALUES ('owned', 'default', 'owned@example.com', 0),
		       ('foreign', 'other', 'foreign@example.com', 0),
		       ('deleting', 'default', 'deleting@example.com', 1)`); err != nil {
		t.Fatalf("insert accounts: %v", err)
	}

	tests := []struct {
		name      string
		userID    string
		accountID string
		want      bool
	}{
		{name: "owned", userID: "default", accountID: "owned", want: true},
		{name: "other user", userID: "default", accountID: "foreign", want: false},
		{name: "deleting", userID: "default", accountID: "deleting", want: false},
		{name: "missing", userID: "default", accountID: "missing", want: false},
		{name: "blank user", userID: "", accountID: "owned", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account, err := store.GetAccountByIDForUser(ctx, tt.userID, tt.accountID)
			if err != nil {
				t.Fatalf("GetAccountByIDForUser() error = %v", err)
			}
			got := account != nil
			if got != tt.want {
				t.Fatalf("GetAccountByIDForUser() found = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDeleteAccountOnlyDeletesMarkedDeletingRows(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address)
		VALUES ('acc_active', 'default', 'gmail', 'user@gmail.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	if err := store.DeleteAccount(ctx, "acc_active"); err != nil {
		t.Fatalf("DeleteAccount(active) error = %v", err)
	}
	var count int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = 'acc_active'`).Scan(&count); err != nil {
		t.Fatalf("query active account: %v", err)
	}
	if count != 1 {
		t.Fatalf("active account count = %d, want 1", count)
	}

	if err := store.MarkAccountDeleting(ctx, "acc_active"); err != nil {
		t.Fatalf("MarkAccountDeleting() error = %v", err)
	}
	if err := store.DeleteAccount(ctx, "acc_active"); err != nil {
		t.Fatalf("DeleteAccount(deleting) error = %v", err)
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = 'acc_active'`).Scan(&count); err != nil {
		t.Fatalf("query deleted account: %v", err)
	}
	if count != 0 {
		t.Fatalf("deleted account count = %d, want 0", count)
	}
}

func TestAccountDeletionStatusIsScopedAndTracksCompletion(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO users (id, username, username_normalized, name) VALUES ('other', 'other', 'other', 'Other');
		INSERT INTO accounts (id, user_id, provider, email_address)
		VALUES ('acc_delete', 'default', 'outlook', 'user@outlook.com')`); err != nil {
		t.Fatalf("seed account: %v", err)
	}

	status, err := store.AccountDeletionStatus(ctx, "default", "acc_delete")
	if err != nil || status != "active" {
		t.Fatalf("active status = %q, %v; want active", status, err)
	}
	status, err = store.AccountDeletionStatus(ctx, "other", "acc_delete")
	if err != nil || status != "deleted" {
		t.Fatalf("foreign status = %q, %v; want deleted", status, err)
	}
	if err := store.MarkAccountDeleting(ctx, "acc_delete"); err != nil {
		t.Fatalf("MarkAccountDeleting() error = %v", err)
	}
	status, err = store.AccountDeletionStatus(ctx, "default", "acc_delete")
	if err != nil || status != "deleting" {
		t.Fatalf("deleting status = %q, %v; want deleting", status, err)
	}
	if err := store.DeleteAccount(ctx, "acc_delete"); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}
	status, err = store.AccountDeletionStatus(ctx, "default", "acc_delete")
	if err != nil || status != "deleted" {
		t.Fatalf("completed status = %q, %v; want deleted", status, err)
	}
}

func TestDeleteAccountCleansAccountDataExplicitly(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	const accountID = "acc_delete"
	statements := []string{
		`INSERT INTO accounts (id, user_id, provider, email_address, is_deleting)
		 VALUES ('acc_delete', 'default', 'gmail', 'delete@example.com', 1)`,
		`INSERT INTO folders (id, account_id, remote_id, name)
		 VALUES ('acc_delete_inbox', 'acc_delete', 'INBOX', 'Inbox')`,
		`INSERT INTO messages (id, account_id, internet_message_id, subject, thread_id)
		 VALUES (1001, 'acc_delete', '<root@example.com>', 'Root', 'thread-delete')`,
		`INSERT INTO messages (id, account_id, internet_message_id, subject, thread_id, thread_parent_id)
		 VALUES (1002, 'acc_delete', '<child@example.com>', 'Child', 'thread-delete', 1001)`,
		`INSERT INTO threads (id, account_id, subject, normalized_subject, root_message_id)
		 VALUES ('thread-delete', 'acc_delete', 'Root', 'root', 1001)`,
		`INSERT INTO folder_thread_state (folder_id, thread_key, head_message_id, account_id)
		 VALUES ('acc_delete_inbox', 'thread-delete', 1002, 'acc_delete')`,
		`INSERT INTO message_folder_state (message_id, folder_id, remote_uid)
		 VALUES (1001, 'acc_delete_inbox', 1), (1002, 'acc_delete_inbox', 2)`,
		`INSERT INTO labels (id, account_id, name, provider_type)
		 VALUES ('acc_delete_label', 'acc_delete', 'Important', 'gmail')`,
		`INSERT INTO message_labels (message_id, label_id)
		 VALUES (1001, 'acc_delete_label')`,
		`INSERT INTO label_sync_state (account_id, provider_type, scope)
		 VALUES ('acc_delete', 'gmail', 'labels')`,
		`INSERT INTO label_mutation_queue (account_id, message_id, provider_type, operation, label_name)
		 VALUES ('acc_delete', 1001, 'gmail', 'add', 'Important')`,
		`INSERT INTO message_mutations (id, account_id, message_id, provider_type, kind, target_value)
		 VALUES ('mutation-delete', 'acc_delete', 1001, 'gmail', 'read', 1)`,
		`INSERT INTO sync_state (account_id, folder_id)
		 VALUES ('acc_delete', 'acc_delete_inbox')`,
		`CREATE TABLE IF NOT EXISTS gmail_watch_state (
			account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			topic_name TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO gmail_watch_state (account_id, topic_name)
		 VALUES ('acc_delete', 'topic')`,
		`INSERT INTO gmail_poll_state (account_id, profile_history_id)
		 VALUES ('acc_delete', 'history')`,
		`INSERT INTO message_recipients (message_id, kind, email)
		 VALUES (1001, 'to', 'to@example.com')`,
		`INSERT INTO attachments (message_id, filename, storage_path)
		 VALUES (1001, 'a.txt', '/tmp/a.txt')`,
		`INSERT INTO message_references (message_id, referenced_message_id, ordinal)
		 VALUES (1002, '<root@example.com>', 0)`,
		`INSERT INTO unresolved_references (account_id, referenced_message_id, child_message_id, ordinal)
		 VALUES ('acc_delete', '<missing@example.com>', 1002, 0)`,
		`INSERT INTO remote_content_messages (message_id)
		 VALUES (1001)`,
		`INSERT INTO outgoing_sends (
			id, account_id, message_id, draft_id, transport, envelope_from,
			envelope_recipients, mime_data, message_json, send_after, is_scheduled
		) VALUES (
			'outgoing-delete', 'acc_delete', 1001, '<root@example.com>', 'smtp', 'owner@example.com',
			'["to@example.com"]', X'00', '{}', CURRENT_TIMESTAMP, 1
		)`,
		`INSERT INTO message_search(rowid, account_id, thread_key, subject, sender, recipients, snippet, body, attachment_names)
		 VALUES (1001, 'acc_delete', 'thread-delete', 'Root', 'sender', 'recipient', 'snippet', 'body', 'a.txt')`,
		`CREATE TABLE IF NOT EXISTS message_search_docs (
			message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
			account_id TEXT NOT NULL,
			subject TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO message_search_docs (message_id, account_id, subject)
		 VALUES (1001, 'acc_delete', 'Root')`,
		`INSERT INTO account_contact_sync_configs (account_id, user_id, provider)
		 VALUES ('acc_delete', 'default', 'gmail')`,
		`INSERT INTO account_contact_address_books (account_id, user_id, id, url)
		 VALUES ('acc_delete', 'default', 'book-delete', 'https://contacts.example/book')`,
		`INSERT INTO contact_profiles (id, user_id, display_name)
		 VALUES ('profile-delete', 'default', 'Delete Profile')`,
		`INSERT INTO contact_cards (id, user_id, profile_id, kind, provider, account_id, remote_id)
		 VALUES ('card-delete', 'default', 'profile-delete', 'provider', 'gmail', 'acc_delete', 'remote-card')`,
		`INSERT INTO contact_fields (id, user_id, profile_id, card_id, kind, value)
		 VALUES ('field-delete', 'default', 'profile-delete', 'card-delete', 'email', 'delete@example.com')`,
		`INSERT INTO contact_groups (id, user_id, provider, account_id, remote_id, name)
		 VALUES ('group-delete', 'default', 'gmail', 'acc_delete', 'remote-group', 'Group')`,
		`INSERT INTO contact_card_groups (card_id, group_id, user_id)
		 VALUES ('card-delete', 'group-delete', 'default')`,
		`INSERT INTO contact_sync_memberships (id, user_id, profile_id, account_id)
		 VALUES ('membership-delete', 'default', 'profile-delete', 'acc_delete')`,
		`INSERT INTO contact_conflicts (id, user_id, profile_id, account_id)
		 VALUES ('conflict-delete', 'default', 'profile-delete', 'acc_delete')`,
	}
	for _, stmt := range statements {
		if _, err := db.Write().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed statement failed: %v\n%s", err, stmt)
		}
	}

	progress := make(map[string]int64)
	if err := store.DeleteAccountWithProgress(ctx, accountID, func(p AccountDeletionProgress) {
		progress[p.Step] += p.RowsAffected
	}); err != nil {
		t.Fatalf("DeleteAccountWithProgress() error = %v", err)
	}

	for _, check := range []struct {
		name  string
		query string
	}{
		{"accounts", `SELECT COUNT(*) FROM accounts WHERE id = 'acc_delete'`},
		{"folders", `SELECT COUNT(*) FROM folders WHERE account_id = 'acc_delete'`},
		{"messages", `SELECT COUNT(*) FROM messages WHERE account_id = 'acc_delete'`},
		{"message_folder_state", `SELECT COUNT(*) FROM message_folder_state WHERE folder_id = 'acc_delete_inbox'`},
		{"labels", `SELECT COUNT(*) FROM labels WHERE account_id = 'acc_delete'`},
		{"message_labels", `SELECT COUNT(*) FROM message_labels WHERE label_id = 'acc_delete_label'`},
		{"label_sync_state", `SELECT COUNT(*) FROM label_sync_state WHERE account_id = 'acc_delete'`},
		{"label_mutation_queue", `SELECT COUNT(*) FROM label_mutation_queue WHERE account_id = 'acc_delete'`},
		{"message_mutations", `SELECT COUNT(*) FROM message_mutations WHERE account_id = 'acc_delete'`},
		{"sync_state", `SELECT COUNT(*) FROM sync_state WHERE account_id = 'acc_delete'`},
		{"gmail_watch_state", `SELECT COUNT(*) FROM gmail_watch_state WHERE account_id = 'acc_delete'`},
		{"gmail_poll_state", `SELECT COUNT(*) FROM gmail_poll_state WHERE account_id = 'acc_delete'`},
		{"message_search", `SELECT COUNT(*) FROM message_search WHERE account_id = 'acc_delete'`},
		{"message_search_docs", `SELECT COUNT(*) FROM message_search_docs WHERE account_id = 'acc_delete'`},
		{"account_contact_sync_configs", `SELECT COUNT(*) FROM account_contact_sync_configs WHERE account_id = 'acc_delete'`},
		{"account_contact_address_books", `SELECT COUNT(*) FROM account_contact_address_books WHERE account_id = 'acc_delete'`},
		{"contact_sync_memberships", `SELECT COUNT(*) FROM contact_sync_memberships WHERE account_id = 'acc_delete'`},
		{"contact_cards", `SELECT COUNT(*) FROM contact_cards WHERE account_id = 'acc_delete'`},
		{"contact_groups", `SELECT COUNT(*) FROM contact_groups WHERE account_id = 'acc_delete'`},
		{"contact_conflicts", `SELECT COUNT(*) FROM contact_conflicts WHERE account_id = 'acc_delete'`},
	} {
		var count int
		if err := db.Read().QueryRowContext(ctx, check.query).Scan(&count); err != nil {
			t.Fatalf("query %s: %v", check.name, err)
		}
		if count != 0 {
			t.Fatalf("%s count = %d, want 0", check.name, count)
		}
	}
	for _, step := range []string{"delete message folder state by folder", "delete messages", "delete contact cards", "delete account"} {
		if progress[step] == 0 {
			t.Fatalf("progress[%q] = 0, want row deletion progress", step)
		}
	}
}

func TestListDeletingAccountIDs(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, is_deleting, updated_at)
		VALUES
			('acc_active', 'default', 'imap', 'active@example.com', 0, '2026-01-02 00:00:00'),
			('acc_deleting_b', 'default', 'gmail', 'b@example.com', 1, '2026-01-03 00:00:00'),
			('acc_deleting_a', 'default', 'gmail', 'a@example.com', 1, '2026-01-01 00:00:00')`); err != nil {
		t.Fatalf("insert accounts: %v", err)
	}

	ids, err := store.ListDeletingAccountIDs(ctx)
	if err != nil {
		t.Fatalf("ListDeletingAccountIDs() error = %v", err)
	}
	want := []string{"acc_deleting_a", "acc_deleting_b"}
	if len(ids) != len(want) {
		t.Fatalf("ids = %#v, want %#v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids = %#v, want %#v", ids, want)
		}
	}
}

// Connecting a mailbox that is already connected reports it as such, rather
// than surfacing the database's duplicate-key error.
func TestCreateAccountReportsAnAlreadyConnectedMailbox(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	if _, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("lena@example.com")); err != nil {
		t.Fatalf("first CreateAccount() error = %v", err)
	}
	_, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("lena@example.com"))
	if !errors.Is(err, ErrMailboxExists) {
		t.Fatalf("second CreateAccount() error = %v, want ErrMailboxExists", err)
	}
}

func TestJMAPAccountKeepsSessionURLAndPasswordWithoutMailTransports(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	account, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider:       "jmap",
		EmailAddress:   "robin@example.test",
		DisplayName:    "Robin Vale",
		JMAPSessionURL: " https://mail.example.test/.well-known/jmap ",
		IMAPHost:       "imap.example.test",
		SMTPHost:       "smtp.example.test",
		Username:       "robin@example.test",
		Password:       "first-secret",
		SmtpUsername:   "robin-smtp",
		SmtpPassword:   "smtp-secret",
	})
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}

	cfg, err := store.GetConfig(ctx, account.ID)
	if err != nil {
		t.Fatalf("GetConfig() error = %v", err)
	}
	if cfg.Provider != "jmap" || cfg.JMAPSessionURL != "https://mail.example.test/.well-known/jmap" || cfg.Username != "robin@example.test" || cfg.AuthMethod != "plain" {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.IMAPHost != "" || cfg.IMAPPort != 0 || cfg.SMTPHost != "" || cfg.SMTPPort != 0 || cfg.SmtpUsername != "" {
		t.Fatalf("JMAP account kept mail transport settings: %+v", cfg)
	}
	if password, err := store.DecryptPassword(ctx, account.ID); err != nil || password != "first-secret" {
		t.Fatalf("DecryptPassword() = %q, %v", password, err)
	}
	if smtpPassword, err := store.DecryptSmtpPassword(ctx, account.ID); err != nil || smtpPassword != "" {
		t.Fatalf("JMAP account SMTP password = %q, %v; want none", smtpPassword, err)
	}

	if err := store.UpdateAccount(ctx, account.ID, &models.CreateAccountRequest{
		Provider:       "jmap",
		JMAPSessionURL: "http://192.168.1.20:8080/.well-known/jmap",
		Password:       "second-secret",
	}); err != nil {
		t.Fatalf("UpdateAccount() error = %v", err)
	}
	data, err := store.GetEditData(ctx, account.ID)
	if err != nil {
		t.Fatalf("GetEditData() error = %v", err)
	}
	if data.JMAPSessionURL != "http://192.168.1.20:8080/.well-known/jmap" || data.Username != "robin@example.test" {
		t.Fatalf("edit data = url %q user %q", data.JMAPSessionURL, data.Username)
	}
	if password, err := store.DecryptPassword(ctx, account.ID); err != nil || password != "second-secret" {
		t.Fatalf("DecryptPassword() after update = %q, %v", password, err)
	}
}

func TestJMAPAccountRejectsInvalidSessionURLs(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	for _, sessionURL := range []string{
		"",
		"mail.example.test/.well-known/jmap",
		"ftp://mail.example.test/jmap",
		"https:///jmap",
		"https://robin:secret@mail.example.test/.well-known/jmap",
	} {
		_, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
			Provider:       "jmap",
			EmailAddress:   "robin@example.test",
			JMAPSessionURL: sessionURL,
			Username:       "robin@example.test",
			Password:       "secret",
		})
		if err == nil || !strings.Contains(err.Error(), "JMAP session URL") {
			t.Errorf("session URL %q: err = %v, want a JMAP session URL error", sessionURL, err)
		}
	}
}

func TestNonJMAPAccountDropsSessionURL(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	req := secureAccountStoreTestRequest("sam@example.test")
	req.JMAPSessionURL = "https://mail.example.test/.well-known/jmap"
	account, err := store.CreateAccount(ctx, "default", req)
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	var sessionURL string
	if err := db.Read().QueryRowContext(ctx, `SELECT jmap_session_url FROM accounts WHERE id = ?`, account.ID).Scan(&sessionURL); err != nil || sessionURL != "" {
		t.Fatalf("IMAP account session URL = %q, %v", sessionURL, err)
	}
}

func TestJMAPAccountConfigReadsExceptionsForTheSessionServer(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	account, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider:       "jmap",
		EmailAddress:   "robin@example.test",
		JMAPSessionURL: "http://192.168.1.20:8080/.well-known/jmap",
		Username:       "robin@example.test",
		Password:       "secret",
	})
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	cfg, err := store.GetConfig(ctx, account.ID)
	if err != nil || cfg.JMAPAllowPlaintext || cfg.JMAPAllowPrivate {
		t.Fatalf("without exceptions: plaintext %v private %v err %v", cfg.JMAPAllowPlaintext, cfg.JMAPAllowPrivate, err)
	}

	// Exceptions for another port or protocol approve nothing.
	if err := db.AddPlaintextTransportException(ctx, "http", "192.168.1.20", 8081, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(ctx, "https", "192.168.1.20", 8080, "admin"); err != nil {
		t.Fatal(err)
	}
	if cfg, err = store.GetConfig(ctx, account.ID); err != nil || cfg.JMAPAllowPlaintext || cfg.JMAPAllowPrivate {
		t.Fatalf("with unrelated exceptions: plaintext %v private %v err %v", cfg.JMAPAllowPlaintext, cfg.JMAPAllowPrivate, err)
	}

	if err := db.AddPlaintextTransportException(ctx, "http", "192.168.1.20", 8080, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(ctx, "http", "192.168.1.20", 8080, "admin"); err != nil {
		t.Fatal(err)
	}
	if cfg, err = store.GetConfig(ctx, account.ID); err != nil || !cfg.JMAPAllowPlaintext || !cfg.JMAPAllowPrivate {
		t.Fatalf("with exceptions: plaintext %v private %v err %v", cfg.JMAPAllowPlaintext, cfg.JMAPAllowPrivate, err)
	}
}

// Gmail's servers are named by Gofer, so they need no exception when a
// resolver on the Gofer server answers with a reserved address for them. The
// same host typed into an IMAP account still does.
func TestGmailAccountConfigApprovesGmailsOwnServers(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	gmail, err := store.CreateAccount(ctx, "default", providers.GmailAccountRequest("lena@example.com", "Lena", "google-subject-1"))
	if err != nil {
		t.Fatalf("CreateAccount(gmail) error = %v", err)
	}
	cfg, err := store.GetConfig(ctx, gmail.ID)
	if err != nil || !cfg.IMAPAllowPrivate || !cfg.SMTPAllowPrivate {
		t.Fatalf("Gmail account: IMAP private %v SMTP private %v err %v, want both approved", cfg.IMAPAllowPrivate, cfg.SMTPAllowPrivate, err)
	}

	typed, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider: "imap", EmailAddress: "robin@example.com", Username: "robin@example.com", Password: "secret",
		IMAPHost: providers.GmailIMAPHost, IMAPPort: providers.GmailIMAPPort, IMAPTLSMode: "tls",
		SMTPHost: providers.GmailSMTPHost, SMTPPort: providers.GmailSMTPPort, SMTPTLSMode: "tls",
	})
	if err != nil {
		t.Fatalf("CreateAccount(imap) error = %v", err)
	}
	if cfg, err = store.GetConfig(ctx, typed.ID); err != nil || cfg.IMAPAllowPrivate || cfg.SMTPAllowPrivate {
		t.Fatalf("IMAP account: IMAP private %v SMTP private %v err %v, want neither approved", cfg.IMAPAllowPrivate, cfg.SMTPAllowPrivate, err)
	}
}

// A new account goes after the ones the owner already put in order.
func TestCreateAccountGoesLast(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	var ids []string
	for _, email := range []string{"zoe@example.com", "adam@example.com"} {
		account, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest(email))
		if err != nil {
			t.Fatalf("CreateAccount(%s) error = %v", email, err)
		}
		ids = append(ids, account.ID)
	}
	if err := db.SetAccountOrder(ctx, "default", []string{ids[1], ids[0]}); err != nil {
		t.Fatal(err)
	}
	added, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("bea@example.com"))
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	accounts, err := db.GetAccounts(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, account := range accounts {
		got = append(got, account.ID)
	}
	if want := []string{ids[1], ids[0], added.ID}; !slices.Equal(got, want) {
		t.Fatalf("accounts = %v, want %v", got, want)
	}
}

func TestUpdateAccountNeedsPasswordForNewServer(t *testing.T) {
	tests := []struct {
		name string
		// separate gives the account a sending login of its own.
		separate bool
		req      models.CreateAccountRequest
		wantErr  error
	}{
		{name: "new IMAP server", req: models.CreateAccountRequest{Provider: "imap", IMAPHost: "imap.other.example"}, wantErr: ErrPasswordForNewServer},
		{name: "new SMTP server", req: models.CreateAccountRequest{Provider: "imap", SMTPHost: "smtp.other.example"}, wantErr: ErrPasswordForNewServer},
		{name: "new SMTP server with its own login", separate: true, req: models.CreateAccountRequest{Provider: "imap", SMTPHost: "smtp.other.example", Password: "secret"}, wantErr: ErrPasswordForNewServer},
		{name: "new IMAP server with the password", req: models.CreateAccountRequest{Provider: "imap", IMAPHost: "imap.other.example", Password: "secret"}},
		{name: "new SMTP server with the password", req: models.CreateAccountRequest{Provider: "imap", SMTPHost: "smtp.other.example", Password: "secret"}},
		{name: "new SMTP server with its own password", separate: true, req: models.CreateAccountRequest{Provider: "imap", SMTPHost: "smtp.other.example", SmtpPassword: "sending secret"}},
		{name: "same servers in other case", req: models.CreateAccountRequest{Provider: "imap", IMAPHost: "IMAP.example.com.", SMTPHost: " smtp.EXAMPLE.com"}},
		{name: "other port and login", req: models.CreateAccountRequest{Provider: "imap", IMAPHost: "imap.example.com", IMAPPort: 143, IMAPTLSMode: "starttls", Username: "alex.other@example.com"}},
		{name: "name only", req: models.CreateAccountRequest{DisplayName: "Alex at work"}},
		{name: "new servers with no type named", req: models.CreateAccountRequest{IMAPHost: "imap.other.example"}, wantErr: ErrPasswordForNewServer},
		// Another type can't be used to get past the check.
		{name: "new servers as a CardDAV account", req: models.CreateAccountRequest{Provider: "dav", IMAPHost: "imap.other.example", SMTPHost: "smtp.other.example"}, wantErr: ErrAccountTypeFixed},
		{name: "as a CardDAV account", req: models.CreateAccountRequest{Provider: "dav"}, wantErr: ErrAccountTypeFixed},
		{name: "as a JMAP account", req: models.CreateAccountRequest{Provider: "jmap", JMAPSessionURL: "https://imap.example.com/jmap", Password: "secret"}, wantErr: ErrAccountTypeFixed},
		{name: "as a Gmail account", req: models.CreateAccountRequest{Provider: "gmail", AuthMethod: "oauth2"}, wantErr: ErrAccountTypeFixed},
		{name: "as an Outlook account", req: models.CreateAccountRequest{Provider: "outlook", AuthMethod: "oauth2"}, wantErr: ErrAccountTypeFixed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			db, store := newAccountStoreTestStore(t)
			seedAccountStoreTestUser(t, ctx, db)
			create := secureAccountStoreTestRequest("alex@example.com")
			if tt.separate {
				create.SmtpUsername, create.SmtpPassword = "alex.sending@example.com", "sending secret"
			}
			account, err := store.CreateAccount(ctx, "default", create)
			if err != nil {
				t.Fatalf("CreateAccount() error = %v", err)
			}
			req := tt.req

			err = store.UpdateAccount(ctx, account.ID, &req)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("UpdateAccount() error = %v, want %v", err, tt.wantErr)
			}
			var provider, imapHost, smtpHost string
			if err := db.Read().QueryRowContext(ctx, `SELECT provider, imap_host, smtp_host FROM accounts WHERE id = ?`, account.ID).Scan(&provider, &imapHost, &smtpHost); err != nil {
				t.Fatalf("query servers: %v", err)
			}
			if provider != "imap" {
				t.Fatalf("type = %q, want it unchanged", provider)
			}
			if tt.wantErr != nil && (imapHost != "imap.example.com" || smtpHost != "smtp.example.com") {
				t.Fatalf("servers = %q, %q after a refused change, want the saved ones", imapHost, smtpHost)
			}
		})
	}
}

// An account with only contacts or calendars has no mail servers, and an edit
// can't give it any that its saved password would then go to.
func TestUpdateDAVAccountNeedsPasswordForNewServer(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	account, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider: "dav", DisplayName: "Home server", Username: "robin", Password: "secret", AuthMethod: "plain",
	})
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	if err := store.UpdateAccount(ctx, account.ID, &models.CreateAccountRequest{Provider: "dav", IMAPHost: "imap.other.example"}); !errors.Is(err, ErrPasswordForNewServer) {
		t.Fatalf("UpdateAccount(mail server) error = %v, want %v", err, ErrPasswordForNewServer)
	}
	if err := store.UpdateAccount(ctx, account.ID, &models.CreateAccountRequest{Provider: "dav", DisplayName: "Attic server", Username: "robin"}); err != nil {
		t.Fatalf("UpdateAccount(name) error = %v", err)
	}
}

// A Gmail account from before Gofer had a type for it becomes one when it is
// reconnected.
func TestReconnectingTurnsAnOldGmailAccountIntoOne(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	account, err := store.CreateAccount(ctx, "default", providers.GmailAccountRequest("alex@gmail.com", "Alex", ""))
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider = 'imap' WHERE id = ?`, account.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount(ctx, account.ID, providers.GmailAccountRequest("alex@gmail.com", "Alex", "1234")); err != nil {
		t.Fatalf("UpdateAccount() error = %v", err)
	}
	var provider string
	if err := db.Read().QueryRowContext(ctx, `SELECT provider FROM accounts WHERE id = ?`, account.ID).Scan(&provider); err != nil || provider != "gmail" {
		t.Fatalf("type = %q, %v, want gmail", provider, err)
	}
}

func TestUpdateJMAPAccountNeedsPasswordForNewServer(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	account, err := store.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider: "jmap", EmailAddress: "robin@example.test", DisplayName: "Robin", Username: "robin@example.test",
		JMAPSessionURL: "https://mail.example.test/.well-known/jmap", Password: "secret", AuthMethod: "plain",
	})
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}

	moved := &models.CreateAccountRequest{Provider: "jmap", EmailAddress: "robin@example.test", JMAPSessionURL: "https://jmap.other.example/.well-known/jmap"}
	if err := store.UpdateAccount(ctx, account.ID, moved); !errors.Is(err, ErrPasswordForNewServer) {
		t.Fatalf("UpdateAccount(new server) error = %v, want %v", err, ErrPasswordForNewServer)
	}
	samePath := &models.CreateAccountRequest{Provider: "jmap", EmailAddress: "robin@example.test", JMAPSessionURL: "https://mail.example.test:8443/jmap/session"}
	if err := store.UpdateAccount(ctx, account.ID, samePath); err != nil {
		t.Fatalf("UpdateAccount(same server) error = %v", err)
	}
	moved.Password = "secret"
	if err := store.UpdateAccount(ctx, account.ID, moved); err != nil {
		t.Fatalf("UpdateAccount(new server with the password) error = %v", err)
	}
}

func TestUpdateOAuthAccountKeepsItsServers(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	account, err := store.CreateAccount(ctx, "default", providers.GmailAccountRequest("alex@gmail.com", "Alex", "1234"))
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}

	err = store.UpdateAccount(ctx, account.ID, &models.CreateAccountRequest{Provider: "gmail", IMAPHost: "imap.other.example", Password: "_oauth2_"})
	if !errors.Is(err, ErrOAuthServersFixed) {
		t.Fatalf("UpdateAccount() error = %v, want %v", err, ErrOAuthServersFixed)
	}
	if err := store.UpdateAccount(ctx, account.ID, &models.CreateAccountRequest{Provider: "gmail", IMAPHost: providers.GmailIMAPHost, DisplayName: "Alex G"}); err != nil {
		t.Fatalf("UpdateAccount(same server) error = %v", err)
	}
}
