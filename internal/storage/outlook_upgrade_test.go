package storage

import (
	"fmt"
	"testing"
	"time"
)

// useSharedSchemaBeforeGraphMailboxes restores the exact message table
// and uniqueness constraint used by upstream schema 179.
func useSharedSchemaBeforeGraphMailboxes(t *testing.T, db *DB) {
	t.Helper()
	migrationFixtureSQL(t, db, `DROP INDEX idx_messages_account_internet_msg_id;
 ALTER TABLE messages DROP COLUMN graph_mailbox;
 CREATE UNIQUE INDEX idx_messages_account_internet_msg_id ON messages(account_id,internet_message_id);
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(179)`)
}

const dropFurtherCopiesSQL = `DROP TABLE imap_folder_copies; ALTER TABLE message_folder_state DROP COLUMN is_further_copy;`
const dropNewPeopleSQL = `DROP TABLE mail_login_kept_out; ALTER TABLE mail_login_servers DROP COLUMN new_people_group_id; ALTER TABLE mail_login_servers DROP COLUMN new_people;`
const dropMailLoginSetupsSQL = `DROP TRIGGER users_management_mail_login_setup_update; DROP TABLE mail_login_setups;`
const dropMailLoginsSQL = `DROP TRIGGER users_management_mail_login_update; DROP TABLE mail_logins;`
const dropPushSessionSQL = `ALTER TABLE web_push_subscriptions DROP COLUMN session_id; ALTER TABLE web_push_subscriptions DROP COLUMN auth_version;`

func TestOutlookSharedUpgrade(t *testing.T) {
	for _, version := range []int{169, 170, 171, 172, 173, 174, 175, 176, 177, 178, 179, 180} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			ctx := t.Context()
			db := sharedMigrationFixture(t)
			if version < 180 {
				useSharedSchemaBeforeGraphMailboxes(t, db)
			}
			if version < 179 {
				// Before approved mail servers could take new people.
				migrationFixtureSQL(t, db, dropNewPeopleSQL+` DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(178)`)
			}
			if version < 178 {
				// Before people were set up with their mail account.
				migrationFixtureSQL(t, db, dropMailLoginSetupsSQL+` DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(177)`)
			}
			if version < 177 {
				// Before the mail servers people sign in with.
				migrationFixtureSQL(t, db, `DROP TABLE mail_login_servers; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(176)`)
			}
			if version < 176 {
				// Before login accounts.
				migrationFixtureSQL(t, db, dropMailLoginsSQL+` DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(175)`)
			}
			if version < 175 {
				// Before notification devices were tied to a session.
				migrationFixtureSQL(t, db, dropPushSessionSQL+` DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(174)`)
			}
			if version < 174 {
				// Before a message's further copies were told apart.
				migrationFixtureSQL(t, db, dropFurtherCopiesSQL+` DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(173)`)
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
			if version < 180 {
				copyOwner(1)
			}
			if err := db.migrate(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := migrateV179ToV180(db.Write()); err != nil {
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
			if report.SchemaVersion != 180 {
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
	migrationFixtureSQL(t, db, dropPushSessionSQL+dropFurtherCopiesSQL+`DROP TABLE opened_messages;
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
	if got := migrationCopyReport(t, db).SchemaVersion; got != 180 {
		t.Fatalf("upgraded version %d, want 180", got)
	}
}

// The next preview already tracked opened mail but had no daily rules.
func TestOutlookSharedUpgradeFromPreview172(t *testing.T) {
	db := sharedMigrationFixture(t)
	useSchemaBeforeMailRuleAges(t, db)
	migrationFixtureSQL(t, db, dropPushSessionSQL+dropFurtherCopiesSQL+`ALTER TABLE accounts DROP COLUMN sync_paused;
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

// The preview after that had version 173 before an account's sync could be paused.
func TestOutlookSharedUpgradeFromPreview173(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, dropPushSessionSQL+dropFurtherCopiesSQL+`ALTER TABLE accounts DROP COLUMN sync_paused;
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
	if got := migrationCopyReport(t, db).SchemaVersion; got != 180 {
		t.Fatalf("upgraded version %d, want 180", got)
	}
}

// The preview after that had version 174 before a message's further copies were
// told apart and notification devices tied to a session.
func TestOutlookSharedUpgradeFromPreview174(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, dropPushSessionSQL+dropFurtherCopiesSQL+`
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(174);
 UPDATE accounts SET provider='outlook', sync_paused=1 WHERE id='alice-mail';
 INSERT INTO messages(account_id,internet_message_id,graph_mailbox,raw_path)
 VALUES('alice-mail','<alice@test>','sales@example.com','/files/sales/raw.eml')`)
	var states int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state`).Scan(&states); err != nil || states == 0 {
		t.Fatalf("folder states before the upgrade=%d: %v", states, err)
	}
	for range 2 {
		if err := db.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	var boxes, first, further, devices int
	if err := db.Read().QueryRow(`SELECT
 (SELECT COUNT(DISTINCT graph_mailbox) FROM messages WHERE account_id='alice-mail' AND internet_message_id='<alice@test>'),
 (SELECT COUNT(*) FROM message_folder_state WHERE is_further_copy=0),
 (SELECT COUNT(*) FROM imap_folder_copies),
 (SELECT COUNT(*) FROM web_push_subscriptions WHERE session_id<>'' OR auth_version<>0)`).Scan(&boxes, &first, &further, &devices); err != nil {
		t.Fatal(err)
	}
	if boxes != 2 || first != states || further != 0 || devices != 0 {
		t.Fatalf("got %d mailboxes, %d of %d first copies, %d further ones and %d devices with a session", boxes, first, states, further, devices)
	}
	if paused, err := db.AccountSyncPaused(t.Context(), "alice-mail"); err != nil || !paused {
		t.Fatalf("paused sync after the upgrade=%v: %v", paused, err)
	}
	if got := migrationCopyReport(t, db).SchemaVersion; got != 180 {
		t.Fatalf("upgraded version %d, want 180", got)
	}
}

// The last preview had version 176, which Gofer itself used for login
// accounts. It still gets those, with the sessions that can use them, and
// people stay signed in.
func TestOutlookSharedUpgradeFromPreview176(t *testing.T) {
	db := newMailLoginsV175DB(t)
	insertPushSession(t, db, "laptop", "alice")
	migrationFixtureSQL(t, db, dropNewPeopleSQL+dropMailLoginSetupsSQL+`DROP TABLE mail_login_servers;
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(176);
 INSERT INTO accounts(id,user_id,provider,email_address) VALUES('alice-mail','alice','outlook','alice@example.com');
 INSERT INTO messages(account_id,internet_message_id,graph_mailbox)
 VALUES('alice-mail','<alice@test>',''),('alice-mail','<alice@test>','sales@example.com');
 INSERT INTO policies(id,name,name_normalized,priority,created_at,updated_at) VALUES('every','Every','every',1,'2026-01-01','2026-01-01');
 INSERT INTO policy_values(policy_id,setting_key,value_json,updated_at)
 VALUES('every','auth.sign_in_methods','["google","microsoft","oidc","passkey","password"]','2026-01-01')`)
	for range 2 {
		if err := db.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Write().Exec(insertMailLogin, "alice", "alice-mail", "alex@example.com", "alex@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE sessions SET authentication_method='mail_password' WHERE id='laptop'`); err != nil {
		t.Fatal(err)
	}
	var boxes, sessions, kept int
	var methods string
	if err := db.Read().QueryRow(`SELECT
 (SELECT COUNT(DISTINCT graph_mailbox) FROM messages WHERE account_id='alice-mail' AND internet_message_id='<alice@test>'),
 (SELECT COUNT(*) FROM sessions WHERE id='laptop' AND revoked_at IS NULL),
 (SELECT COUNT(*) FROM mail_login_kept_out),
 (SELECT value_json FROM policy_values WHERE policy_id='every')`).Scan(&boxes, &sessions, &kept, &methods); err != nil {
		t.Fatal(err)
	}
	if boxes != 2 || sessions != 1 || kept != 0 || methods != `["google","mail","microsoft","oidc","passkey","password"]` {
		t.Fatalf("got %d mailboxes, %d sessions, %d addresses kept out and sign-in methods %s", boxes, sessions, kept, methods)
	}
	if got := migrationCopyReport(t, db).SchemaVersion; got != 180 {
		t.Fatalf("upgraded version %d, want 180", got)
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
