package storage

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/runtimeguard"
)

func sharedMigrationFixture(t *testing.T) *DB {
	t.Helper()
	db := newUserStoreTestSystem(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,email_address) VALUES('alice-mail','alice','alice@example.com'),('bob-mail','bob','bob@example.com');
 INSERT INTO contact_profiles(id,user_id,display_name) VALUES('alice-contact','alice','Alice'),('bob-contact','bob','Bob');
 INSERT INTO app_settings(user_id,key,value) VALUES('alice','unknown-preserved-setting','alice-value'),('bob','unknown-preserved-setting','bob-value'),('admin','management-setting','admin-value');
 INSERT INTO calendar_sources(id,user_id,account_id,provider,remote_id,name) VALUES('alice-calendar','alice','alice-mail','caldav','https://alice.test/calendar/','Alice'),('bob-calendar','bob','bob-mail','caldav','https://bob.test/calendar/','Bob');
 INSERT INTO calendar_events(id,user_id,source_id,remote_id,start_at,end_at) VALUES('alice-event','alice','alice-calendar','https://alice.test/calendar/event','2026-10-08 10:00:00','2026-10-08 11:00:00'),('bob-event','bob','bob-calendar','https://bob.test/calendar/event','2026-10-08 10:00:00','2026-10-08 11:00:00');
 UPDATE users SET status='disabled' WHERE id='bob'`); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"alice", "bob"} {
		account, folder := owner+"-mail", owner+"-folder"
		if err := db.UpsertFolders(t.Context(), []UpsertFolderInput{{ID: folder, AccountID: account, Name: "Inbox", Selectable: true}}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{{AccountID: account, FolderID: folder, MessageID: "<" + owner + "@test>", Subject: owner + " searchable", RemoteUID: 1, DateSent: time.Now().UTC()}}); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func migrationFixtureSQL(t *testing.T, db *DB, query string) {
	t.Helper()
	if _, err := db.Write().Exec(query); err != nil {
		t.Fatal(err)
	}
}

func TestUserStorageMigrationPreflightRetiresHistoricalTablesOnlyWhenEmpty(t *testing.T) {
	for _, table := range []struct{ name, create, insert string }{
		{"message_search_docs", `CREATE TABLE message_search_docs(message_id INTEGER PRIMARY KEY REFERENCES messages(id),account_id TEXT,subject TEXT,sender TEXT,recipients TEXT,body_text TEXT,attachment_names TEXT,updated_at DATETIME)`, `INSERT INTO message_search_docs(message_id,account_id) SELECT id,account_id FROM messages LIMIT 1`},
		{"gmail_watch_state", `CREATE TABLE gmail_watch_state(account_id TEXT PRIMARY KEY REFERENCES accounts(id),topic_name TEXT,history_id TEXT,expiration_at DATETIME,last_watch_at DATETIME,last_notification_at DATETIME,last_error TEXT,created_at DATETIME,updated_at DATETIME)`, `INSERT INTO gmail_watch_state(account_id) VALUES('alice-mail')`},
	} {
		for _, damage := range []string{"empty", "populated", "extra-column"} {
			t.Run(table.name+"/"+damage, func(t *testing.T) {
				db := sharedMigrationFixture(t)
				migrationFixtureSQL(t, db, table.create)
				if damage == "populated" {
					migrationFixtureSQL(t, db, table.insert)
				} else if damage == "extra-column" {
					migrationFixtureSQL(t, db, "ALTER TABLE "+table.name+" ADD COLUMN unrecognized_data TEXT")
				}
				_, err := InspectUserStorageMigration(t.Context(), db.Path())
				if damage == "empty" && err != nil {
					t.Fatal(err)
				}
				if damage != "empty" && !errors.Is(err, ErrUserStorageMigrationSource) {
					t.Fatal("retired data accepted without a copy policy", err)
				}
			})
		}
	}
}

func TestUserStorageMigrationPreflightRecognizesOnlyNativeRetiredSearchTables(t *testing.T) {
	for _, damage := range []string{"none", "ordinary-table", "incomplete", "extra-column", "unknown-prefix"} {
		t.Run(damage, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			if damage == "ordinary-table" {
				migrationFixtureSQL(t, db, `CREATE TABLE message_fts_data(id INTEGER PRIMARY KEY,block BLOB)`)
			} else {
				migrationFixtureSQL(t, db, `CREATE VIRTUAL TABLE message_fts USING fts5(subject,sender,recipients,body);
 INSERT INTO message_fts(rowid,subject,sender,recipients,body) SELECT id,subject,from_email,'',preview_text FROM messages`)
				switch damage {
				case "incomplete":
					migrationFixtureSQL(t, db, `DROP TABLE message_fts_idx`)
				case "extra-column":
					migrationFixtureSQL(t, db, `ALTER TABLE message_fts_content ADD COLUMN unrecognized_data TEXT`)
				case "unknown-prefix":
					migrationFixtureSQL(t, db, `CREATE TABLE message_fts_unrecognized(id INTEGER)`)
				}
			}
			report, err := InspectUserStorageMigration(t.Context(), db.Path())
			if damage != "none" {
				if !errors.Is(err, ErrUserStorageMigrationSource) {
					t.Fatal("unrecognized search schema accepted", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var recognized int
			for _, table := range report.Tables {
				if table.Destination == migrationRetiredSearch {
					recognized++
					if table.Name == "message_fts" && table.Rows != 2 {
						t.Fatal("populated retired index not inventoried", table.Rows)
					}
				}
			}
			if recognized != 6 {
				t.Fatal("retired index family not inventoried", recognized)
			}
		})
	}
}

func TestUserStorageMigrationPreflightReadsPopulatedSharedSourceWithoutChangingIt(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `INSERT INTO contact_sync_operations(id,user_id,contact_id,payload_json) VALUES('pending','alice','alice-contact','{"contact":{"ID":"alice-contact","SaveTargets":["account:alice-mail"]},"excluded_account_id":"gone-original-account"}');
 INSERT INTO contact_conflicts(id,user_id,profile_id,account_id) VALUES('historical-conflict','alice','alice-contact','deleted-account');
 UPDATE sqlite_sequence SET seq=10000 WHERE name='messages'`)
	path := db.Path()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	report, err := InspectUserStorageMigration(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if report.SchemaVersion != CurrentSchemaVersion || report.Owners != 3 || report.Accounts != 2 {
		t.Fatal("preflight metadata", report)
	}
	counts := map[string]int64{}
	for _, table := range report.Tables {
		counts[table.Name] = table.Rows
	}
	if counts["messages"] != 2 || counts["contact_sync_operations"] != 1 || counts["app_settings"] != 3 {
		t.Fatal("source counts", counts)
	}
	after, err := os.ReadFile(path)
	if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("source file changed", err)
	}
	if _, err := os.Lstat(path + ".users"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight created destination stores", err)
	}
	if _, err := os.Lstat(path + ".layout.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight published a layout", err)
	}
	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	var highWater int
	if err := readOnly.Read().QueryRow(`SELECT seq FROM sqlite_sequence WHERE name='messages'`).Scan(&highWater); err != nil || highWater != 10000 {
		t.Fatal("source high-water changed", highWater, err)
	}
	var status string
	if err := readOnly.Read().QueryRow(`SELECT status FROM users WHERE id='bob'`).Scan(&status); err != nil || status != "disabled" {
		t.Fatal("source owner enabled", status, err)
	}
}

func TestUserStorageMigrationPreflightRetainsCentralLifecycleActorReferences(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `UPDATE users SET disabled_by='admin',deletion_pending=1,deletion_started_by='admin' WHERE id='bob'`)
	if _, err := InspectUserStorageMigration(t.Context(), db.Path()); err != nil {
		t.Fatal("central administrative actor treated as mailbox ownership", err)
	}
}

func TestUserStorageMigrationPreflightRejectsAmbiguousSchemaAndCrossOwnerData(t *testing.T) {
	cases := map[string]string{
		"unknown-table":                 `CREATE TABLE forgotten_mail_data(id TEXT)`,
		"unknown-column":                `ALTER TABLE accounts ADD COLUMN forgotten_configuration TEXT`,
		"unknown-generated-column":      `ALTER TABLE accounts ADD COLUMN generated_configuration TEXT GENERATED ALWAYS AS(email_address) VIRTUAL`,
		"missing-table":                 `DROP TABLE contact_conflicts`,
		"mixed-layout":                  `CREATE TABLE gofer_user_cleanup_receipts(user_id TEXT PRIMARY KEY,completed_at DATETIME); INSERT INTO gofer_user_cleanup_receipts VALUES('alice',CURRENT_TIMESTAMP)`,
		"no-account-owner":              `INSERT INTO accounts(id,user_id,email_address) VALUES('orphan',NULL,'orphan@example.com')`,
		"upload-owner-alias":            `INSERT INTO users(id,username,username_normalized) VALUES(' alice ','alias','alias')`,
		"message-folder-owner":          `UPDATE message_folder_state SET folder_id='bob-folder',remote_uid=2 WHERE message_id=(SELECT id FROM messages WHERE account_id='alice-mail')`,
		"contact-profile-owner":         `INSERT INTO contact_fields(id,user_id,profile_id,kind) VALUES('foreign-field','alice','bob-contact','phone')`,
		"calendar-source-owner":         `UPDATE calendar_events SET source_id='bob-calendar' WHERE id='alice-event'`,
		"optional-account-owner":        `INSERT INTO contact_conflicts(id,user_id,profile_id,account_id) VALUES('foreign-conflict','alice','alice-contact','bob-mail')`,
		"optional-profile-owner":        `INSERT INTO contact_observations(id,user_id,profile_id,normalized_email) VALUES('foreign-observation','alice','bob-contact','person@example.com')`,
		"optional-event-owner":          `INSERT INTO calendar_create_requests(user_id,request_id,source_id,request_hash,event_id) VALUES('alice','request','alice-calendar','hash','bob-event')`,
		"contact-profile-payload-owner": `INSERT INTO contact_sync_operations(id,user_id,contact_id,payload_json) VALUES('foreign-op','alice','alice-contact','{"contact":{"ID":"bob-contact"}}')`,
		"search-owner":                  `UPDATE message_search SET account_id='bob-mail' WHERE rowid=(SELECT id FROM messages WHERE account_id='alice-mail')`,
		"invalid-high-water":            `UPDATE sqlite_sequence SET seq='invalid' WHERE name='messages'`,
		"unknown-high-water":            `INSERT INTO sqlite_sequence(name,seq) VALUES('forgotten_table',999)`,
		"cross-owner-without-source-fk": `DROP TABLE message_labels; CREATE TABLE message_labels(message_id INTEGER,label_id TEXT); INSERT INTO labels(id,account_id,name) VALUES('foreign-label','bob-mail','Foreign'); INSERT INTO message_labels VALUES((SELECT id FROM messages WHERE account_id='alice-mail'),'foreign-label')`,
		"orphan-without-source-fk":      `DROP TABLE message_labels; CREATE TABLE message_labels(message_id INTEGER,label_id TEXT); INSERT INTO labels(id,account_id,name) VALUES('local-label','alice-mail','Local'); INSERT INTO message_labels VALUES(999999,'local-label')`,
	}
	for name, query := range cases {
		t.Run(name, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			migrationFixtureSQL(t, db, query)
			if _, err := InspectUserStorageMigration(t.Context(), db.Path()); !errors.Is(err, ErrUserStorageMigrationSource) {
				t.Fatal("unsafe source accepted", err)
			}
		})
	}
}

func TestUserStorageMigrationPreflightPreservesHistoricalBlockedPayloadsAndSameOwnerLinks(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `ALTER TABLE schema_version DROP COLUMN applied_at;
 INSERT INTO accounts(id,user_id,email_address) VALUES('alice-second','alice','other@example.com');
 INSERT INTO folders(id,account_id,name) VALUES('alice-second-folder','alice-second','Inbox');
 UPDATE message_folder_state SET folder_id='alice-second-folder' WHERE message_id=(SELECT id FROM messages WHERE account_id='alice-mail');
 INSERT INTO contact_sync_operations(id,user_id,contact_id,payload_json) VALUES('ignored-snapshot','alice','alice-contact','{"contact":{"ID":"alice-contact","SaveTargets":["account:bob-mail"]},"previous":{"ID":"bob-contact"},"excluded_account_id":" bob-mail "}'),('malformed','alice','deleted-profile','unreadable historical payload'),('valid-stale','alice','deleted-profile','{"contact":{"ID":"deleted-profile","SaveTargets":["account:deleted-account","book:deleted-book"]}}');
 INSERT INTO outgoing_sends(id,account_id,transport,envelope_from,send_after,status,message_json) VALUES('historical-send','alice-mail','smtp','alice@example.com',CURRENT_TIMESTAMP,'ambiguous','unreadable historical payload');
 INSERT INTO calendar_reply_jobs(id,user_id,source_id,resource_id,remote_id,version,response,payload) VALUES('historical-send','alice','alice-calendar','original-resource','original-remote','original-version','accepted','{"Event":{"ID":"deleted-event","UserID":"alice","SourceID":"deleted-source"},"UserAuthority":{"Owner":"alice","Account":"deleted-account","Source":"deleted-source","Event":"deleted-event","Format":1}}')`)
	if _, err := InspectUserStorageMigration(t.Context(), db.Path()); err != nil {
		t.Fatal("valid retained history rejected", err)
	}
	var payload, remote, version, status string
	if err := db.Read().QueryRow(`SELECT j.payload,j.remote_id,j.version,s.status FROM calendar_reply_jobs j JOIN outgoing_sends s ON s.id=j.id`).Scan(&payload, &remote, &version, &status); err != nil || remote != "original-remote" || version != "original-version" || status != "ambiguous" {
		t.Fatal("original binding changed", remote, version, status, err)
	}
}

func TestUserStorageMigrationPreflightRejectsForeignCalendarSnapshotAndAuthority(t *testing.T) {
	for _, payload := range []string{`{"Event":{"UserID":"bob"}}`, `{"Event":{"UserID":"alice","SourceID":"bob-calendar"}}`, `{"Event":{"UserID":"alice","ID":"bob-event"}}`, `{"UserAuthority":{"Owner":"bob"}}`, `{"UserAuthority":{"Owner":"alice","Account":"bob-mail"}}`} {
		t.Run(payload, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			migrationFixtureSQL(t, db, `INSERT INTO outgoing_sends(id,account_id,transport,envelope_from,send_after,status) VALUES('send','alice-mail','smtp','alice@example.com',CURRENT_TIMESTAMP,'ambiguous')`)
			if _, err := db.Write().Exec(`INSERT INTO calendar_reply_jobs(id,user_id,source_id,resource_id,remote_id,version,response,payload) VALUES('send','alice','alice-calendar','resource','remote','version','accepted',?)`, payload); err != nil {
				t.Fatal(err)
			}
			if _, err := InspectUserStorageMigration(t.Context(), db.Path()); !errors.Is(err, ErrUserStorageMigrationSource) {
				t.Fatal("foreign calendar payload accepted", err)
			}
		})
	}
	for _, notification := range []string{`{"UserID":"bob"}`, `{"UserID":"alice","SourceID":"bob-calendar"}`, `{"UserAuthority":{"Owner":"alice","Source":"bob-calendar"}}`} {
		t.Run(notification, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			if _, err := db.Write().Exec(`INSERT INTO outgoing_sends(id,account_id,transport,envelope_from,send_after,message_json) VALUES('send','alice-mail','smtp','alice@example.com',CURRENT_TIMESTAMP,?)`, `{"calendar_notification":`+notification+`}`); err != nil {
				t.Fatal(err)
			}
			if _, err := InspectUserStorageMigration(t.Context(), db.Path()); !errors.Is(err, ErrUserStorageMigrationSource) {
				t.Fatal("foreign notification payload accepted", err)
			}
		})
	}
}

func TestUserStorageMigrationPreflightHonorsRuntimeLockCancellationAndMissingFiles(t *testing.T) {
	db := sharedMigrationFixture(t)
	lock, err := runtimeguard.Acquire(db.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := InspectUserStorageMigration(t.Context(), db.Path()); !errors.Is(err, runtimeguard.ErrAlreadyLocked) {
		t.Fatal("running runtime accepted", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectUserStorageMigration(t.Context(), db.Path()); err != nil {
		t.Fatal("lock retry", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := InspectUserStorageMigration(ctx, db.Path()); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled inspection admitted", err)
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	if _, err := InspectUserStorageMigration(t.Context(), missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing database created", err)
	}
	for _, suffix := range []string{"", ".lock"} {
		if _, err := os.Lstat(missing + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("missing source created a file", suffix, err)
		}
	}
}

func TestUserStorageMigrationPreflightAcceptsMainSchemaAndKeepsHistoricalClaimsUnchanged(t *testing.T) {
	for _, mode := range []string{"main-105", "main-105-no-push-table", "partial-105-claim", "shared-106", "shared-107", "shared-108", "shared-109", "shared-110", "shared-111", "shared-112", "shared-113", "shared-114", "shared-115", "shared-116", "shared-117", "shared-118", "shared-119", "shared-120", "shared-121", "shared-122", "shared-123", "shared-124", "shared-125", "shared-126", "shared-127", "shared-128", "shared-129", "shared-130", "shared-131", "shared-132", "shared-133", "shared-134", "shared-135", "shared-136", "shared-137", "shared-138", "shared-139", "shared-140", "shared-141", "shared-142", "shared-143", "shared-144", "shared-145", "shared-146", "shared-147", "shared-148", "shared-149", "shared-150", "shared-151", "shared-152", "shared-153", "shared-154", "shared-155", "shared-156", "shared-157", "shared-158", "shared-159", "shared-160", "shared-161", "shared-162", "shared-163", "shared-164", "shared-165", "shared-166", "shared-167", "shared-168", "shared-169", "shared-170", "shared-171", "shared-172", "shared-173", "shared-174", "shared-175", "shared-176", "shared-177", "shared-178", "shared-179", "shared-180"} {
		t.Run(mode, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			version := 180
			if mode != "shared-180" {
				// Before shared Outlook mailboxes kept their own copies of mail.
				useSharedSchemaBeforeGraphMailboxes(t, db)
				version = 179
			}
			if mode != "shared-179" && mode != "shared-180" {
				// Before approved mail servers could take new people.
				for _, statement := range []string{
					`DROP TABLE mail_login_kept_out`,
					`ALTER TABLE mail_login_servers DROP COLUMN new_people_group_id`,
					`ALTER TABLE mail_login_servers DROP COLUMN new_people`,
					`DELETE FROM schema_version`,
					`INSERT INTO schema_version(version) VALUES(178)`,
				} {
					migrationFixtureSQL(t, db, statement)
				}
				version = 178
			}
			if mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before people were set up with their mail account.
				migrationFixtureSQL(t, db, `DROP TRIGGER users_management_mail_login_setup_update; DROP TABLE mail_login_setups; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(177)`)
				version = 177
			}
			if mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before the mail servers people sign in with.
				migrationFixtureSQL(t, db, `DROP TABLE mail_login_servers; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(176)`)
				version = 176
			}
			if mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before login accounts; the sessions' new method doesn't show.
				migrationFixtureSQL(t, db, `DROP TRIGGER users_management_mail_login_update; DROP TABLE mail_logins; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(175)`)
				version = 175
			}
			if mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before notification devices were tied to a session.
				migrationFixtureSQL(t, db, `ALTER TABLE web_push_subscriptions DROP COLUMN session_id; ALTER TABLE web_push_subscriptions DROP COLUMN auth_version; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(174)`)
				version = 174
			}
			if mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before a message's further copies were told apart.
				migrationFixtureSQL(t, db, `DROP TABLE imap_folder_copies; ALTER TABLE message_folder_state DROP COLUMN is_further_copy; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(173)`)
				version = 173
			}
			if mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before an account's sync could be paused.
				migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN sync_paused; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(172)`)
				version = 172
			}
			if mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before rules could be on the age of mail.
				migrationFixtureSQL(t, db, `DROP TABLE mail_rule_age_checks; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(171)`)
				version = 171
			}
			if mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before Gofer remembered when mail was last opened.
				migrationFixtureSQL(t, db, `DROP TABLE opened_messages; ALTER TABLE accounts DROP COLUMN keep_opened; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(170)`)
				version = 170
			}
			if mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before folder choices could wait for their folders.
				migrationFixtureSQL(t, db, `DROP TABLE folder_keep_content_presets; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(169)`)
				version = 169
			}
			if mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before Gofer listed the mail it downloaded on its own.
				migrationFixtureSQL(t, db, `DROP TABLE kept_ahead_messages; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(168)`)
				version = 168
			}
			if mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before mail could be kept on disk ahead of time.
				migrationFixtureSQL(t, db, `DROP TABLE kept_content_failures; ALTER TABLE accounts DROP COLUMN keep_content; ALTER TABLE folders DROP COLUMN keep_content; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(167)`)
				version = 167
			}
			if mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before catch-all domains could be chosen.
				migrationFixtureSQL(t, db, `DROP TABLE account_catch_all_domains; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(166)`)
				version = 166
			}
			if mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before Gofer remembered servers that report stale UIDNEXT.
				migrationFixtureSQL(t, db, `DROP TABLE account_stale_uidnext; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(165)`)
				version = 165
			}
			if mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before flag colors.
				useSharedSchemaBeforeFlagColors(t, db)
				version = 164
			}
			if mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before the MCP server.
				migrationFixtureSQL(t, db, `DROP TABLE mcp_tokens; DROP TABLE mcp_oauth_codes; DROP TABLE mcp_oauth_spent_refresh; DROP TABLE mcp_oauth_grants; DROP TABLE mcp_oauth_clients; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(163)`)
				version = 163
			}
			if mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before shared mailboxes.
				migrationFixtureSQL(t, db, `DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; ALTER TABLE folders DROP COLUMN shared_mailbox; ALTER TABLE folders DROP COLUMN shared_role; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(162)`)
				version = 162
			}
			if mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before service accounts.
				migrationFixtureSQL(t, db, `DROP TABLE api_tokens; DROP TABLE service_accounts; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(161)`)
				version = 161
			}
			if mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before proxy access moved into policies.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(160)`)
				version = 160
			}
			if mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before server exceptions moved into policies; the old
				// table is still there.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(159)`)
				version = 159
			}
			if mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before administrator roles.
				migrationFixtureSQL(t, db, `DROP TABLE admin_role_scope_groups; DROP TABLE admin_role_assignments; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(158)`)
				version = 158
			}
			if mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before health snapshots.
				migrationFixtureSQL(t, db, `DROP TABLE user_health; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(157)`)
				version = 157
			}
			if mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before the allowed mail lists moved into policies.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(156)`)
				version = 156
			}
			if mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before policies.
				migrationFixtureSQL(t, db, `DROP TABLE policy_values; DROP TABLE policy_assignments; DROP TABLE policies; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(155)`)
				version = 155
			}
			if mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before calendars kept a color picked in Gofer.
				migrationFixtureSQL(t, db, `ALTER TABLE calendar_sources DROP COLUMN chosen_color; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(154)`)
				version = 154
			}
			if mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before server keywords and mailbox attributes were stored.
				migrationFixtureSQL(t, db, `DROP TABLE message_provider_keywords; DROP TABLE retired_keyword_labels; ALTER TABLE folders DROP COLUMN mailbox_attributes; ALTER TABLE folders DROP COLUMN flags_metadata_synced; ALTER TABLE message_folder_state DROP COLUMN remote_keywords; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(153)`)
				version = 153
			}
			if mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before rules had tags.
				migrationFixtureSQL(t, db, `DROP TABLE mail_rule_tags; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(152)`)
				version = 152
			}
			if mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before saved remote content kept the images it could not download.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(151)`)
				version = 151
			}
			if mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before queued changes recorded the action that queued them.
				migrationFixtureSQL(t, db, `DROP INDEX idx_message_mutations_action; DROP INDEX idx_label_mutation_queue_action`)
				for _, table := range []string{"message_mutations", "label_mutation_queue"} {
					for _, column := range mailActionColumns {
						migrationFixtureSQL(t, db, `ALTER TABLE `+table+` DROP COLUMN `+column)
					}
				}
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(150)`)
				version = 150
			}
			if mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before groups of people.
				migrationFixtureSQL(t, db, `DROP TABLE directory_group_members; DROP TABLE directory_groups; DROP TABLE admin_revisions; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(149)`)
				version = 149
			}
			if mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before the administration audit log.
				migrationFixtureSQL(t, db, `DROP TABLE audit_events; DROP TABLE audit_checkpoints; ALTER TABLE auth_system_state DROP COLUMN admin_audit_retention_days; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(148)`)
				version = 148
			}
			if mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before an individual requirement could accept a passkey.
				migrationFixtureSQL(t, db, `ALTER TABLE users DROP COLUMN mfa_passkey_counts; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(147)`)
				version = 147
			}
			if mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before the passkey extra-code preference.
				migrationFixtureSQL(t, db, `ALTER TABLE users DROP COLUMN passkey_totp_required; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(146)`)
				version = 146
			}
			if mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before real-time folder limits were learned.
				migrationFixtureSQL(t, db, `DROP TABLE account_idle_limits; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(145)`)
				version = 145
			}
			if mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before summaries counted whole conversations.
				migrationFixtureSQL(t, db, withoutConversationTracking()+`; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(144)`)
				version = 144
			}
			if mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before accounts had a sender name and a default identity.
				migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN sender_name; ALTER TABLE accounts DROP COLUMN default_identity_id; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(143)`)
				version = 143
			}
			if mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before private target exceptions could approve proxies; the
				// columns are the same.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(142)`)
				version = 142
			}
			if mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before proxies had owners and people.
				migrationFixtureSQL(t, db, `DROP TABLE outbound_proxy_users; DROP TABLE outbound_proxy_policy; DROP INDEX idx_outbound_proxies_name; DROP INDEX idx_outbound_proxies_default; DROP TABLE outbound_proxies; `+
					`CREATE TABLE outbound_proxies (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE CHECK (name <> ''), type TEXT NOT NULL CHECK (type IN ('http', 'socks5')), host TEXT NOT NULL CHECK (host <> ''), port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535), username TEXT NOT NULL DEFAULT '', encrypted_password BLOB, is_default INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)), created_by TEXT NOT NULL DEFAULT '', created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP); `+
					`CREATE UNIQUE INDEX idx_outbound_proxies_default ON outbound_proxies(is_default) WHERE is_default = 1; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(141)`)
				version = 141
			}
			if mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before accounts could connect through a proxy.
				migrationFixtureSQL(t, db, `DROP INDEX idx_outbound_proxies_default; DROP TABLE outbound_proxies; ALTER TABLE accounts DROP COLUMN proxy_id; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(140)`)
				version = 140
			}
			if mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before contacts' mail was indexed by normalized address.
				migrationFixtureSQL(t, db, `DROP INDEX idx_recipients_contact_email; DROP INDEX idx_messages_contact_email; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(139)`)
				version = 139
			}
			if mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before contacts could wait to be resolved.
				migrationFixtureSQL(t, db, `DROP TABLE contact_remote_deletions; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(138)`)
				version = 138
			}
			if mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before contacts could share an address, which changed only a
				// key, not the columns copied.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(137)`)
				version = 137
			}
			if mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before contacts had a home.
				migrationFixtureSQL(t, db, `ALTER TABLE contact_profiles DROP COLUMN home; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(136)`)
				version = 136
			}
			if mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before calendar subscriptions.
				migrationFixtureSQL(t, db, `ALTER TABLE calendar_sources DROP COLUMN refresh_minutes; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(135)`)
				version = 135
			}
			if mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before rules could be for several accounts.
				migrationFixtureSQL(t, db, `DROP TABLE mail_rule_transfers; DROP TABLE mail_rule_accounts; ALTER TABLE mail_rules DROP COLUMN accounts_chosen; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(134)`)
				version = 134
			}
			if mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before accounts could be hidden.
				migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN hidden; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(133)`)
				version = 133
			}
			if mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before Gofer remembered the calendars it created.
				migrationFixtureSQL(t, db, `ALTER TABLE calendar_sources DROP COLUMN created_in_gofer; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(132)`)
				version = 132
			}
			if mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before mail rules.
				migrationFixtureSQL(t, db, `DROP TABLE mail_rule_runs; DROP TABLE mail_rule_pending; DROP TABLE mail_rules; ALTER TABLE messages DROP COLUMN list_id; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(131)`)
				version = 131
			}
			if mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before the allowed mail server and domain lists.
				migrationFixtureSQL(t, db, `DROP TABLE mail_allowlist_exempt_users; DROP TABLE mail_allowlist_entries; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(130)`)
				version = 130
			}
			if mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before folders could be given a role by hand.
				migrationFixtureSQL(t, db, `ALTER TABLE folders DROP COLUMN role_choice; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(129)`)
				version = 129
			}
			if mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before identities could send through their own server.
				migrationFixtureSQL(t, db, `ALTER TABLE account_identities DROP COLUMN smtp_host; ALTER TABLE account_identities DROP COLUMN smtp_port; ALTER TABLE account_identities DROP COLUMN smtp_tls_mode; ALTER TABLE account_identities DROP COLUMN smtp_username; ALTER TABLE account_identities DROP COLUMN encrypted_smtp_password; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(128)`)
				version = 128
			}
			if mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before accounts had further identities.
				migrationFixtureSQL(t, db, `DROP TABLE account_identities; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(127)`)
				version = 127
			}
			if mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before calendars could be JMAP calendars, which changed only a
				// CHECK, not the columns copied.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(126)`)
				version = 126
			}
			if mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before folder states recorded when they were marked deleted.
				migrationFixtureSQL(t, db, `DROP TRIGGER message_folder_state_deleted_at_insert; DROP TRIGGER message_folder_state_deleted_at_update; DROP INDEX idx_message_folder_state_deleted_at; ALTER TABLE message_folder_state DROP COLUMN deleted_at; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(125)`)
				version = 125
			}
			if mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before folder states kept their message's date.
				migrationFixtureSQL(t, db, `DROP TRIGGER message_folder_state_copy_message_insert; DROP TRIGGER message_folder_state_copy_message_update; DROP TRIGGER message_folder_state_follow_message; DROP INDEX idx_message_folder_state_list; DROP INDEX idx_message_folder_state_flags; CREATE INDEX idx_folder_state_folder_unread ON message_folder_state(folder_id, is_deleted, is_read); ALTER TABLE message_folder_state DROP COLUMN message_date; ALTER TABLE message_folder_state DROP COLUMN message_has_attachments; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(124)`)
				version = 124
			}
			if mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before people chose the order of their accounts.
				migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN sort_order; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(123)`)
				version = 123
			}
			if mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before contacts could go to a Trash.
				migrationFixtureSQL(t, db, `DROP INDEX idx_contact_profiles_trash; ALTER TABLE contact_profiles DROP COLUMN trashed_at; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(122)`)
				version = 122
			}
			if mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before accounts chose between provider notifications and checks.
				migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN provider_push_enabled; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(121)`)
				version = 121
			}
			if mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before messages recorded the copies carrying each label.
				migrationFixtureSQL(t, db, `DROP TABLE message_label_copies; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(120)`)
				version = 120
			}
			if mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before folders recorded further copies of a message.
				migrationFixtureSQL(t, db, `DROP TABLE message_folder_copies; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(119)`)
				version = 119
			}
			if mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before message rows lost their provider id.
				migrationFixtureSQL(t, db, `ALTER TABLE messages ADD COLUMN remote_message_id TEXT; CREATE UNIQUE INDEX idx_messages_remote_id ON messages(account_id, remote_message_id); DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(118)`)
				version = 118
			}
			if mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before folder states kept the provider id of their copy.
				migrationFixtureSQL(t, db, `DROP INDEX idx_message_folder_state_remote_message; ALTER TABLE message_folder_state DROP COLUMN remote_message_id; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(117)`)
				version = 117
			}
			if mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before outgoing mail could go over JMAP; the rows are the same.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(116)`)
				version = 116
			}
			if mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before queued changes could belong to JMAP accounts; the rows are the same.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(115)`)
				version = 115
			}
			if mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before plaintext exceptions could name HTTP; the rows are the same.
				migrationFixtureSQL(t, db, `DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(114)`)
				version = 114
			}
			if mode != "shared-114" && mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before accounts kept a JMAP session URL.
				migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN jmap_session_url; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(113)`)
				version = 113
			}
			if mode != "shared-113" && mode != "shared-114" && mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before Gofer read mail for invitations.
				migrationFixtureSQL(t, db, `DROP TABLE calendar_invitation_messages; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(112)`)
				version = 112
			}
			if mode != "shared-112" && mode != "shared-113" && mode != "shared-114" && mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before events kept the provider's kind of event.
				migrationFixtureSQL(t, db, `ALTER TABLE calendar_events DROP COLUMN event_type; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(111)`)
				version = 111
			}
			if mode != "shared-111" && mode != "shared-112" && mode != "shared-113" && mode != "shared-114" && mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before events kept whether they are private.
				migrationFixtureSQL(t, db, `ALTER TABLE calendar_events DROP COLUMN is_private; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(110)`)
				version = 110
			}
			if mode != "shared-110" && mode != "shared-111" && mode != "shared-112" && mode != "shared-113" && mode != "shared-114" && mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				// Before events kept how they mark their time.
				migrationFixtureSQL(t, db, `ALTER TABLE calendar_events DROP COLUMN show_as; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(109)`)
				version = 109
			}
			if mode == "shared-108" {
				// Before events kept their reminder.
				migrationFixtureSQL(t, db, `ALTER TABLE calendar_events DROP COLUMN reminder_minutes; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(108)`)
				version = 108
			}
			if mode != "shared-108" && mode != "shared-109" && mode != "shared-110" && mode != "shared-111" && mode != "shared-112" && mode != "shared-113" && mode != "shared-114" && mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				migrationFixtureSQL(t, db, withoutFolderThreadTracking+`;
DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(107)`)
				version = 107
			}
			if mode != "shared-107" && mode != "shared-108" && mode != "shared-109" && mode != "shared-110" && mode != "shared-111" && mode != "shared-112" && mode != "shared-113" && mode != "shared-114" && mode != "shared-115" && mode != "shared-116" && mode != "shared-117" && mode != "shared-118" && mode != "shared-119" && mode != "shared-120" && mode != "shared-121" && mode != "shared-122" && mode != "shared-123" && mode != "shared-124" && mode != "shared-125" && mode != "shared-126" && mode != "shared-127" && mode != "shared-128" && mode != "shared-129" && mode != "shared-130" && mode != "shared-131" && mode != "shared-132" && mode != "shared-133" && mode != "shared-134" && mode != "shared-135" && mode != "shared-136" && mode != "shared-137" && mode != "shared-138" && mode != "shared-139" && mode != "shared-140" && mode != "shared-141" && mode != "shared-142" && mode != "shared-143" && mode != "shared-144" && mode != "shared-145" && mode != "shared-146" && mode != "shared-147" && mode != "shared-148" && mode != "shared-149" && mode != "shared-150" && mode != "shared-151" && mode != "shared-152" && mode != "shared-153" && mode != "shared-154" && mode != "shared-155" && mode != "shared-156" && mode != "shared-157" && mode != "shared-158" && mode != "shared-159" && mode != "shared-160" && mode != "shared-161" && mode != "shared-162" && mode != "shared-163" && mode != "shared-164" && mode != "shared-165" && mode != "shared-166" && mode != "shared-167" && mode != "shared-168" && mode != "shared-169" && mode != "shared-170" && mode != "shared-171" && mode != "shared-172" && mode != "shared-173" && mode != "shared-174" && mode != "shared-175" && mode != "shared-176" && mode != "shared-177" && mode != "shared-178" && mode != "shared-179" && mode != "shared-180" {
				version = 106
				if mode != "shared-106" {
					version = 105
				}
				if mode != "partial-105-claim" {
					migrationFixtureSQL(t, db, `ALTER TABLE calendar_response_requests DROP COLUMN claim_id`)
				}
				if mode == "main-105-no-push-table" {
					migrationFixtureSQL(t, db, `DROP TABLE web_push_subscriptions`)
				} else if version == 105 {
					migrationFixtureSQL(t, db, `ALTER TABLE web_push_subscriptions DROP COLUMN revision`)
				}
				if _, err := db.Write().Exec(`DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(?)`, version); err != nil {
					t.Fatal(err)
				}
			}
			migrationFixtureSQL(t, db, `INSERT INTO calendar_response_requests(user_id,source_id,remote_id,version,response) VALUES('alice','alice-calendar','original-resource','original-etag','accepted')`)
			if mode == "partial-105-claim" || mode == "shared-107" || mode == "shared-108" || mode == "shared-109" || mode == "shared-110" || mode == "shared-111" || mode == "shared-112" || mode == "shared-113" || mode == "shared-114" || mode == "shared-115" || mode == "shared-116" || mode == "shared-117" {
				migrationFixtureSQL(t, db, `UPDATE calendar_response_requests SET claim_id='original-nonce'`)
			}
			path := db.Path()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			report, err := InspectUserStorageMigration(t.Context(), path)
			if err != nil || report.SchemaVersion != version || report.TargetSchemaVersion != CurrentSchemaVersion {
				t.Fatal("supported shared schema rejected", report, err)
			}
			wantClaim := mode == "partial-105-claim" || mode == "shared-107" || mode == "shared-108" || mode == "shared-109" || mode == "shared-110" || mode == "shared-111" || mode == "shared-112" || mode == "shared-113" || mode == "shared-114" || mode == "shared-115" || mode == "shared-116" || mode == "shared-117" || mode == "shared-118" || mode == "shared-119" || mode == "shared-120" || mode == "shared-121" || mode == "shared-122" || mode == "shared-123" || mode == "shared-124" || mode == "shared-125" || mode == "shared-126" || mode == "shared-127" || mode == "shared-128" || mode == "shared-129" || mode == "shared-130" || mode == "shared-131" || mode == "shared-132" || mode == "shared-133" || mode == "shared-134" || mode == "shared-135" || mode == "shared-136" || mode == "shared-137" || mode == "shared-138" || mode == "shared-139" || mode == "shared-140" || mode == "shared-141" || mode == "shared-142" || mode == "shared-143" || mode == "shared-144" || mode == "shared-145" || mode == "shared-146" || mode == "shared-147" || mode == "shared-148" || mode == "shared-149" || mode == "shared-150" || mode == "shared-151" || mode == "shared-152" || mode == "shared-153" || mode == "shared-154" || mode == "shared-155" || mode == "shared-156" || mode == "shared-157" || mode == "shared-158" || mode == "shared-159" || mode == "shared-160" || mode == "shared-161" || mode == "shared-162" || mode == "shared-163" || mode == "shared-164" || mode == "shared-165" || mode == "shared-166" || mode == "shared-167" || mode == "shared-168" || mode == "shared-169" || mode == "shared-170" || mode == "shared-171" || mode == "shared-172" || mode == "shared-173" || mode == "shared-174" || mode == "shared-175" || mode == "shared-176" || mode == "shared-177" || mode == "shared-178" || mode == "shared-179" || mode == "shared-180"
			foundResponse := false
			for _, table := range report.Tables {
				if table.Name == "calendar_response_requests" {
					foundResponse = true
					hasClaim := false
					for _, column := range table.Columns {
						if column == "claim_id" {
							hasClaim = true
						}
					}
					if hasClaim != wantClaim || table.Rows != 1 {
						t.Fatal("source claim shape misreported", table)
					}
				}
				if table.Name == "web_push_subscriptions" {
					hasRevision := false
					for _, column := range table.Columns {
						if column == "revision" {
							hasRevision = true
						}
					}
					if hasRevision != (version >= 106) {
						t.Fatal("source push shape misreported", table)
					}
				}
				if table.Name == "message_folder_state" && migrationHasColumn(table, "remote_message_id") != (version >= 118) {
					t.Fatal("source folder state shape misreported", table)
				}
			}
			if !foundResponse {
				t.Fatal("pending response omitted")
			}
			after, err := os.ReadFile(path)
			if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
				t.Fatal("historical shared source upgraded or changed", err)
			}
		})
	}
}

func TestUserStorageMigrationPreflightRejectsUnknownVersionsAndFalseUpgradeMarkers(t *testing.T) {
	for _, query := range []string{
		`DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(104)`,
		`DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(181)`,
		`DROP TRIGGER users_management_mail_login_setup_update; DROP TABLE mail_login_setups`,
		`DROP TABLE mail_logins`,
		`ALTER TABLE web_push_subscriptions DROP COLUMN session_id`,
		`ALTER TABLE web_push_subscriptions DROP COLUMN auth_version`,
		`ALTER TABLE accounts DROP COLUMN sync_paused`,
		`ALTER TABLE message_folder_state DROP COLUMN is_further_copy`,
		`DROP TABLE imap_folder_copies`,
		`DROP INDEX idx_messages_account_internet_msg_id; ALTER TABLE messages DROP COLUMN graph_mailbox`,
		`DROP TABLE folder_thread_dirty`,
		`DROP TABLE folder_conversation_dirty`,
		`DROP TABLE opened_messages`,
		`ALTER TABLE accounts DROP COLUMN keep_opened`,
		`ALTER TABLE calendar_response_requests DROP COLUMN claim_id`,
		`ALTER TABLE message_mutations DROP COLUMN target_flag_color`,
		`ALTER TABLE message_mutations DROP COLUMN target_flag_copy`,
		`DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(106); ALTER TABLE web_push_subscriptions DROP COLUMN revision`,
		`DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(106); ALTER TABLE calendar_response_requests DROP COLUMN claim_id; ALTER TABLE calendar_response_requests ADD COLUMN claim_id TEXT`,
	} {
		t.Run(query, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			migrationFixtureSQL(t, db, query)
			if _, err := InspectUserStorageMigration(t.Context(), db.Path()); !errors.Is(err, ErrUserStorageMigrationSource) {
				t.Fatal("unrecognized source accepted", err)
			}
		})
	}
}

// withoutFolderThreadTracking gives a current fixture the shape of a shared
// database from before schema version 108.
const withoutFolderThreadTracking = `
DROP TRIGGER folder_thread_track_state_insert;
DROP TRIGGER folder_thread_track_state_update;
DROP TRIGGER folder_thread_track_state_delete;
DROP TRIGGER folder_thread_track_message_update;
DROP TRIGGER folder_thread_track_message_delete;
DROP INDEX IF EXISTS idx_folder_state_folder_unread;
DROP INDEX idx_folder_thread_state_flags;
DROP TABLE folder_thread_dirty;
DROP TABLE IF EXISTS folder_conversation_dirty;`
