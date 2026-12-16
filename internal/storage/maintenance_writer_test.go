package storage

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// seedMailboxWithLeftovers fills acct with messages, each in the Inbox and
// two to a conversation, plus folderless messages old enough to remove and
// empty conversations, so maintenance has a lot to read and a little to
// remove.
func seedMailboxWithLeftovers(t *testing.T, db *DB, messages, folderless, emptyThreads int) {
	t.Helper()
	old := time.Now().Add(-72 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO messages(id, account_id, subject, thread_id, created_at)
			SELECT i, 'acct', 'Lunch on Friday?', 'conversation-' || ((i - 1) / 2), ? FROM n`, []any{messages + folderless, old}},
		{`INSERT INTO threads(id, account_id, message_count)
			SELECT DISTINCT thread_id, 'acct', 2 FROM messages`, nil},
		{`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO message_folder_state(message_id, folder_id) SELECT i, 'box-inbox' FROM n`, []any{messages}},
		{`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO threads(id, account_id, message_count) SELECT 'empty-' || i, 'acct', 1 FROM n`, []any{emptyThreads}},
	} {
		if _, err := db.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// Maintenance reads the whole mailbox to find leftovers, but holds the one
// write connection only for short steps, so a sign-in or any other write
// isn't kept waiting while it reads (#201).
func TestRetentionHoldsTheWriterOnlyForShortSteps(t *testing.T) {
	db := newFolderThreadTestDB(t)
	seedMailboxWithLeftovers(t, db, 40000, 50, 50)

	// The guard runs once the writer is held and again just before each
	// commit, so the time between two calls is how long one step held it.
	var calls int
	var held, longest time.Duration
	var since time.Time
	guard := func(*sql.Tx) error {
		calls++
		if calls%2 == 1 {
			since = time.Now()
		} else {
			held = time.Since(since)
			longest = max(longest, held)
		}
		return nil
	}
	started := time.Now()
	result, err := db.pruneDurableMailJobs(t.Context(), time.Now(), RetentionBatchSize, guard)
	total := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	if result.Messages != 50 {
		t.Fatalf("removed %d messages, want the 50 in no folder", result.Messages)
	}
	if result.Threads != 50 {
		t.Fatalf("removed %d empty conversations, want 50", result.Threads)
	}
	// The 25 conversations of the removed messages went with them.
	if n := threadRowCount(t, db); n != 20000 {
		t.Fatalf("%d conversations left, want the 20000 with messages", n)
	}
	if longest*4 > total {
		t.Fatalf("one step held the writer for %s of the pass's %s", longest, total)
	}
}

// The search index fix reads on the read connections, so it doesn't wait
// for the writer, or hold it, when there is nothing to fix.
func TestSearchAttachmentNamesFixDoesNotNeedTheWriterToRead(t *testing.T) {
	db, _ := seedUserLabelTest(t, "imap")
	if _, err := db.Write().Exec(`INSERT INTO attachments(message_id,filename,content_type,size_bytes,inline,storage_path) VALUES
		(1,'signaturelogo.png','image/png',10,1,'a'),
		(1,'quarterlyreport.pdf','application/pdf',10,0,'b')`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureSearchAttachmentNames(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Another write is under way the whole time.
	tx, err := db.Write().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE accounts SET display_name = 'Alex' WHERE id = (SELECT id FROM accounts LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := db.EnsureSearchAttachmentNames(ctx); err != nil {
		t.Fatalf("checking a correct index waited for the writer: %v", err)
	}
}
