package storage

import (
	"fmt"
	"testing"
	"time"
)

// useSharedSchemaBeforeGraphMailboxes restores the exact message table
// and uniqueness constraint used by upstream schema 167.
func useSharedSchemaBeforeGraphMailboxes(t *testing.T, db *DB) {
	t.Helper()
	migrationFixtureSQL(t, db, `DROP INDEX idx_messages_account_internet_msg_id;
 ALTER TABLE messages DROP COLUMN graph_mailbox;
 CREATE UNIQUE INDEX idx_messages_account_internet_msg_id ON messages(account_id,internet_message_id);
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(167)`)
}

func TestOutlookSharedUpgrade(t *testing.T) {
	for _, version := range []int{165, 166, 167, 168} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			ctx := t.Context()
			db := sharedMigrationFixture(t)
			if version < 168 {
				useSharedSchemaBeforeGraphMailboxes(t, db)
			}
			if version < 167 {
				migrationFixtureSQL(t, db, `DROP TABLE account_catch_all_domains; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(166)`)
			} else {
				migrationFixtureSQL(t, db, `INSERT INTO account_catch_all_domains(account_id, domain) VALUES('alice-mail','example.org')`)
			}
			if version == 165 {
				migrationFixtureSQL(t, db, `DROP TABLE account_stale_uidnext; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(165)`)
			} else if err := db.MarkStaleUIDNext(ctx, "alice-mail"); err != nil {
				t.Fatal(err)
			}
			migrationFixtureSQL(t, db, `UPDATE accounts SET provider='outlook' WHERE id='alice-mail'`)
			var personal int64
			if err := db.Read().QueryRow(`SELECT id FROM messages WHERE account_id='alice-mail'`).Scan(&personal); err != nil {
				t.Fatal(err)
			}
			report := migrationCopyReport(t, db)
			if report.SchemaVersion != version {
				t.Fatalf("source version=%d, want %d", report.SchemaVersion, version)
			}
			copyOwner := func(want int) {
				t.Helper()
				dest := migrationCopyDestination(t, "alice")
				if err := copyUserStorageMigrationRows(ctx, db.Path(), dest, report, "alice"); err != nil {
					t.Fatal(err)
				}
				if countMessages(t, dest, "alice-mail") != want || countMessages(t, dest, "bob-mail") != 0 {
					t.Fatal("missing or foreign copied mail")
				}
				var n int
				if err := dest.Read().QueryRow(`SELECT count(*) FROM messages WHERE id=? AND graph_mailbox='' AND subject='alice searchable' AND internet_message_id='<alice@test>'`, personal).Scan(&n); err != nil || n != 1 {
					t.Fatalf("lost original personal message: %v", err)
				}
				if err := dest.Read().QueryRow(`SELECT count(DISTINCT graph_mailbox) FROM messages WHERE internet_message_id='<alice@test>'`).Scan(&n); err != nil || n != want {
					t.Fatalf("copied mailboxes=%d want %d: %v", n, want, err)
				}
			}
			if version < 168 {
				copyOwner(1)
			}
			if err := db.migrate(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := migrateV167ToV168(db.Write()); err != nil {
					t.Fatal(err)
				}
			}
			var domains int
			if err := db.Read().QueryRow(`SELECT count(*) FROM account_catch_all_domains WHERE account_id='alice-mail' AND domain='example.org'`).Scan(&domains); err != nil || (domains == 1) != (version >= 167) {
				t.Fatalf("catch-all domains=%d: %v", domains, err)
			}
			if stale, err := db.HasStaleUIDNext(ctx, "alice-mail"); err != nil || stale != (version >= 166) {
				t.Fatalf("upstream UIDNEXT state=%v: %v", stale, err)
			}
			for _, box := range []string{"sales@example.com", "help@example.com"} {
				if _, err := db.SyncSharedMailboxes(ctx, "alice-mail", []string{box}, false, time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: box, AccountID: "alice-mail", RemoteID: box + "/Inbox", ProviderRemoteID: box + ":f", Name: "Inbox", Role: "custom", SharedMailbox: box, SharedRole: "inbox", Selectable: true}}); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{AccountID: "alice-mail", FolderID: box, ProviderMessageID: box + ":m", InternetMessageID: "<alice@test>", Subject: box}}); err != nil {
						t.Fatal(err)
					}
				}
			}
			report = migrationCopyReport(t, db)
			if report.SchemaVersion != 168 {
				t.Fatalf("upgraded version %d", report.SchemaVersion)
			}
			copyOwner(3)
		})
	}
}

func TestOutlookSharedOriginalMessageIDIsScoped(t *testing.T) {
	db := newContactsTestDB(t)
	seedOutlookSentLocalRow(t, db)
	ctx := t.Context()
	const box = "sales@example.com"
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "sales", AccountID: "acc", RemoteID: box + "/Sent", ProviderRemoteID: box + ":s", Name: "Sent", Role: "custom", SharedMailbox: box, SharedRole: "sent", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{AccountID: "acc", FolderID: "sales", MessageID: "<x@gofer>", FromEmail: box, Subject: "Shared"}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ids, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{
			sentCopy("acc", "sales", box+":m", "<renamed@example.com>", "<x@gofer>"),
			sentCopy("acc", "acc_sent", "m", "<renamed@example.com>", "<x@gofer>"),
		})
		if err != nil || ids["m"] == ids[box+":m"] || countMessages(t, db, "acc") != 2 {
			t.Fatalf("sent rows crossed mailboxes: %v %v", ids, err)
		}
	}
}
