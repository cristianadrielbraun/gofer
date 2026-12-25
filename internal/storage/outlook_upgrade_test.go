package storage

import (
	"fmt"
	"testing"
	"time"
)

// useSharedSchemaBeforeGraphMailboxes restores the exact message table
// and uniqueness constraint used by upstream schema 173.
func useSharedSchemaBeforeGraphMailboxes(t *testing.T, db *DB) {
	t.Helper()
	migrationFixtureSQL(t, db, `DROP INDEX idx_messages_account_internet_msg_id;
 ALTER TABLE messages DROP COLUMN graph_mailbox;
 CREATE UNIQUE INDEX idx_messages_account_internet_msg_id ON messages(account_id,internet_message_id);
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(173)`)
}

func TestOutlookSharedUpgrade(t *testing.T) {
	for _, version := range []int{169, 170, 171, 172, 173, 174} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			ctx := t.Context()
			db := sharedMigrationFixture(t)
			if version < 174 {
				useSharedSchemaBeforeGraphMailboxes(t, db)
			}
			if version < 173 {
				// Before an account's sync could be paused.
				migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN sync_paused; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(172)`)
			} else {
				migrationFixtureSQL(t, db, `UPDATE accounts SET sync_paused=1 WHERE id='alice-mail'`)
			}
			if version < 172 {
				useSchemaBeforeMailRuleAges(t, db)
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(171)`)
			} else {
				migrationFixtureSQL(t, db, `INSERT INTO mail_rule_age_checks(account_id,checked_at) VALUES('alice-mail','2026-01-03 12:00:00')`)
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
				if version >= 172 {
					if err := dest.Read().QueryRow(`SELECT COUNT(*) FROM mail_rule_age_checks WHERE account_id='alice-mail' AND checked_at='2026-01-03 12:00:00'`).Scan(&n); err != nil || n != 1 {
						t.Fatalf("lost the last daily rule check: %v", err)
					}
				}
				if paused, err := dest.AccountSyncPaused(ctx, "alice-mail"); err != nil || paused != (version >= 173) {
					t.Fatalf("copied paused sync=%v: %v", paused, err)
				}
			}
			if version < 174 {
				copyOwner(1)
			}
			if err := db.migrate(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := migrateV173ToV174(db.Write()); err != nil {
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
			if report.SchemaVersion != 174 {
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
	useSchemaBeforeMailRuleAges(t, db)
	migrationFixtureSQL(t, db, `DROP TABLE opened_messages;
 ALTER TABLE accounts DROP COLUMN keep_opened;
 ALTER TABLE accounts DROP COLUMN sync_paused;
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
	if got := migrationCopyReport(t, db).SchemaVersion; got != 174 {
		t.Fatalf("upgraded version %d, want 174", got)
	}
}

// The next preview already tracked opened mail but had no daily rules.
func TestOutlookSharedUpgradeFromPreview172(t *testing.T) {
	db := sharedMigrationFixture(t)
	useSchemaBeforeMailRuleAges(t, db)
	migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN sync_paused;
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(172);
 UPDATE accounts SET provider='outlook', keep_opened='days:30' WHERE id='alice-mail';
 INSERT INTO messages(account_id,internet_message_id,graph_mailbox,raw_path)
 VALUES('alice-mail','<alice@test>','sales@example.com','/files/sales/raw.eml');
 INSERT INTO mail_rule_runs(id,user_id,account_id,source,status) VALUES(7,'alice','alice-mail','manual','applied')`)
	for range 2 {
		if err := db.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	migrationFixtureSQL(t, db, `INSERT INTO mail_rule_runs(user_id,account_id,source,status) VALUES('alice','alice-mail','schedule','applied');
 INSERT INTO mail_rule_age_checks(account_id,checked_at) VALUES('alice-mail','2026-01-03 12:00:00')`)
	var runs, copies, dated int
	if err := db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM mail_rule_runs WHERE id=7 AND source='manual'),
 COUNT(DISTINCT m.graph_mailbox), COUNT(o.message_id) FROM messages m
 LEFT JOIN opened_messages o ON o.message_id=m.id WHERE m.account_id='alice-mail' AND m.internet_message_id='<alice@test>'`).Scan(&runs, &copies, &dated); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || copies != 2 || dated != 0 {
		t.Fatalf("got %d old runs, %d copies and %d newly dated messages, want 1, 2 and 0", runs, copies, dated)
	}
}

// The last preview had version 173 before an account's sync could be paused.
func TestOutlookSharedUpgradeFromPreview173(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN sync_paused;
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(173);
 UPDATE accounts SET provider='outlook', keep_opened='days:30' WHERE id='alice-mail';
 INSERT INTO messages(account_id,internet_message_id,graph_mailbox,raw_path)
 VALUES('alice-mail','<alice@test>','sales@example.com','/files/sales/raw.eml');
 INSERT INTO mail_rule_age_checks(account_id,checked_at) VALUES('alice-mail','2026-01-03 12:00:00')`)
	for range 2 {
		if err := db.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	var copies, dated, checks int
	if err := db.Read().QueryRow(`SELECT COUNT(DISTINCT m.graph_mailbox), COUNT(o.message_id),
 (SELECT COUNT(*) FROM mail_rule_age_checks WHERE account_id='alice-mail' AND checked_at='2026-01-03 12:00:00')
 FROM messages m LEFT JOIN opened_messages o ON o.message_id=m.id
 WHERE m.account_id='alice-mail' AND m.internet_message_id='<alice@test>'`).Scan(&copies, &dated, &checks); err != nil {
		t.Fatal(err)
	}
	if copies != 2 || dated != 0 || checks != 1 {
		t.Fatalf("got %d copies, %d newly dated messages and %d daily checks, want 2, 0 and 1", copies, dated, checks)
	}
	if paused, err := db.AccountSyncPaused(t.Context(), "alice-mail"); err != nil || paused {
		t.Fatalf("paused sync after the upgrade=%v: %v", paused, err)
	}
	if got := migrationCopyReport(t, db).SchemaVersion; got != 174 {
		t.Fatalf("upgraded version %d, want 174", got)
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
