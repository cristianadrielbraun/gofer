package storage

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

const (
	// DeletedFolderStateRetentionPeriod is how long a folder state marked
	// deleted is kept before the retention pass removes it.
	DeletedFolderStateRetentionPeriod = 30 * 24 * time.Hour
	deletedFolderStateBatchSize       = 1000
	// Messages created this recently stay, in case their folder state is
	// still being written.
	folderlessMessageMinAge    = 24 * time.Hour
	folderlessMessageBatchSize = 500
	emptyThreadBatchSize       = 20000
	// Leftovers are looked for this many rows at a time on a read
	// connection, and removed this many at a time on the writer.
	retentionScanRows   = 2000
	retentionWriteChunk = 200
)

// message_folder_state.deleted_at is when a folder state was marked deleted,
// so marked states can be let go once they are old. Triggers keep it in step
// with is_deleted on every path: marking sets it, unmarking clears it, and
// marking a state that is already marked keeps the first time.
//
// The same statements are in schema.sql for new databases.
const folderStateDeletedAtSchema = `
CREATE TRIGGER IF NOT EXISTS message_folder_state_deleted_at_insert
AFTER INSERT ON message_folder_state
WHEN NEW.is_deleted = 1 AND NEW.deleted_at IS NULL
BEGIN
    UPDATE message_folder_state SET deleted_at = CURRENT_TIMESTAMP
    WHERE message_id = NEW.message_id AND folder_id = NEW.folder_id;
END;

CREATE TRIGGER IF NOT EXISTS message_folder_state_deleted_at_update
AFTER UPDATE OF is_deleted ON message_folder_state
WHEN OLD.is_deleted IS NOT NEW.is_deleted
BEGIN
    UPDATE message_folder_state
    SET deleted_at = CASE WHEN NEW.is_deleted = 1 THEN CURRENT_TIMESTAMP END
    WHERE message_id = NEW.message_id AND folder_id = NEW.folder_id;
END;

CREATE INDEX IF NOT EXISTS idx_message_folder_state_deleted_at
ON message_folder_state(deleted_at) WHERE is_deleted = 1;
`

// migrateV125ToV126 records when folder states were marked deleted. States
// already marked count from the upgrade, so none is let go sooner than one
// marked after it.
func migrateV125ToV126(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 126 {
		return nil
	}
	exists, err := tableExistsTx(tx, "message_folder_state")
	if err != nil {
		return err
	}
	if exists {
		exists, err = columnExistsTx(tx, "message_folder_state", "is_deleted")
		if err != nil {
			return err
		}
	}
	// Some historical databases checked by upgrade tests hold only the
	// authentication tables, or folder states from before is_deleted.
	if exists {
		present, err := columnExistsTx(tx, "message_folder_state", "deleted_at")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE message_folder_state ADD COLUMN deleted_at DATETIME`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE message_folder_state SET deleted_at = CURRENT_TIMESTAMP WHERE is_deleted = 1 AND deleted_at IS NULL`); err != nil {
			return err
		}
		if _, err := tx.Exec(folderStateDeletedAtSchema); err != nil {
			return err
		}
	}
	if err := markSchemaVersion(tx, 126); err != nil {
		return err
	}
	return tx.Commit()
}

// pruneDeletedFolderStatesTx removes up to batch folder states marked deleted
// before cutoff. States still holding a server UID stay, and so do states of
// messages with queued or applied changes or a local draft, because those
// read the marked states.
func pruneDeletedFolderStatesTx(ctx context.Context, tx *sql.Tx, cutoff time.Time, batch int) (int, error) {
	result, err := tx.ExecContext(ctx, `
		DELETE FROM message_folder_state
		WHERE rowid IN (
			SELECT mfs.rowid
			FROM message_folder_state mfs
			WHERE mfs.is_deleted = 1
			  AND mfs.deleted_at < ?
			  AND mfs.remote_uid IS NULL
			  AND NOT EXISTS (SELECT 1 FROM message_mutations mm WHERE mm.message_id = mfs.message_id)
			  AND NOT EXISTS (SELECT 1 FROM label_mutation_queue lmq WHERE lmq.message_id = mfs.message_id)
			  AND NOT EXISTS (SELECT 1 FROM imap_draft_states ids WHERE ids.local_message_id = mfs.message_id)
			ORDER BY mfs.deleted_at
			LIMIT ?
		)`, cutoff.UTC().Format("2006-01-02 15:04:05"), batch)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}

// pruneFolderlessMessages removes up to limit messages that are in no folder
// at all, such as ones whose marked states were let go, and drops them from
// search. Messages with queued or applied changes, a local draft or a send
// stay, and so do messages created within the last day.
//
// It walks the messages a window at a time on a read connection, and removes
// what each window turns up in short write transactions that check every
// message again, so the writer is never held while the table is read.
func (db *DB) pruneFolderlessMessages(ctx context.Context, now time.Time, limit int, guard func(*sql.Tx) error) (int, error) {
	cutoff := now.Add(-folderlessMessageMinAge).UTC().Format("2006-01-02 15:04:05")
	removed := 0
	var after int64
	for removed < limit {
		// The CASE reads created_at only for messages in no folder, which
		// keeps the walk to the start of each row.
		last, candidates, err := retentionScanWindow(ctx, db.Read(), `
			SELECT m.id, CASE
				WHEN EXISTS (SELECT 1 FROM message_folder_state mfs WHERE mfs.message_id = m.id) THEN 0
				WHEN m.created_at < ? THEN 1
				ELSE 0 END
			FROM messages m
			WHERE m.id > ?
			ORDER BY m.id
			LIMIT ?`, cutoff, after)
		if err != nil || last == 0 {
			return removed, err
		}
		after = last
		for len(candidates) > 0 && removed < limit {
			chunk := candidates[:min(len(candidates), retentionWriteChunk, limit-removed)]
			candidates = candidates[len(chunk):]
			n, err := db.retentionWrite(ctx, guard, func(tx *sql.Tx) (int, error) {
				return db.pruneFolderlessMessagesTx(ctx, tx, cutoff, chunk)
			})
			removed += n
			if err != nil {
				return removed, err
			}
		}
	}
	return removed, nil
}

// pruneFolderlessMessagesTx removes those of ids that are still in no folder
// and still have nothing that keeps them; see pruneFolderlessMessages.
func (db *DB) pruneFolderlessMessagesTx(ctx context.Context, tx *sql.Tx, cutoff string, ids []int64) (int, error) {
	args := make([]any, 0, len(ids)+1)
	args = append(args, cutoff)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT m.id, m.account_id, COALESCE(m.thread_id, '')
		FROM messages m
		WHERE m.created_at < ?
		  AND m.id IN (?`+strings.Repeat(",?", len(ids)-1)+`)
		  AND NOT EXISTS (SELECT 1 FROM message_folder_state mfs WHERE mfs.message_id = m.id)
		  AND NOT EXISTS (SELECT 1 FROM message_mutations mm WHERE mm.message_id = m.id)
		  AND NOT EXISTS (SELECT 1 FROM label_mutation_queue lmq WHERE lmq.message_id = m.id)
		  AND NOT EXISTS (SELECT 1 FROM imap_draft_states ids WHERE ids.local_message_id = m.id)
		  AND NOT EXISTS (SELECT 1 FROM outgoing_sends os WHERE os.message_id = m.id)
		ORDER BY m.id`, args...)
	if err != nil {
		return 0, err
	}
	var gone []int64
	threads := make(pendingThreadTotals)
	for rows.Next() {
		var id int64
		var thread threadRef
		if err := rows.Scan(&id, &thread.accountID, &thread.threadID); err != nil {
			rows.Close()
			return 0, err
		}
		gone = append(gone, id)
		if thread.threadID != "" {
			threads[thread] = struct{}{}
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if len(gone) == 0 {
		return 0, nil
	}
	args = args[:0]
	for _, id := range gone {
		args = append(args, id)
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id IN (?`+strings.Repeat(",?", len(gone)-1)+`)`, args...)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, gone); err != nil {
		return 0, err
	}
	if err := db.flushThreadTotalsTx(ctx, tx, threads); err != nil {
		return 0, err
	}
	return int(n), nil
}

// pruneEmptyThreads removes up to limit threads no message belongs to any
// more. Earlier versions left one behind each time a conversation was synced
// again, and whenever a thread lost its last message. Like
// pruneFolderlessMessages, it looks for them on a read connection and
// removes them in short write transactions that check each one again.
func (db *DB) pruneEmptyThreads(ctx context.Context, limit int, guard func(*sql.Tx) error) (int, error) {
	removed := 0
	var after int64
	for removed < limit {
		last, candidates, err := retentionScanWindow(ctx, db.Read(), `
			SELECT t.rowid, NOT EXISTS (SELECT 1 FROM messages m WHERE m.account_id = t.account_id AND m.thread_id = t.id)
			FROM threads t
			WHERE t.rowid > ?
			ORDER BY t.rowid
			LIMIT ?`, after)
		if err != nil || last == 0 {
			return removed, err
		}
		after = last
		for len(candidates) > 0 && removed < limit {
			chunk := candidates[:min(len(candidates), retentionWriteChunk, limit-removed)]
			candidates = candidates[len(chunk):]
			n, err := db.retentionWrite(ctx, guard, func(tx *sql.Tx) (int, error) {
				args := make([]any, len(chunk))
				for i, id := range chunk {
					args[i] = id
				}
				result, err := tx.ExecContext(ctx, `
					DELETE FROM threads
					WHERE rowid IN (?`+strings.Repeat(",?", len(chunk)-1)+`)
					  AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.account_id = threads.account_id AND m.thread_id = threads.id)`, args...)
				if err != nil {
					return 0, err
				}
				n, err := result.RowsAffected()
				return int(n), err
			})
			removed += n
			if err != nil {
				return removed, err
			}
		}
	}
	return removed, nil
}

// retentionScanWindow runs query, which selects a row id and whether the row
// is a candidate from the rows after a given id, with args and then
// retentionScanRows as the row limit. It returns the window's last row id, 0
// when there are no more rows, and the candidates' ids.
func retentionScanWindow(ctx context.Context, read *sql.DB, query string, args ...any) (int64, []int64, error) {
	rows, err := read.QueryContext(ctx, query, append(args, retentionScanRows)...)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var last int64
	var candidates []int64
	for rows.Next() {
		var id int64
		var candidate bool
		if err := rows.Scan(&id, &candidate); err != nil {
			return 0, nil, err
		}
		last = id
		if candidate {
			candidates = append(candidates, id)
		}
	}
	return last, candidates, rows.Err()
}
