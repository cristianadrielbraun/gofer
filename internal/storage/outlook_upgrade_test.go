package storage

import (
	"fmt"
	"testing"
	"time"
)

// useSharedSchemaBeforeGraphMailboxes restores the exact message table
// and uniqueness constraint used by upstream schema 171.
func useSharedSchemaBeforeGraphMailboxes(t *testing.T, db *DB) {
	t.Helper()
	migrationFixtureSQL(t, db, `DROP INDEX idx_messages_account_internet_msg_id;
 ALTER TABLE messages DROP COLUMN graph_mailbox;
 CREATE UNIQUE INDEX idx_messages_account_internet_msg_id ON messages(account_id,internet_message_id);
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(171)`)
}

func TestOutlookSharedUpgrade(t *testing.T) {
	for _, version := range []int{169, 170, 171, 172} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			ctx := t.Context()
			db := sharedMigrationFixture(t)
			if version < 172 {
				useSharedSchemaBeforeGraphMailboxes(t, db)
			}
			if version < 171 {
				migrationFixtureSQL(t, db, `DROP TABLE opened_messages; ALTER TABLE accounts DROP COLUMN keep_opened; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(170)`)
			} else {
				migrationFixtureSQL(t, db, `UPDATE accounts SET keep_opened='days:30' WHERE id='alice-mail';
 INSERT INTO opened_messages(message_id,account_id,opened_at)
 SELECT id,account_id,'2026-01-02 12:00:00' FROM messages WHERE account_id='alice-mail'`)
			}
			if version < 170 {
				// Before folder choices could wait for their folders.
				migrationFixtureSQL(t, db, `DROP TABLE folder_keep_content_presets; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(169)`)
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
				if version >= 171 {
					if err := dest.Read().QueryRow(`SELECT COUNT(*) FROM opened_messages o JOIN accounts a ON o.account_id=a.id
 WHERE o.message_id=? AND a.id='alice-mail' AND a.keep_opened='days:30' AND o.opened_at='2026-01-02 12:00:00'`, personal).Scan(&n); err != nil || n != 1 {
						t.Fatalf("lost opened mail or its retention period: %v", err)
					}
				}
			}
			if version < 172 {
				copyOwner(1)
			}
			if err := db.migrate(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := migrateV171ToV172(db.Write()); err != nil {
					t.Fatal(err)
				}
			}
			if stale, err := db.HasStaleUIDNext(ctx, "alice-mail"); err != nil || stale != (version >= 170) {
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
			if report.SchemaVersion != 172 {
				t.Fatalf("upgraded version %d", report.SchemaVersion)
			}
			copyOwner(3)
		})
	}
}

// An earlier shared Outlook build used version 171 before Gofer recorded
// when mail was opened. It can already have several copies of one delivery.
func TestOutlookSharedUpgradeFromPreview(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `DROP TABLE opened_messages;
 ALTER TABLE accounts DROP COLUMN keep_opened;
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(171);
 UPDATE accounts SET provider='outlook' WHERE id='alice-mail';
 INSERT INTO messages(account_id,internet_message_id,graph_mailbox,raw_path)
 VALUES('alice-mail','<alice@test>','sales@example.com','/files/sales/raw.eml')`)
	for range 2 {
		if err := db.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	var copies, dated int
	if err := db.Read().QueryRow(`SELECT COUNT(*), COUNT(o.message_id)
 FROM messages m JOIN accounts a ON a.id=m.account_id
 LEFT JOIN opened_messages o ON o.message_id=m.id AND o.account_id=a.id
   AND m.graph_mailbox='sales@example.com' AND o.found=0
 WHERE a.id='alice-mail' AND a.keep_opened='' AND m.internet_message_id='<alice@test>'`).Scan(&copies, &dated); err != nil {
		t.Fatal(err)
	}
	if copies != 2 || dated != 1 {
		t.Fatalf("got %d copies and %d dated shared messages, want 2 and 1", copies, dated)
	}
	if got := migrationCopyReport(t, db).SchemaVersion; got != 172 {
		t.Fatalf("upgraded version %d, want 172", got)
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
