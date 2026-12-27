package storage

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// seedSharedCopies stores a message that is in both the account's Inbox and a
// shared mailbox's, each copy with its own id on a JMAP server, and returns
// its row.
func seedSharedCopies(t *testing.T, db *DB) int64 {
	t.Helper()
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, email_address, provider) VALUES ('acc', 'default', 'alex@example.com', 'jmap')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "own-inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "mb-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "team-inbox", AccountID: "acc", RemoteID: "team/INBOX", ProviderRemoteID: "mb-team", Name: "Inbox", Role: "custom", Selectable: true, SharedMailbox: "team@example.com", SharedRole: "inbox"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 10, 0, 0, 0, time.UTC)
	ids, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{
		{AccountID: "acc", FolderID: "own-inbox", ProviderMessageID: "email-own", InternetMessageID: "<plans@example.com>", Subject: "Plans", DateSent: now},
		{AccountID: "acc", FolderID: "team-inbox", ProviderMessageID: "email-team", InternetMessageID: "<plans@example.com>", Subject: "Plans", DateSent: now},
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids["email-own"]
}

func limitedTo(ctx context.Context, mailboxes ...string) context.Context {
	return WithMailboxLimit(ctx, func(string) []string { return mailboxes })
}

// A caller limited to some mailboxes marks only the copies there, here and on
// the server; one without a limit, or that reaches every copy, marks them all.
func TestMailboxLimitMarksOnlyTheReachableCopies(t *testing.T) {
	both := map[string]string{"own-inbox": "email-own", "team-inbox": "email-team"}
	for _, tc := range []struct {
		name string
		ctx  func(context.Context) context.Context
		want map[string]string // the copies changed, with their ids on the server
	}{
		{"no limit", func(ctx context.Context) context.Context { return ctx }, both},
		{"every mailbox", func(ctx context.Context) context.Context { return limitedTo(ctx, "", "Team@example.com") }, both},
		{"its own mailbox", func(ctx context.Context) context.Context { return limitedTo(ctx, "") }, map[string]string{"own-inbox": "email-own"}},
		{"the shared mailbox", func(ctx context.Context) context.Context { return limitedTo(ctx, "team@example.com") }, map[string]string{"team-inbox": "email-team"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newContactsTestDB(t)
			id := seedSharedCopies(t, db)
			ctx := tc.ctx(t.Context())
			if err := db.SetMessageReadAndQueueForUser(ctx, id, true, "default"); err != nil {
				t.Fatal(err)
			}
			if err := db.SetMessageStarredAndQueueForUser(ctx, id, true, "default"); err != nil {
				t.Fatal(err)
			}
			for _, change := range []struct{ kind, column string }{{MessageMutationRead, "is_read"}, {MessageMutationStarred, "is_starred"}} {
				if got := queuedMutationTargets(t, db, id, change.kind); !maps.Equal(got, tc.want) {
					t.Errorf("%s changes = %v, want %v", change.kind, got, tc.want)
				}
				marked, err := db.queryStrings(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND `+change.column+` = 1 ORDER BY folder_id`, id)
				if want := slices.Sorted(maps.Keys(tc.want)); err != nil || !slices.Equal(marked, want) {
					t.Errorf("%s here in %v, %v, want %v", change.kind, marked, err, want)
				}
			}
		})
	}
}

// A copy the server hasn't named can't be told from the others there, so a
// limited change to it is refused rather than sent to another copy. A message
// with no copy in reach is refused as well.
func TestMailboxLimitRefusesWhatItCannotReach(t *testing.T) {
	db := newContactsTestDB(t)
	id := seedSharedCopies(t, db)
	if err := db.SetMessageReadAndQueue(limitedTo(t.Context(), "sales@example.com"), id, true); err == nil {
		t.Error("marked a message with no copy in reach")
	}
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE message_folder_state SET remote_message_id = NULL WHERE folder_id = 'team-inbox'`); err != nil {
		t.Fatal(err)
	}
	if err := db.SetMessageReadAndQueue(limitedTo(t.Context(), "team@example.com"), id, true); err == nil || !strings.Contains(err.Error(), "try again") {
		t.Errorf("marked a copy the server hasn't named: %v", err)
	}
	var changed int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM message_mutations) + (SELECT COUNT(*) FROM message_folder_state WHERE is_read = 1)`).Scan(&changed); err != nil || changed != 0 {
		t.Errorf("%d changes were made, %v", changed, err)
	}
}
