package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// searchAttachmentNamesSQL is a message's attachment names as the search
// index keeps them: real attachments only. An inline image is part of the
// body, so its file name, such as a signature's image001.png, isn't one.
const searchAttachmentNamesSQL = `COALESCE((SELECT group_concat(att.filename, ' ') FROM attachments att WHERE att.message_id = message_search.rowid AND COALESCE(att.inline, 0) = 0), '')`

// EnsureSearchAttachmentNames corrects search index entries made when inline
// images' names were indexed as attachment names. It rewrites only entries
// that still differ, so once the index is right it changes nothing.
//
// It looks for them a window of messages at a time on a read connection and
// corrects each window's in one short write, so other writes, such as a
// sign-in, don't wait while it reads.
func (db *DB) EnsureSearchAttachmentNames(ctx context.Context) error {
	var after int64
	for {
		ids, err := messagesWithInlineAttachments(ctx, db.Read(), after)
		if err != nil {
			return fmt.Errorf("correct search attachment names: %w", err)
		}
		if len(ids) == 0 {
			return nil
		}
		after = ids[len(ids)-1]
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		in := `(?` + strings.Repeat(",?", len(ids)-1) + `)`
		var stale bool
		if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM message_search WHERE rowid IN `+in+`
			AND attachment_names IS NOT `+searchAttachmentNamesSQL+`)`, args...).Scan(&stale); err != nil {
			return fmt.Errorf("correct search attachment names: %w", err)
		}
		if !stale {
			continue
		}
		if _, err := db.Write().ExecContext(ctx, `UPDATE message_search SET attachment_names = `+searchAttachmentNamesSQL+`
			WHERE rowid IN `+in+` AND attachment_names IS NOT `+searchAttachmentNamesSQL, args...); err != nil {
			return fmt.Errorf("correct search attachment names: %w", err)
		}
	}
}

// messagesWithInlineAttachments returns the ids of up to searchFixWindow
// messages after after that have an inline image, in order.
func messagesWithInlineAttachments(ctx context.Context, read *sql.DB, after int64) ([]int64, error) {
	rows, err := read.QueryContext(ctx, `SELECT DISTINCT message_id FROM attachments
		WHERE message_id > ? AND COALESCE(inline, 0) = 1
		ORDER BY message_id LIMIT ?`, after, searchFixWindow)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// searchFixWindow is how many messages EnsureSearchAttachmentNames checks,
// and at most corrects in one write, at a time.
const searchFixWindow = 200

// EnsureUserSearchIndexForStartup runs EnsureSearchAttachmentNames on one
// owner's store during the startup sweep.
func (r *AccountRouting) EnsureUserSearchIndexForStartup(ctx context.Context, owner string) error {
	return r.withStartupStore(ctx, owner, func(db *DB) error {
		return db.EnsureSearchAttachmentNames(ctx)
	})
}
