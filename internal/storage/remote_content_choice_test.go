package storage

import (
	"database/sql"
	"errors"
	"testing"
)

// Remote content shows without asking when the person allowed it for the
// message or its sender, or for all mail. Spam, mail without a sender, and
// blocked senders ask even with the setting for all mail.
func TestShowsRemoteContentFollowsTheSettingAndItsExceptions(t *testing.T) {
	const owned, foreign = int64(701), int64(702)
	always := func(t *testing.T, db *DB, user string) {
		t.Helper()
		if err := db.SetUISettings(t.Context(), user, map[string]string{RemoteImagesSetting: RemoteImagesAlways}); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(t *testing.T, db *DB, query string) {
		t.Helper()
		if _, err := db.Write().ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	block := func(t *testing.T, db *DB) {
		t.Helper()
		if err := db.BlockRemoteContentForSenderFromMessageForUser(t.Context(), owned, "default"); err != nil {
			t.Fatal(err)
		}
	}
	allow := func(t *testing.T, db *DB) {
		t.Helper()
		if err := db.AllowRemoteContentForMessageForUser(t.Context(), owned, "default"); err != nil {
			t.Fatal(err)
		}
	}
	const moveToSpam = `
		INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('owned-spam', 'owned-account', 'Junk', 'Junk', 'spam');
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (701, 'owned-spam', 9);
		DELETE FROM message_folder_state WHERE message_id = 701 AND folder_id = 'owned-inbox'`
	// A shared mailbox's folders keep the role "custom".
	const moveToSharedJunk = moveToSpam + `;
		UPDATE folders SET role = 'custom', shared_mailbox = 'team@example.com', shared_role = 'junk' WHERE id = 'owned-spam'`
	const moveToSharedInbox = moveToSpam + `;
		UPDATE folders SET role = 'custom', shared_mailbox = 'team@example.com', shared_role = 'inbox' WHERE id = 'owned-spam'`
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, db *DB)
		want  bool
	}{
		{"asks by default", func(*testing.T, *DB) {}, false},
		{"always", func(t *testing.T, db *DB) { always(t, db, "default") }, true},
		{"another person's setting", func(t *testing.T, db *DB) { always(t, db, "other") }, false},
		{"blocked sender", func(t *testing.T, db *DB) { always(t, db, "default"); block(t, db) }, false},
		{"message allowed after blocking its sender", func(t *testing.T, db *DB) { block(t, db); allow(t, db) }, true},
		{"spam", func(t *testing.T, db *DB) { always(t, db, "default"); exec(t, db, moveToSpam) }, false},
		{"a shared mailbox's junk", func(t *testing.T, db *DB) { always(t, db, "default"); exec(t, db, moveToSharedJunk) }, false},
		{"a shared mailbox's inbox", func(t *testing.T, db *DB) { always(t, db, "default"); exec(t, db, moveToSharedInbox) }, true},
		{"message allowed in spam", func(t *testing.T, db *DB) { exec(t, db, moveToSpam); allow(t, db) }, true},
		{"no sender", func(t *testing.T, db *DB) {
			always(t, db, "default")
			exec(t, db, `UPDATE messages SET from_email = '' WHERE id = 701`)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _, _ := seedUserScopedMessageMutationTest(t)
			tc.setup(t, db)
			if got := db.ShowsRemoteContentForUser(t.Context(), owned, "default"); got != tc.want {
				t.Fatalf("ShowsRemoteContentForUser() = %v, want %v", got, tc.want)
			}
			if db.ShowsRemoteContentForUser(t.Context(), foreign, "default") {
				t.Fatal("another person's message shows its remote content")
			}
		})
	}
}

// Blocking a sender takes back what the person allowed before, for the
// sender and for each of their messages, and nobody else's choices.
func TestBlockRemoteContentForSenderTakesBackEarlierChoices(t *testing.T) {
	ctx := t.Context()
	db, owned, foreign := seedUserScopedMessageMutationTest(t)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO messages (id, account_id, internet_message_id, thread_id, subject, from_email)
		VALUES (703, 'owned-account', '<second@example.com>', 'second', 'Second', 'Sender@Example.com'),
		       (704, 'owned-account', '<friend@example.com>', 'friend', 'Friend', 'friend@example.com')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{owned, 703} {
		if err := db.AllowRemoteContentForSenderFromMessageForUser(ctx, id, "default"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AllowRemoteContentForMessageForUser(ctx, 704, "default"); err != nil {
		t.Fatal(err)
	}
	if err := db.AllowRemoteContentForSenderFromMessageForUser(ctx, foreign, "other"); err != nil {
		t.Fatal(err)
	}

	for _, refused := range []struct {
		id   int64
		user string
	}{{foreign, "default"}, {999, "default"}, {owned, ""}} {
		if err := db.BlockRemoteContentForSenderFromMessageForUser(ctx, refused.id, refused.user); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("block from message %d for %q: %v, want sql.ErrNoRows", refused.id, refused.user, err)
		}
	}
	if !db.ShowsRemoteContentForUser(ctx, owned, "default") || !db.ShowsRemoteContentForUser(ctx, foreign, "other") {
		t.Fatal("a refused block changed an earlier choice")
	}

	if err := db.BlockRemoteContentForSenderFromMessageForUser(ctx, owned, "default"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{owned: false, 703: false, 704: true} {
		if got := db.ShowsRemoteContentForUser(ctx, id, "default"); got != want {
			t.Errorf("after blocking, message %d shows = %v, want %v", id, got, want)
		}
	}
	if !db.ShowsRemoteContentForUser(ctx, foreign, "other") {
		t.Error("blocking a sender changed another person's choice")
	}

	// "Always for this sender" is how a sender is allowed again.
	if err := db.AllowRemoteContentForSenderFromMessageForUser(ctx, owned, "default"); err != nil {
		t.Fatal(err)
	}
	if !db.ShowsRemoteContentForUser(ctx, 703, "default") {
		t.Error("a sender allowed again still asks")
	}
}
