package storage

import (
	"context"
	"database/sql"
	"time"
)

// These values are deliberately code-level policy for now. If operators ever
// need different retention windows, that should be a separate, auditable
// setting rather than an implicit environment override.
const (
	OutgoingSendRetentionPeriod         = 30 * 24 * time.Hour
	CanceledOutgoingSendRetentionPeriod = 30 * 24 * time.Hour
	RetentionBatchSize                  = 100
)

// DurableJobPruneResult is the aggregate result of one bounded maintenance
// pass. A zero result means that the next pass can stop.
type DurableJobPruneResult struct {
	OutgoingSends       int
	MessageMutations    int
	IMAPDraftOperations int
	LabelMutations      int
	FolderStates        int
	Messages            int
	Threads             int
}

func (r DurableJobPruneResult) Total() int {
	return r.OutgoingSends + r.MessageMutations + r.IMAPDraftOperations + r.LabelMutations + r.FolderStates + r.Messages + r.Threads
}

// PruneDurableMailJobs removes only terminal rows whose provider work is
// already complete and whose payload has been released. It intentionally does
// not age out failed, ambiguous, or in-flight work: those rows are still part
// of recovery and user-visible diagnostics.
//
// Each step of a call writes in its own short transaction, and leftovers are
// looked for on the read connections, so a sign-in or any other write waits
// for one small step at most. On error, what earlier steps removed stays
// removed and is counted in the result.
func (db *DB) PruneDurableMailJobs(ctx context.Context, now time.Time, batch int) (DurableJobPruneResult, error) {
	return db.pruneDurableMailJobs(ctx, now, batch, nil)
}

func (db *DB) pruneDurableMailJobs(ctx context.Context, now time.Time, batch int, guard func(*sql.Tx) error) (DurableJobPruneResult, error) {
	if batch <= 0 {
		batch = RetentionBatchSize
	}
	now = now.UTC()
	completedCutoff := now.Add(-OutgoingSendRetentionPeriod)
	canceledCutoff := now.Add(-CanceledOutgoingSendRetentionPeriod)

	providerDraftBarrier := ""
	if db.userMailDelivery {
		providerDraftBarrier = ` AND NOT EXISTS (SELECT 1 FROM gofer_provider_draft_operations draft_op WHERE draft_op.account_id=os.account_id AND draft_op.draft_key=os.draft_id)`
	}

	var result DurableJobPruneResult
	var err error
	result.OutgoingSends, err = db.retentionWrite(ctx, guard, func(tx *sql.Tx) (int, error) {
		deleteResult, err := tx.ExecContext(ctx, `
		DELETE FROM outgoing_sends
		WHERE id IN (
			SELECT os.id
			FROM outgoing_sends os
			WHERE (
				(os.status = ?
				 AND os.sent_copy_status IN (?, ?)
				 AND os.updated_at < ?
				 AND os.locked_at IS NULL
				 AND os.sent_copy_locked_at IS NULL
				 AND (os.mime_data IS NULL OR length(os.mime_data) = 0)
				 AND (length(COALESCE(os.message_json, '')) = 0 OR `+outgoingCalendarReceiptSQL+`))
				OR
				(os.status = ?
				 AND os.updated_at < ?
				 AND os.locked_at IS NULL
				 AND os.sent_copy_locked_at IS NULL)
			)
			AND NOT EXISTS (
				SELECT 1 FROM calendar_reply_jobs reply_job
				WHERE reply_job.id = os.id AND reply_job.state IN ('pending', 'conflict')
			)
			AND NOT EXISTS (
				SELECT 1
				FROM imap_draft_operations draft_op
				WHERE draft_op.account_id = os.account_id
				  AND draft_op.draft_key = os.draft_id
				  AND draft_op.status IN ('pending', 'syncing', 'failed', 'ambiguous')
			)
			`+providerDraftBarrier+`
			ORDER BY os.updated_at ASC, os.id ASC
			LIMIT ?
		)`,
			OutgoingSendSent, SentCopyNotRequired, SentCopyComplete, completedCutoff,
			OutgoingSendCanceled, canceledCutoff, batch)
		if err != nil {
			return 0, err
		}
		deleted, err := deleteResult.RowsAffected()
		return int(deleted), err
	})
	if err != nil {
		return result, err
	}
	result.FolderStates, err = db.retentionWrite(ctx, guard, func(tx *sql.Tx) (int, error) {
		return pruneDeletedFolderStatesTx(ctx, tx, now.Add(-DeletedFolderStateRetentionPeriod), deletedFolderStateBatchSize)
	})
	if err != nil {
		return result, err
	}
	if result.Messages, err = db.pruneFolderlessMessages(ctx, now, folderlessMessageBatchSize, guard); err != nil {
		return result, err
	}
	result.Threads, err = db.pruneEmptyThreads(ctx, emptyThreadBatchSize, guard)
	return result, err
}

// retentionWrite runs one step of maintenance in its own write transaction,
// with guard checked once the writer is held and again before committing.
// It returns what step removed.
func (db *DB) retentionWrite(ctx context.Context, guard func(*sql.Tx) error, step func(*sql.Tx) (int, error)) (int, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return 0, err
		}
	}
	n, err := step(tx)
	if err != nil {
		return 0, err
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}
