package storage

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func globalLabelTestStore(t *testing.T) *DB {
	t.Helper()
	db, err := New(filepath.Join(t.TempDir(), "global-labels.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().Exec(`
		INSERT INTO users (id,username,username_normalized) VALUES ('alice','alice','alice'),('bob','bob','bob');
		INSERT INTO accounts (id,user_id,provider,email_address) VALUES ('a','alice','imap','a@example.test'),('b','alice','gmail','b@example.test'),('c','bob','imap','c@example.test');
		INSERT INTO folders (id,account_id,name,remote_id,role) VALUES ('af','a','Inbox','INBOX','inbox'),('bf','b','Inbox','INBOX','inbox'),('cf','c','Inbox','INBOX','inbox');
		INSERT INTO messages (id,account_id,subject) VALUES (1,'a','One'),(2,'b','Two'),(3,'c','Three'),(4,'a','Four');
		INSERT INTO message_folder_state (message_id,folder_id) VALUES (1,'af'),(2,'bf'),(3,'cf'),(4,'af');`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestGlobalLabelSchemaMigration(t *testing.T) {
	for _, test := range []struct {
		name             string
		setup            string
		wantLabelLinks   int
		wantCatchAllRows int
	}{
		{
			name: "v165",
			setup: `DROP TABLE message_user_labels; DROP TABLE user_labels; DROP TABLE account_catch_all_domains;
				DROP TABLE account_stale_uidnext;
				DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES (165)`,
		},
		{
			name: "v166",
			setup: `DROP TABLE message_user_labels; DROP TABLE user_labels; DROP TABLE account_catch_all_domains;
				DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES (166)`,
		},
		{
			name: "upstream v167",
			setup: `DROP TABLE message_user_labels; DROP TABLE user_labels;
				INSERT INTO account_catch_all_domains(account_id,domain) VALUES ('a','example.test');
				DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES (167)`,
			wantCatchAllRows: 1,
		},
		{
			name: "tag preview v167",
			setup: `DROP TABLE account_catch_all_domains;
				INSERT INTO user_labels(id,user_id,name,name_key) VALUES ('tag','alice','Travel','travel');
				INSERT INTO message_user_labels(message_id,label_id) VALUES (1,'tag');
				DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES (167)`,
			wantLabelLinks: 1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := globalLabelTestStore(t)
			migrationFixtureSQL(t, db, test.setup)
			if err := db.migrate(); err != nil {
				t.Fatal(err)
			}

			var version int
			if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 168 {
				t.Fatalf("upgraded schema = %d (%v), want 168", version, err)
			}
			if got := countRows(t, db, "SELECT COUNT(*) FROM schema_version WHERE version=167"); got != 1 {
				t.Fatalf("version 167 migration marker count = %d, want 1", got)
			}
			if test.name == "v165" {
				if got := countRows(t, db, "SELECT COUNT(*) FROM schema_version WHERE version=166"); got != 1 {
					t.Fatalf("version 166 migration marker count = %d, want 1", got)
				}
				if got := countRows(t, db, "SELECT COUNT(*) FROM account_stale_uidnext"); got != 0 {
					t.Fatalf("stale UIDNEXT rows = %d, want 0", got)
				}
			}
			migrationFixtureSQL(t, db, `UPDATE schema_version SET applied_at='2000-01-01 00:00:00' WHERE version=168`)
			if err := migrateV167ToV168(db.Write()); err != nil {
				t.Fatal(err)
			}
			if got := countRows(t, db, "SELECT COUNT(*) FROM schema_version WHERE version=168 AND applied_at='2000-01-01 00:00:00'"); got != 1 {
				t.Fatal("repeating the migration rewrote its schema marker")
			}
			if got := countRows(t, db, "SELECT COUNT(*) FROM user_labels WHERE id='tag' AND user_id='alice' AND name='Travel'"); got != test.wantLabelLinks {
				t.Fatalf("preserved tags = %d, want %d", got, test.wantLabelLinks)
			}
			if got := countRows(t, db, "SELECT COUNT(*) FROM message_user_labels WHERE message_id=1 AND label_id='tag'"); got != test.wantLabelLinks {
				t.Fatalf("preserved tag links = %d, want %d", got, test.wantLabelLinks)
			}
			if got := countRows(t, db, "SELECT COUNT(*) FROM account_catch_all_domains WHERE account_id='a' AND domain='example.test'"); got != test.wantCatchAllRows {
				t.Fatalf("preserved catch-all domains = %d, want %d", got, test.wantCatchAllRows)
			}
		})
	}
}

func TestGlobalLabelsMixAccountsAndIsolateOwners(t *testing.T) {
	db := globalLabelTestStore(t)
	ctx := t.Context()
	label, err := db.ApplyUserLabel(ctx, "alice", "", "  Travel plans  ", []int64{1, 2, 2}, true)
	if err != nil || label.AccountID != "" || label.Name != "Travel plans" {
		t.Fatalf("mixed assignment: %+v %v", label, err)
	}
	duplicate, err := db.ApplyUserLabel(ctx, "alice", "", "travel plans", []int64{2}, true)
	if err != nil || duplicate.ID != label.ID {
		t.Fatalf("duplicate global label: %+v %v", duplicate, err)
	}
	bob, err := db.ApplyUserLabel(ctx, "bob", "", "Travel plans", []int64{3}, true)
	if err != nil || bob.ID == label.ID {
		t.Fatalf("cross-owner identity: %+v %v", bob, err)
	}
	if _, err := db.ApplyUserLabel(ctx, "alice", label.ID, "", []int64{3, 4}, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign message was accepted: %v", err)
	}
	if _, err := db.ApplyUserLabel(ctx, "bob", label.ID, "", []int64{3}, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign label was accepted: %v", err)
	}
	if _, err := db.ChangeUserLabelScope(ctx, "alice", label.ID, "c", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign account was accepted: %v", err)
	}
	if _, err := db.AddMessageLabel(ctx, 4, "a", LabelInput{Name: label.Name, ProviderType: LabelProviderKeyword, ProviderID: "Travel"}); err != nil {
		t.Fatal(err)
	}
	scope := models.MailSearchScope{Kind: models.MailSearchAll}
	filter := models.EmailFilters{Tag: label.Name, TagProviderType: models.UserLabelProvider, TagProviderID: label.ID, ByMessage: true}
	page, err := db.GetMailSearchPageForUser(ctx, "alice", scope, 0, 20, filter)
	if err != nil || page.TotalCount != 2 {
		t.Fatalf("exact global search: %+v %v", page, err)
	}
	page, err = db.GetMailSearchPageForUser(ctx, "alice", scope, 0, 20, models.EmailFilters{Tag: label.Name, ByMessage: true})
	if err != nil || page.TotalCount != 3 {
		t.Fatalf("typed tag search: %+v %v", page, err)
	}
	page, err = db.GetMailSearchPageForUser(ctx, "alice", scope, 0, 20, models.EmailFilters{Tag: label.Name, TagProviderType: models.UnifiedAccountLabelFilter, ByMessage: true})
	if err != nil || page.TotalCount != 1 {
		t.Fatalf("unified account tag search: %+v %v", page, err)
	}
	page, err = db.GetMailSearchPageForUser(ctx, "bob", scope, 0, 20, filter)
	if err != nil || page.TotalCount != 0 {
		t.Fatalf("global search crossed owners: %+v %v", page, err)
	}
	if _, err := db.ApplyUserLabel(ctx, "alice", label.ID, "", []int64{1}, false); err != nil {
		t.Fatal(err)
	}
	labels, err := db.GetMessageLabels(ctx, []int64{1, 2, 3, 4, 4})
	if err != nil || len(labels[1]) != 0 || len(labels[2]) != 1 || labels[2][0].ID != label.ID ||
		len(labels[3]) != 1 || labels[3][0].ID != bob.ID || len(labels[4]) != 1 || labels[4][0].ProviderType != LabelProviderKeyword {
		t.Fatalf("label links after removal: %+v %v", labels, err)
	}
	if count := countRows(t, db, "SELECT COUNT(*) FROM label_mutation_queue"); count != 0 {
		t.Fatalf("pure label work queued provider jobs: %d", count)
	}
}

func TestGlobalLabelScopeConversionPreservesEligibleLinks(t *testing.T) {
	db := globalLabelTestStore(t)
	ctx := t.Context()
	legacy, err := db.AddMessageLabel(ctx, 1, "a", LabelInput{Name: "Project", ProviderType: LabelProviderLocal})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.AddMessageLabel(ctx, 2, "b", LabelInput{Name: "project", ProviderType: LabelProviderLocal})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := db.AddMessageLabel(ctx, 3, "c", LabelInput{Name: "Project", ProviderType: LabelProviderLocal})
	if err != nil {
		t.Fatal(err)
	}
	global, err := db.ChangeUserLabelScope(ctx, "alice", legacy.ID, "", true)
	if err != nil || global.AccountID != "" {
		t.Fatalf("promote: %+v %v", global, err)
	}
	labels, err := db.GetMessageLabels(ctx, []int64{1, 2, 3})
	if err != nil || len(labels[1]) != 1 || labels[1][0].ID != global.ID || len(labels[2]) != 1 || labels[2][0].ID != global.ID ||
		len(labels[3]) != 1 || labels[3][0].ID != foreign.ID {
		t.Fatalf("consolidation: %+v %v", labels, err)
	}
	if _, err := db.LabelForScopeChange(ctx, "alice", other.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("consolidated account label survived: %v", err)
	}
	provider, err := db.AddMessageLabel(ctx, 4, "a", LabelInput{Name: global.Name, ProviderType: LabelProviderKeyword, ProviderID: "Project"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ChangeUserLabelScope(ctx, "alice", provider.ID, "", false); !errors.Is(err, ErrUserLabelConflict) {
		t.Fatalf("provider conversion: %v", err)
	}
	if _, err := db.ChangeUserLabelScope(ctx, "alice", global.ID, "a", false); !errors.Is(err, ErrUserLabelConflict) {
		t.Fatalf("provider collision was accepted: %v", err)
	}
	account, err := db.ChangeUserLabelScope(ctx, "alice", global.ID, "b", false)
	if err != nil || account.AccountID != "b" || account.ID != global.ID {
		t.Fatalf("narrow: %+v %v", account, err)
	}
	labels, err = db.GetMessageLabels(ctx, []int64{1, 2, 3, 4})
	if err != nil || len(labels[1]) != 0 || len(labels[2]) != 1 || labels[2][0].ID != global.ID ||
		len(labels[3]) != 1 || labels[3][0].ID != foreign.ID || len(labels[4]) != 1 || labels[4][0].ID != provider.ID {
		t.Fatalf("conversion links: %+v %v", labels, err)
	}
	if _, err := db.ApplyUserLabel(ctx, "alice", account.ID, "", []int64{1, 2}, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("scoped label escaped its account: %v", err)
	}
	if count := countRows(t, db, "SELECT COUNT(*) FROM messages"); count != 4 {
		t.Fatalf("conversion changed message rows: %d", count)
	}
	if count := countRows(t, db, "SELECT COUNT(*) FROM message_folder_state"); count != 4 {
		t.Fatalf("conversion changed folder memberships: %d", count)
	}
}
