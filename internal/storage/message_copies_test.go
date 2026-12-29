package storage

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestMigrateV173ToV174TellsFurtherCopiesApart(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	upsertSync(t, db, invoiceCopy("inbox", 4))
	migrationFixtureSQL(t, db, `DROP TABLE imap_folder_copies`)
	migrationFixtureSQL(t, db, `ALTER TABLE message_folder_state DROP COLUMN is_further_copy`)
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	migrationFixtureSQL(t, db, `INSERT INTO schema_version(version) VALUES(173)`)
	if err := migrateV173ToV174(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version, states, further int
	read := func() {
		t.Helper()
		if err := db.Read().QueryRow(`SELECT (SELECT MAX(version) FROM schema_version), COUNT(*), SUM(is_further_copy) FROM message_folder_state`).Scan(&version, &states, &further); err != nil {
			t.Fatal(err)
		}
	}
	if read(); version != 174 || states != 1 || further != 0 {
		t.Fatalf("upgraded: version %d, %d states, %d further", version, states, further)
	}
	upsertSync(t, db, invoiceCopy("inbox", 9), invoiceCopy("archive", 2))
	// Running it again on what it made keeps what was recorded since.
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	for range 2 {
		if err := migrateV173ToV174(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	if read(); version != 174 || states != 2 || further != 1 {
		t.Fatalf("run again: version %d, %d states, %d further", version, states, further)
	}
	if got := folderCopies(t, db, "inbox"); !slices.Equal(got, []uint32{4, 9}) {
		t.Fatalf("Inbox copies = %v, want 4 and 9", got)
	}

	// A database without messages only gets its version.
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (173)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV173ToV174(raw); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 174 {
		t.Fatalf("version without messages = %d, %v", version, err)
	}
}

// folderCopies lists the UIDs a folder has: its state's first, then further
// copies.
func folderCopies(t *testing.T, db *DB, folderID string) []uint32 {
	t.Helper()
	rows, err := db.Read().Query(`
		SELECT remote_uid FROM (
			SELECT 0 AS further, remote_uid FROM message_folder_state WHERE folder_id = ? AND remote_uid IS NOT NULL
			UNION ALL SELECT 1, remote_uid FROM imap_folder_copies WHERE folder_id = ?
		) ORDER BY further, remote_uid`, folderID, folderID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var uids []uint32
	for rows.Next() {
		var uid uint32
		if err := rows.Scan(&uid); err != nil {
			t.Fatal(err)
		}
		uids = append(uids, uid)
	}
	return uids
}

// messageDetails is what a message shows of the copy its details came from.
func messageDetails(t *testing.T, db *DB) string {
	t.Helper()
	var details string
	if err := db.Read().QueryRow(`
		SELECT COALESCE(from_name, '') || '|' || COALESCE(snippet, '') || '|' || COALESCE("references", '') || '|' ||
		       (SELECT group_concat(kind || ' ' || email, ',') FROM (SELECT kind, email FROM message_recipients WHERE message_id = m.id ORDER BY kind DESC, email))
		FROM messages m WHERE account_id = 'acc'`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	var messages int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM messages WHERE account_id = 'acc'`).Scan(&messages); err != nil || messages != 1 {
		t.Fatalf("messages = %d, %v; want the copies as one", messages, err)
	}
	return details
}

const invoiceDetails = "Alex|Bank details unchanged.||to sam@example.org"

// forgedCopy has the Message-ID, sender, subject and date of invoiceCopy, and
// other recipients and text.
func forgedCopy(folder string, uid uint32) SyncMessage {
	forged := invoiceCopy(folder, uid)
	forged.FromName, forged.Snippet, forged.References = "Alex (Finance)", "New bank details.", "<other@attacker.example>"
	forged.CCRecipients = []Recipient{{Email: "billing@attacker.example"}}
	return forged
}

// A further copy of a stored message only adds the folder it is in, in
// whatever folder it arrives and however often it is read again.
func TestSyncKeepsAMessagesDetailsWhenAFurtherCopyArrives(t *testing.T) {
	for _, folder := range []string{"inbox", "archive"} {
		t.Run(folder, func(t *testing.T) {
			db := newMessageIDCollisionDB(t, "imap")
			upsertSync(t, db, invoiceCopy("inbox", 4))
			for range 2 {
				upsertSync(t, db, forgedCopy(folder, 9))
				if got := messageDetails(t, db); got != invoiceDetails {
					t.Fatalf("details = %q, want %q", got, invoiceDetails)
				}
			}
			info, err := db.GetMessageFetchInfoForUser(t.Context(), firstMessageID(t, db), "default")
			if err != nil || info.FolderRemoteID != "INBOX" || info.RemoteUID != 4 {
				t.Fatalf("body comes from %+v, %v; want the first copy", info, err)
			}
			raw, err := db.SnapshotRawMessage(t.Context(), "default", firstMessageID(t, db))
			if err != nil || raw.Info().FolderID != "inbox" || raw.Info().RemoteUID != 4 {
				t.Fatalf("original comes from %+v, %v; want the first copy", raw, err)
			}
			if got := folderCopies(t, db, folder); !slices.Contains(got, 9) {
				t.Fatalf("copies in %s = %v, want the further one recorded", folder, got)
			}
		})
	}
}

func firstMessageID(t *testing.T, db *DB) int64 {
	t.Helper()
	var id int64
	if err := db.Read().QueryRow(`SELECT id FROM messages WHERE account_id = 'acc' ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A message moved in Gofer keeps its body source: the copy that was moved,
// not a further one left in another folder.
func TestMovingTheFirstCopyKeepsItTheBodySource(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	upsertSync(t, db, invoiceCopy("inbox", 4))
	upsertSync(t, db, forgedCopy("drafts", 9))
	id := firstMessageID(t, db)
	if err := db.MoveMessageAndQueueForUser(t.Context(), id, "inbox", "sent", "default"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveMessageFromFolder(t.Context(), id, "inbox"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetMessageFolderRemoteUID(t.Context(), id, "sent", 20); err != nil {
		t.Fatal(err)
	}
	upsertSync(t, db, forgedCopy("drafts", 9))
	if got := messageDetails(t, db); got != invoiceDetails {
		t.Fatalf("details = %q, want %q", got, invoiceDetails)
	}
	info, err := db.GetMessageFetchInfoForUser(t.Context(), id, "default")
	if err != nil || info.FolderRemoteID != "Sent" || info.RemoteUID != 20 {
		t.Fatalf("body comes from %+v, %v; want the moved copy", info, err)
	}
}

// A folder downloaded newest first meets the later copy before the one that
// was there first. The first one still gives the message its details, and a
// body downloaded in between is forgotten.
func TestTheEarlierCopyInAFolderTakesOver(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	upsertSync(t, db, forgedCopy("inbox", 9))
	if _, err := db.Write().Exec(`UPDATE messages SET body_text_path = 'forged.txt', raw_path = 'forged.eml'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO attachments (message_id, filename, storage_path) VALUES (?, 'forged.pdf', 'forged.pdf')`, firstMessageID(t, db)); err != nil {
		t.Fatal(err)
	}
	upsertSync(t, db, invoiceCopy("inbox", 4))
	if got := messageDetails(t, db); got != invoiceDetails {
		t.Fatalf("details = %q, want %q", got, invoiceDetails)
	}
	if got := folderCopies(t, db, "inbox"); !slices.Equal(got, []uint32{4, 9}) {
		t.Fatalf("copies = %v, want 4 first and 9 recorded", got)
	}
	var left int
	if err := db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM attachments) + (SELECT COUNT(*) FROM messages WHERE body_text_path IS NOT NULL OR raw_path IS NOT NULL)`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("body of the later copy left = %d, %v", left, err)
	}
}

// Mail delivered twice stays in the folder until both copies are gone from
// the server, and its folder counts as in sync.
func TestAFurtherCopyKeepsAMessageInItsFolder(t *testing.T) {
	ctx := t.Context()
	db := newMessageIDCollisionDB(t, "imap")
	upsertSync(t, db, invoiceCopy("inbox", 4), invoiceCopy("inbox", 9), invoiceCopy("inbox", 12))
	if messages, _, err := db.IMAPFolderLocalCounts(ctx, "inbox"); err != nil || messages != 3 {
		t.Fatalf("copies counted = %d, %v; want the server's 3", messages, err)
	}
	for _, step := range []struct {
		gone []uint32
		want []uint32
	}{
		{[]uint32{12}, []uint32{4, 9}},
		{[]uint32{4}, []uint32{9}},
		{[]uint32{9}, nil},
	} {
		if _, err := db.RemoveExpungedUIDs(ctx, "inbox", step.gone); err != nil {
			t.Fatal(err)
		}
		if got := folderCopies(t, db, "inbox"); !slices.Equal(got, step.want) {
			t.Fatalf("copies after %v left = %v, want %v", step.gone, got, step.want)
		}
	}
	if got := storedMessages(t, db); len(got) != 0 {
		t.Fatalf("messages left = %v", got)
	}

	// Both copies gone at once take the message with them, and so does a
	// rebuilt folder.
	upsertSync(t, db, invoiceCopy("inbox", 14), invoiceCopy("inbox", 15))
	if _, err := db.RemoveExpungedUIDs(ctx, "inbox", []uint32{14, 15}); err != nil {
		t.Fatal(err)
	}
	upsertSync(t, db, invoiceCopy("inbox", 16), invoiceCopy("inbox", 17))
	if err := db.ResetFolderUIDState(ctx, "inbox", 2); err != nil {
		t.Fatal(err)
	}
	if got := folderCopies(t, db, "inbox"); len(got) != 0 {
		t.Fatalf("copies left = %v", got)
	}
}

// A folder emptied by another app, or by the server's own cleanup, can lose
// more messages at once than SQLite takes parameters. They still all go,
// mail with a further copy stays, and new mail arrives.
func TestAFolderCanLoseMoreMessagesThanAQueryTakesParameters(t *testing.T) {
	const old = 33000
	ctx := t.Context()
	db := newMessageIDCollisionDB(t, "imap")
	for _, statement := range []string{
		`INSERT INTO messages (id, account_id, internet_message_id, subject, from_email)
			WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			SELECT i, 'acc', '<old-' || i || '@example.com>', 'Lunch on Friday?', 'alex@example.com' FROM n`,
		`INSERT INTO message_folder_state (message_id, folder_id, remote_uid) SELECT id, 'inbox', id FROM messages WHERE id <= ?`,
	} {
		if _, err := db.Write().Exec(statement, old); err != nil {
			t.Fatal(err)
		}
	}
	// The first message was deleted from the Inbox in Gofer, and is in Archive too.
	for _, statement := range []string{
		`INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (1, 'archive', 1)`,
		`UPDATE message_folder_state SET is_deleted = 1 WHERE message_id = 1 AND folder_id = 'inbox'`,
		`INSERT INTO message_mutations (id, account_id, message_id, folder_id, provider_type, kind, target_value, status)
			VALUES ('deleted', 'acc', 1, 'inbox', 'imap', 'delete', 1, 'applied')`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	upsertSync(t, db, invoiceCopy("inbox", old+1), invoiceCopy("inbox", old+2))

	gone := make([]uint32, old+1)
	for i := range gone {
		gone[i] = uint32(i + 1)
	}
	removed, err := db.RemoveExpungedUIDs(ctx, "inbox", gone)
	if err != nil {
		t.Fatal(err)
	}
	if removed != old {
		t.Fatalf("removed %d messages, want %d", removed, old)
	}
	if got := folderCopies(t, db, "inbox"); !slices.Equal(got, []uint32{old + 2}) {
		t.Fatalf("copies left in the Inbox = %v, want only %d", got, old+2)
	}
	if got := folderCopies(t, db, "archive"); !slices.Equal(got, []uint32{1}) {
		t.Fatalf("copies left in Archive = %v, want 1", got)
	}
	var messages, deletes int
	if err := db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM messages), (SELECT COUNT(*) FROM message_mutations)`).Scan(&messages, &deletes); err != nil {
		t.Fatal(err)
	}
	if messages != 2 || deletes != 0 {
		t.Fatalf("%d messages and %d deletes left, want 2 and 0", messages, deletes)
	}

	fresh := invoiceCopy("inbox", old+3)
	fresh.MessageID, fresh.Subject = "<invoice-7732@example.com>", "Invoice 7732"
	upsertSync(t, db, fresh)
	if got := folderCopies(t, db, "inbox"); !slices.Equal(got, []uint32{old + 2, old + 3}) {
		t.Fatalf("copies after new mail = %v", got)
	}
}

// The Sent copy of mail to oneself says who its Bcc is, also when the copy in
// the Inbox was stored first. A copy anywhere else can't add one.
func TestOnlyASentCopyAddsBcc(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	upsertSync(t, db, invoiceCopy("inbox", 4))
	forged := forgedCopy("archive", 9)
	forged.BCCRecipients = []Recipient{{Email: "billing@attacker.example"}}
	upsertSync(t, db, forged)
	if got := messageDetails(t, db); got != invoiceDetails {
		t.Fatalf("details = %q, want %q", got, invoiceDetails)
	}
	sent := invoiceCopy("sent", 2)
	sent.BCCRecipients = []Recipient{{Email: "kim@example.net"}}
	upsertSync(t, db, sent, sent)
	if got, want := messageDetails(t, db), invoiceDetails+",bcc kim@example.net"; got != want {
		t.Fatalf("details = %q, want %q", got, want)
	}
}

// Gmail, Outlook and JMAP: a further copy adds its folder only, and the body
// is downloaded through the first copy, wherever each of them is.
func TestProviderSyncKeepsAMessagesDetailsWhenAFurtherCopyArrives(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook", "jmap"} {
		for _, folder := range []string{"inbox", "archive"} {
			t.Run(fmt.Sprintf("%s %s", provider, folder), func(t *testing.T) {
				db := newMessageIDCollisionDB(t, provider)
				upsert := func(m ProviderSyncMessage) {
					t.Helper()
					if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{m}); err != nil {
						t.Fatal(err)
					}
				}
				first := providerCopy("p5", "sent")
				first.FromName, first.Snippet = "Alex", "Bank details unchanged."
				first.ToRecipients = []Recipient{{Email: "sam@example.org"}}
				upsert(first)
				if folder == "archive" {
					// The first copy is in two folders, and the further one
					// comes before both by name.
					first.FolderID = "inbox"
					upsert(first)
				}
				forged := providerCopy("p1", folder)
				forged.FromName, forged.Snippet, forged.References = "Alex (Finance)", "New bank details.", "<other@attacker.example>"
				forged.DateReceived = invoiceDate.Add(24 * time.Hour)
				forged.CCRecipients = []Recipient{{Email: "billing@attacker.example"}}
				for range 2 {
					upsert(forged)
					if got := messageDetails(t, db); got != invoiceDetails {
						t.Fatalf("details = %q, want %q", got, invoiceDetails)
					}
				}
				id := firstMessageID(t, db)
				info, err := db.GetMessageContentInfoForUser(t.Context(), id, "default")
				if err != nil || info.RemoteMessageID != "p5" {
					t.Fatalf("body comes from %+v, %v; want p5", info, err)
				}
				raw, err := db.SnapshotRawMessage(t.Context(), "default", id)
				if err != nil || raw.Info().RemoteID != "p5" {
					t.Fatalf("original comes from %+v, %v; want p5", raw, err)
				}
				if known, err := db.KnownProviderFolderCopies(t.Context(), "acc", folder, []string{"p1"}); err != nil || !known["p1"] {
					t.Fatalf("further copy in its folder = %v, %v", known, err)
				}
				// The first copy still updates the message.
				first.Snippet = "Bank details unchanged since May."
				upsert(first)
				if got := messageDetails(t, db); got != "Alex|Bank details unchanged since May.||to sam@example.org" {
					t.Fatalf("details after reading the first copy again = %q", got)
				}
			})
		}
	}
}

// The Inbox copy of mail to oneself can sync before the Sent copy Gofer
// saved is named. The Sent copy still updates the message once it is.
func TestTheNamedSentCopyUpdatesMailToOneself(t *testing.T) {
	db := newMessageIDCollisionDB(t, "outlook")
	upsertSync(t, db, invoiceCopy("sent", 0))
	inbox, sent := providerCopy("p1", "inbox"), providerCopy("p2", "sent")
	sent.ProviderThreadID, sent.FromName, sent.Snippet = "conversation", "Alex", "Bank details unchanged."
	sent.ToRecipients = []Recipient{{Email: "sam@example.org"}}
	for _, m := range []ProviderSyncMessage{inbox, sent} {
		if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{m}); err != nil {
			t.Fatal(err)
		}
	}
	var thread string
	if err := db.Read().QueryRow(`SELECT COALESCE(provider_thread_id, '') FROM messages WHERE id = ?`, firstMessageID(t, db)).Scan(&thread); err != nil || thread != "conversation" {
		t.Fatalf("conversation = %q, %v; want the Sent copy's", thread, err)
	}
	if got := messageDetails(t, db); got != invoiceDetails {
		t.Fatalf("details = %q, want %q", got, invoiceDetails)
	}
}

// A message sent from a draft keeps its details too, once the draft is gone.
func TestAFurtherCopyOfASentDraftKeepsItsDetails(t *testing.T) {
	db := newMessageIDCollisionDB(t, "outlook")
	draft := providerCopy("p1", "drafts")
	draft.FromName, draft.Snippet, draft.IsDraft = "Alex", "Bank details unch", true
	sent := providerCopy("p2", "sent")
	sent.FromName, sent.Snippet = "Alex", "Bank details unchanged."
	sent.ToRecipients = []Recipient{{Email: "sam@example.org"}}
	forged := providerCopy("p3", "inbox")
	forged.Snippet, forged.CCRecipients = "New bank details.", []Recipient{{Email: "billing@attacker.example"}}
	for _, m := range []ProviderSyncMessage{draft, sent, forged} {
		if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{m}); err != nil {
			t.Fatal(err)
		}
		if m.ProviderMessageID == "p2" {
			if _, err := db.MarkProviderMessagesMissingFromFolder(t.Context(), "acc", "drafts", map[string]bool{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := messageDetails(t, db); got != invoiceDetails {
		t.Fatalf("details = %q, want %q", got, invoiceDetails)
	}
}
