package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func seedMessageMutationTest(t *testing.T, provider string, folders []UpsertFolderInput) (*DB, int64) {
	t.Helper()
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, provider); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, folders); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	for i, folder := range folders {
		if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
			AccountID: "acc", FolderID: folder.ID, RemoteUID: uint32(i + 1),
			MessageID: "<mutation@example.com>", Subject: "Mutation", FromEmail: "sender@example.com",
			DateSent: time.Now(), IsRead: true,
		}}); err != nil {
			t.Fatalf("UpsertSyncMessages(%s) error = %v", folder.ID, err)
		}
	}
	messageID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<mutation@example.com>")
	if err != nil || messageID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", messageID, err)
	}
	return db, messageID
}

func TestIMAPMessageMutationsCoalescePerFolder(t *testing.T) {
	db, messageID := seedMessageMutationTest(t, "imap", []UpsertFolderInput{
		{ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "archive", AccountID: "acc", RemoteID: "Archive", Name: "Archive", Role: "archive", Selectable: true},
	})
	ctx := context.Background()
	if err := db.SetMessageReadAndQueue(ctx, messageID, false); err != nil {
		t.Fatalf("SetMessageReadAndQueue(false) error = %v", err)
	}
	rows, err := db.Read().Query(`SELECT id, folder_id, target_value FROM message_mutations ORDER BY folder_id`)
	if err != nil {
		t.Fatalf("query mutations: %v", err)
	}
	firstIDs := map[string]string{}
	for rows.Next() {
		var id, folderID string
		var target int
		if err := rows.Scan(&id, &folderID, &target); err != nil {
			t.Fatalf("scan mutation: %v", err)
		}
		if target != 0 {
			t.Fatalf("initial target for %s = %d, want unread", folderID, target)
		}
		firstIDs[folderID] = id
	}
	rows.Close()
	if len(firstIDs) != 2 || firstIDs["inbox"] == "" || firstIDs["archive"] == "" {
		t.Fatalf("IMAP mutation scopes = %#v", firstIDs)
	}

	if err := db.SetMessageReadAndQueue(ctx, messageID, true); err != nil {
		t.Fatalf("SetMessageReadAndQueue(true) error = %v", err)
	}
	rows, err = db.Read().Query(`SELECT id, folder_id, target_value, status, attempt_count FROM message_mutations ORDER BY folder_id`)
	if err != nil {
		t.Fatalf("query coalesced mutations: %v", err)
	}
	count := 0
	for rows.Next() {
		var id, folderID, status string
		var target, attempts int
		if err := rows.Scan(&id, &folderID, &target, &status, &attempts); err != nil {
			t.Fatalf("scan coalesced mutation: %v", err)
		}
		if id != firstIDs[folderID] || target != 1 || status != MessageMutationPending || attempts != 0 {
			t.Fatalf("coalesced mutation id=%q folder=%q target=%d status=%q attempts=%d", id, folderID, target, status, attempts)
		}
		count++
	}
	rows.Close()
	if count != 2 {
		t.Fatalf("coalesced mutation count = %d, want 2", count)
	}
	var unreadStates int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE message_id = ? AND is_read = 0`, messageID).Scan(&unreadStates); err != nil || unreadStates != 0 {
		t.Fatalf("local unread states = %d, %v", unreadStates, err)
	}
}

func TestProviderMessageMutationUsesOneGlobalScope(t *testing.T) {
	db, messageID := seedMessageMutationTest(t, MessageMutationProviderGmail, []UpsertFolderInput{
		{ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "archive", AccountID: "acc", RemoteID: "Archive", Name: "Archive", Role: "archive", Selectable: true},
	})
	if err := db.SetMessageStarredAndQueue(context.Background(), messageID, true); err != nil {
		t.Fatalf("SetMessageStarredAndQueue() error = %v", err)
	}
	var count int
	var folderID, provider string
	if err := db.Read().QueryRow(`SELECT COUNT(*), COALESCE(MAX(folder_id), ''), COALESCE(MAX(provider_type), '') FROM message_mutations`).Scan(&count, &folderID, &provider); err != nil {
		t.Fatalf("query provider mutation: %v", err)
	}
	if count != 1 || folderID != "" || provider != MessageMutationProviderGmail {
		t.Fatalf("provider mutation count=%d folder=%q provider=%q", count, folderID, provider)
	}
}

func seedMoveMutationTest(t *testing.T, provider string) (*DB, int64) {
	t.Helper()
	ctx := t.Context()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, provider); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "archive", AccountID: "acc", RemoteID: "Archive", ProviderRemoteID: "ARCHIVE", Name: "Archive", Role: "archive", Selectable: true},
		{ID: "projects", AccountID: "acc", RemoteID: "Projects", ProviderRemoteID: "Label_Projects", Name: "Projects", Role: "custom", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "inbox", RemoteUID: 42,
		MessageID: "<move@example.com>", Subject: "Move", FromEmail: "sender@example.com",
		DateSent: time.Now(), IsRead: false, IsStarred: true,
	}}); err != nil {
		t.Fatalf("UpsertSyncMessages() error = %v", err)
	}
	messageID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<move@example.com>")
	if err != nil || messageID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", messageID, err)
	}
	return db, messageID
}

func TestMoveMessageQueuesWithOptimisticFolderStateAtomically(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.MoveMessageAndQueue(ctx, messageID, "inbox", "archive"); err != nil {
		t.Fatalf("MoveMessageAndQueue() error = %v", err)
	}
	var sourceDeleted, destinationDeleted, destinationRead, destinationStarred int
	if err := db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'inbox'`, messageID).Scan(&sourceDeleted); err != nil {
		t.Fatalf("query source state: %v", err)
	}
	if err := db.Read().QueryRow(`SELECT is_deleted, is_read, is_starred FROM message_folder_state WHERE message_id = ? AND folder_id = 'archive'`, messageID).
		Scan(&destinationDeleted, &destinationRead, &destinationStarred); err != nil {
		t.Fatalf("query destination state: %v", err)
	}
	if sourceDeleted != 1 || destinationDeleted != 0 || destinationRead != 0 || destinationStarred != 1 {
		t.Fatalf("move states source_deleted=%d destination_deleted=%d read=%d starred=%d", sourceDeleted, destinationDeleted, destinationRead, destinationStarred)
	}
	var mutation MessageMutation
	mutation, err := scanMessageMutation(db.Read().QueryRow(messageMutationSelect+` WHERE message_id = ? AND kind = ?`, messageID, MessageMutationMove))
	if err != nil {
		t.Fatalf("query move mutation: %v", err)
	}
	if mutation.FolderID != "inbox" || mutation.DestinationFolderID != "archive" || mutation.Status != MessageMutationPending {
		t.Fatalf("queued move = %#v", mutation)
	}
}

func TestMoveMessageRollsBackLocalStateWhenQueueFails(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if _, err := db.Write().Exec(`CREATE TRIGGER reject_move_queue BEFORE INSERT ON message_mutations WHEN NEW.kind = 'move' BEGIN SELECT RAISE(ABORT, 'reject move'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := db.MoveMessageAndQueue(ctx, messageID, "inbox", "archive"); err == nil {
		t.Fatal("MoveMessageAndQueue() error = nil, want rollback")
	}
	var sourceDeleted, destinationCount int
	if err := db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'inbox'`, messageID).Scan(&sourceDeleted); err != nil {
		t.Fatalf("query source state: %v", err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE message_id = ? AND folder_id = 'archive'`, messageID).Scan(&destinationCount); err != nil {
		t.Fatalf("query destination state: %v", err)
	}
	if sourceDeleted != 0 || destinationCount != 0 {
		t.Fatalf("rolled back move source_deleted=%d destination_count=%d", sourceDeleted, destinationCount)
	}
}

// addMutationTestMessage puts one more message in folderID of the account the
// seeds above make.
func addMutationTestMessage(t *testing.T, db *DB, folderID string, uid uint32) int64 {
	t.Helper()
	if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{{AccountID: "acc", FolderID: folderID, RemoteUID: uid, MessageID: "<second@example.com>", Subject: "Second", DateSent: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "acc", "<second@example.com>")
	if err != nil || id == 0 {
		t.Fatalf("second message = %d, %v", id, err)
	}
	return id
}

// mutationTestState is the folders that show each message, by message, and how
// many changes are queued.
func mutationTestState(t *testing.T, db *DB) string {
	t.Helper()
	var state string
	if err := db.Read().QueryRow(`SELECT COALESCE(GROUP_CONCAT(folder_id), '') || ' ' || (SELECT COUNT(*) FROM message_mutations)
		FROM (SELECT folder_id FROM message_folder_state WHERE is_deleted = 0 ORDER BY message_id, folder_id)`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// Moves out of several folders are one change: a message that left its folder
// meanwhile, or another owner, undoes them all.
func TestMoveMessageGroupsMovesAllOrNone(t *testing.T) {
	db, first := seedMoveMutationTest(t, "imap")
	second := addMutationTestMessage(t, db, "projects", 7)
	moves := []MessageMove{
		{MessageIDs: []int64{first}, SourceFolderID: "inbox", DestinationFolderID: "archive"},
		{MessageIDs: []int64{second}, SourceFolderID: "inbox", DestinationFolderID: "archive"},
	}
	if _, err := db.MoveMessageGroupsAndQueueForUser(t.Context(), moves, "default"); !errors.Is(err, sql.ErrNoRows) || mutationTestState(t, db) != "inbox,projects 0" {
		t.Fatalf("a message in another folder: %v, %s", err, mutationTestState(t, db))
	}
	moves[1].SourceFolderID = "projects"
	for _, owner := range []string{"", "someone-else"} {
		if _, err := db.MoveMessageGroupsAndQueueForUser(t.Context(), moves, owner); err == nil || mutationTestState(t, db) != "inbox,projects 0" {
			t.Fatalf("as %q: %v, %s", owner, err, mutationTestState(t, db))
		}
	}
	if _, err := db.MoveMessageGroupsAndQueueForUser(t.Context(), moves, "default"); err != nil || mutationTestState(t, db) != "archive,archive 2" {
		t.Fatalf("move: %v, %s", err, mutationTestState(t, db))
	}
}

// Deletes from several folders are one change too: a message that left Trash
// meanwhile isn't deleted, and neither are the others.
func TestPermanentDeleteFromFoldersDeletesAllOrNone(t *testing.T) {
	db, first := seedDeleteMutationTest(t, "imap")
	second := addMutationTestMessage(t, db, "inbox", 13)
	messages := []MessageInFolder{{first, "trash"}, {second, "trash"}}
	if _, err := db.PermanentlyDeleteFromFoldersAndQueueForUser(t.Context(), messages, "default"); !errors.Is(err, sql.ErrNoRows) || mutationTestState(t, db) != "inbox,trash,inbox 0" {
		t.Fatalf("a message in another folder: %v, %s", err, mutationTestState(t, db))
	}
	messages[1].FolderID = "inbox"
	for _, owner := range []string{"", "someone-else"} {
		if _, err := db.PermanentlyDeleteFromFoldersAndQueueForUser(t.Context(), messages, owner); err == nil || mutationTestState(t, db) != "inbox,trash,inbox 0" {
			t.Fatalf("as %q: %v, %s", owner, err, mutationTestState(t, db))
		}
	}
	if _, err := db.PermanentlyDeleteFromFoldersAndQueueForUser(t.Context(), messages, "default"); err != nil || mutationTestState(t, db) != "inbox 2" {
		t.Fatalf("delete: %v, %s", err, mutationTestState(t, db))
	}
}

func TestMoveMessageKeepsLatestDestinationWhileProcessing(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.MoveMessageAndQueue(ctx, messageID, "inbox", "archive"); err != nil {
		t.Fatalf("queue first move: %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim first move = %#v, %v", claimed, err)
	}
	if err := db.MoveMessageAndQueue(ctx, messageID, "archive", "projects"); err != nil {
		t.Fatalf("queue newer move: %v", err)
	}
	if err := db.AdvanceMessageMoveMutation(ctx, claimed[0].ID, "archive", "", 84); err != nil {
		t.Fatalf("advance first move: %v", err)
	}
	if err := db.CompleteMessageMutation(ctx, claimed[0].ID); err != nil {
		t.Fatalf("complete old move: %v", err)
	}
	mutation, err := db.GetMessageMutationInternal(ctx, claimed[0].ID)
	if err != nil {
		t.Fatalf("GetMessageMutationInternal() error = %v", err)
	}
	if mutation.FolderID != "archive" || mutation.DestinationFolderID != "projects" || mutation.Status != MessageMutationPending {
		t.Fatalf("newer move = %#v", mutation)
	}
	var archiveDeleted int
	var archiveUID sql.NullInt64
	if err := db.Read().QueryRow(`SELECT is_deleted, remote_uid FROM message_folder_state WHERE message_id = ? AND folder_id = 'archive'`, messageID).Scan(&archiveDeleted, &archiveUID); err != nil {
		t.Fatalf("query intermediate folder: %v", err)
	}
	if archiveDeleted != 1 || !archiveUID.Valid || archiveUID.Int64 != 84 {
		t.Fatalf("intermediate state deleted=%d uid=%v", archiveDeleted, archiveUID)
	}
}

func TestMoveMessageSurvivesRestart(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.MoveMessageAndQueue(ctx, messageID, "inbox", "archive"); err != nil {
		t.Fatalf("MoveMessageAndQueue() error = %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim move = %#v, %v", claimed, err)
	}
	if recovered, err := db.MarkInterruptedMessageMutationsPending(ctx); err != nil || recovered != 1 {
		t.Fatalf("recover interrupted move = %d, %v", recovered, err)
	}
	reclaimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != claimed[0].ID || reclaimed[0].AttemptCount != 2 {
		t.Fatalf("reclaimed move = %#v, %v", reclaimed, err)
	}
}

func TestMessageMutationClaimsSkipDeletingAccounts(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.SetMessageReadAndQueue(ctx, messageID, true); err != nil {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET is_deleting = 1 WHERE id = 'acc'`); err != nil {
		t.Fatalf("mark account deleting: %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("ClaimDueMessageMutations() = %#v, %v; want no deleting-account work", claimed, err)
	}
	var processing int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE status = ?`, MessageMutationProcessing).Scan(&processing); err != nil {
		t.Fatalf("count processing mutations: %v", err)
	}
	if processing != 0 {
		t.Fatalf("processing mutations = %d, want 0", processing)
	}
}

func TestMessageMutationClaimsSkipDisabledUsers(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.SetMessageReadAndQueue(ctx, messageID, true); err != nil {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE users SET status = 'disabled', disabled_at = CURRENT_TIMESTAMP WHERE id = 'default'`); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("ClaimDueMessageMutations() = %#v, %v; want no disabled-user work", claimed, err)
	}
	var processing int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE status = ?`, MessageMutationProcessing).Scan(&processing); err != nil {
		t.Fatalf("count processing mutations: %v", err)
	}
	if processing != 0 {
		t.Fatalf("processing mutations = %d, want 0", processing)
	}
}

func TestIMAPMoveWaitsForDestinationSyncWithoutRevivingSource(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.MoveMessageAndQueue(ctx, messageID, "inbox", "archive"); err != nil {
		t.Fatalf("MoveMessageAndQueue() error = %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim move = %#v, %v", claimed, err)
	}
	if err := db.AdvanceMessageMoveMutation(ctx, claimed[0].ID, "archive", "", 84); err != nil {
		t.Fatalf("advance move: %v", err)
	}
	if err := db.CompleteMessageMutation(ctx, claimed[0].ID); err != nil {
		t.Fatalf("complete move: %v", err)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "inbox", RemoteUID: 42, MessageID: "<move@example.com>",
		Subject: "Move", FromEmail: "sender@example.com", DateSent: time.Now(),
	}}); err != nil {
		t.Fatalf("stale source sync: %v", err)
	}
	var sourceDeleted, remaining int
	_ = db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'inbox'`, messageID).Scan(&sourceDeleted)
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining)
	if sourceDeleted != 1 || remaining != 1 {
		t.Fatalf("stale source deleted=%d remaining=%d", sourceDeleted, remaining)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "archive", RemoteUID: 84, MessageID: "<move@example.com>",
		Subject: "Move", FromEmail: "sender@example.com", DateSent: time.Now(),
	}}); err != nil {
		t.Fatalf("destination sync: %v", err)
	}
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("confirmed move remaining=%d", remaining)
	}
}

func TestIMAPMovesOfTwoCopiesToOneFolderBothFinish(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "trash", AccountID: "acc", RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "archive", RemoteUID: 7, MessageID: "<move@example.com>",
		Subject: "Move", FromEmail: "sender@example.com", DateSent: time.Now(),
	}}); err != nil {
		t.Fatalf("archive copy sync: %v", err)
	}
	if copyID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<move@example.com>"); err != nil || copyID != messageID {
		t.Fatalf("archive copy = %d, %v; want message %d", copyID, err, messageID)
	}
	for _, source := range []string{"inbox", "archive"} {
		if err := db.MoveMessageAndQueue(ctx, messageID, source, "trash"); err != nil {
			t.Fatalf("MoveMessageAndQueue(%s) error = %v", source, err)
		}
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 2)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("claim moves = %#v, %v", claimed, err)
	}
	for _, mutation := range claimed {
		if err := db.AdvanceMessageMoveMutation(ctx, mutation.ID, "trash", "", 90); err != nil {
			t.Fatalf("advance move from %s: %v", mutation.FolderID, err)
		}
		if err := db.CompleteMessageMutation(ctx, mutation.ID); err != nil {
			t.Fatalf("complete move from %s: %v", mutation.FolderID, err)
		}
	}
	var remaining int
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE message_id = ? AND kind = 'move' AND folder_id = 'trash' AND status = 'applied'`, messageID).Scan(&remaining)
	if remaining != 1 {
		t.Fatalf("applied moves in Trash = %d, want 1", remaining)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "trash", RemoteUID: 90, MessageID: "<move@example.com>",
		Subject: "Move", FromEmail: "sender@example.com", DateSent: time.Now(),
	}}); err != nil {
		t.Fatalf("destination sync: %v", err)
	}
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE message_id = ?`, messageID).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("mutations left after Trash sync = %d", remaining)
	}
}

func TestProviderMoveIgnoresStaleSourceUntilDestinationIsConfirmed(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, MessageMutationProviderGmail)
	ctx := t.Context()
	if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_message_id='gmail-message' WHERE message_id=?`, messageID); err != nil {
		t.Fatalf("set provider identity: %v", err)
	}
	if err := db.MoveMessageAndQueue(ctx, messageID, "inbox", "archive"); err != nil {
		t.Fatalf("MoveMessageAndQueue() error = %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim move = %#v, %v", claimed, err)
	}
	if err := db.AdvanceMessageMoveMutation(ctx, claimed[0].ID, "archive", "gmail-message", 0); err != nil {
		t.Fatalf("advance move: %v", err)
	}
	if err := db.CompleteMessageMutation(ctx, claimed[0].ID); err != nil {
		t.Fatalf("complete move: %v", err)
	}
	upsert := func(folderID string) error {
		_, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{
			AccountID: "acc", FolderID: folderID, ProviderMessageID: "gmail-message",
			InternetMessageID: "<move@example.com>", Subject: "Move", FromEmail: "sender@example.com",
			DateSent: time.Now(), DateReceived: time.Now(), IsStarred: true,
		}})
		return err
	}
	if err := upsert("inbox"); err != nil {
		t.Fatalf("stale provider source sync: %v", err)
	}
	var sourceDeleted, destinationDeleted, remaining int
	_ = db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'inbox'`, messageID).Scan(&sourceDeleted)
	_ = db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'archive'`, messageID).Scan(&destinationDeleted)
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining)
	if sourceDeleted != 1 || destinationDeleted != 0 || remaining != 1 {
		t.Fatalf("stale provider move source=%d destination=%d remaining=%d", sourceDeleted, destinationDeleted, remaining)
	}
	if err := upsert("archive"); err != nil {
		t.Fatalf("provider destination sync: %v", err)
	}
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("confirmed provider move remaining=%d", remaining)
	}
}

func seedDeleteMutationTest(t *testing.T, provider string) (*DB, int64) {
	t.Helper()
	ctx := t.Context()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, provider); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "trash", AccountID: "acc", RemoteID: "Trash", ProviderRemoteID: "TRASH", Name: "Trash", Role: "trash", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if _, err := db.Write().Exec(`UPDATE folders SET uid_validity = 77 WHERE id = 'trash'`); err != nil {
		t.Fatalf("set trash UIDVALIDITY: %v", err)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{
		{AccountID: "acc", FolderID: "trash", RemoteUID: 42, MessageID: "<delete@example.com>", Subject: "Delete", FromEmail: "sender@example.com", DateSent: time.Now(), IsRead: true},
		{AccountID: "acc", FolderID: "inbox", RemoteUID: 12, MessageID: "<delete@example.com>", Subject: "Delete", FromEmail: "sender@example.com", DateSent: time.Now(), IsRead: true},
	}); err != nil {
		t.Fatalf("UpsertSyncMessages() error = %v", err)
	}
	messageID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<delete@example.com>")
	if err != nil || messageID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", messageID, err)
	}
	return db, messageID
}

func TestIMAPPermanentDeleteQueuesUIDValidityAndOnlyHidesSource(t *testing.T) {
	db, messageID := seedDeleteMutationTest(t, "imap")
	if err := db.PermanentlyDeleteMessageAndQueue(t.Context(), messageID, "trash"); err != nil {
		t.Fatalf("PermanentlyDeleteMessageAndQueue() error = %v", err)
	}
	mutation, err := scanMessageMutation(db.Read().QueryRow(messageMutationSelect+` WHERE message_id = ? AND kind = ?`, messageID, MessageMutationDelete))
	if err != nil {
		t.Fatalf("query delete mutation: %v", err)
	}
	if mutation.FolderID != "trash" || mutation.SourceUIDValidity != 77 || mutation.Status != MessageMutationPending {
		t.Fatalf("queued delete = %#v", mutation)
	}
	var trashDeleted, inboxDeleted int
	_ = db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'trash'`, messageID).Scan(&trashDeleted)
	_ = db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'inbox'`, messageID).Scan(&inboxDeleted)
	if trashDeleted != 1 || inboxDeleted != 0 {
		t.Fatalf("IMAP delete states trash=%d inbox=%d", trashDeleted, inboxDeleted)
	}
}

func TestPermanentDeleteRollsBackLocalStateWhenQueueFails(t *testing.T) {
	db, messageID := seedDeleteMutationTest(t, "imap")
	if _, err := db.Write().Exec(`CREATE TRIGGER reject_delete_queue BEFORE INSERT ON message_mutations WHEN NEW.kind = 'delete' BEGIN SELECT RAISE(ABORT, 'reject delete'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := db.PermanentlyDeleteMessageAndQueue(t.Context(), messageID, "trash"); err == nil {
		t.Fatal("PermanentlyDeleteMessageAndQueue() error = nil, want rollback")
	}
	var deleted int
	if err := db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'trash'`, messageID).Scan(&deleted); err != nil {
		t.Fatalf("query trash state: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("trash state deleted=%d after rollback", deleted)
	}
}

func TestProviderPermanentDeleteHidesEveryFolderAndWaitsForConfirmation(t *testing.T) {
	db, messageID := seedDeleteMutationTest(t, MessageMutationProviderGmail)
	if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_message_id='gmail-delete' WHERE message_id=?`, messageID); err != nil {
		t.Fatalf("set provider identity: %v", err)
	}
	if err := db.PermanentlyDeleteMessageAndQueue(t.Context(), messageID, "trash"); err != nil {
		t.Fatalf("PermanentlyDeleteMessageAndQueue() error = %v", err)
	}
	var active int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, messageID).Scan(&active); err != nil || active != 0 {
		t.Fatalf("active provider folder states = %d, %v", active, err)
	}
	claimed, err := db.ClaimDueMessageMutations(t.Context(), time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim delete = %#v, %v", claimed, err)
	}
	if err := db.CompleteMessageDeleteMutation(t.Context(), claimed[0].ID); err != nil {
		t.Fatalf("complete provider delete: %v", err)
	}
	if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{{
		AccountID: "acc", FolderID: "trash", ProviderMessageID: "gmail-delete", InternetMessageID: "<delete@example.com>",
		Subject: "Delete", FromEmail: "sender@example.com", DateSent: time.Now(), DateReceived: time.Now(),
	}}); err != nil {
		t.Fatalf("stale provider sync: %v", err)
	}
	var deleted, remaining int
	_ = db.Read().QueryRow(`SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = 'trash'`, messageID).Scan(&deleted)
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining)
	if deleted != 1 || remaining != 1 {
		t.Fatalf("stale provider delete state=%d remaining=%d", deleted, remaining)
	}
	if err := db.ConfirmProviderMessageDeleted(t.Context(), "acc", "gmail-delete"); err != nil {
		t.Fatalf("ConfirmProviderMessageDeleted() error = %v", err)
	}
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("confirmed provider delete remaining=%d", remaining)
	}
}

// Completing a delete drops the other changes queued for that copy; the
// message's copy in another folder keeps its own.
func TestIMAPPermanentDeleteCompletionClearsOtherMutationsOfItsCopy(t *testing.T) {
	db, messageID := seedDeleteMutationTest(t, "imap")
	if err := db.SetMessageStarredAndQueue(t.Context(), messageID, true); err != nil {
		t.Fatalf("SetMessageStarredAndQueue() error = %v", err)
	}
	if err := db.PermanentlyDeleteMessageAndQueue(t.Context(), messageID, "trash"); err != nil {
		t.Fatalf("PermanentlyDeleteMessageAndQueue() error = %v", err)
	}
	if _, err := db.Write().Exec(`UPDATE message_mutations SET status = 'processing' WHERE message_id = ? AND kind = 'delete'`, messageID); err != nil {
		t.Fatalf("claim delete directly: %v", err)
	}
	var deleteID string
	_ = db.Read().QueryRow(`SELECT id FROM message_mutations WHERE message_id = ? AND kind = 'delete'`, messageID).Scan(&deleteID)
	if err := db.CompleteMessageDeleteMutation(t.Context(), deleteID); err != nil {
		t.Fatalf("CompleteMessageDeleteMutation() error = %v", err)
	}
	var remaining int
	var status string
	_ = db.Read().QueryRow(`SELECT COUNT(*), COALESCE(MAX(status), '') FROM message_mutations WHERE message_id = ? AND folder_id = 'trash'`, messageID).Scan(&remaining, &status)
	if remaining != 1 || status != MessageMutationApplied {
		t.Fatalf("Trash mutations after IMAP delete = %d status=%q", remaining, status)
	}
	var inboxStar int
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE message_id = ? AND folder_id = 'inbox' AND kind = 'starred'`, messageID).Scan(&inboxStar)
	if inboxStar != 1 {
		t.Fatalf("Inbox star after deleting the Trash copy = %d, want kept", inboxStar)
	}
	if err := db.ConfirmMessageDeleteMutation(t.Context(), deleteID); err != nil {
		t.Fatalf("ConfirmMessageDeleteMutation() error = %v", err)
	}
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE message_id = ? AND kind = 'delete'`, messageID).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("confirmed IMAP delete mutations = %d", remaining)
	}
}

func TestIMAPPermanentDeleteSurvivesUIDValidityResetAndStaleSync(t *testing.T) {
	db, messageID := seedDeleteMutationTest(t, "imap")
	ctx := t.Context()
	if err := db.PermanentlyDeleteMessageAndQueue(ctx, messageID, "trash"); err != nil {
		t.Fatalf("PermanentlyDeleteMessageAndQueue() error = %v", err)
	}
	if err := db.ResetFolderUIDState(ctx, "trash", 88); err != nil {
		t.Fatalf("ResetFolderUIDState() error = %v", err)
	}
	var deleted int
	var uid sql.NullInt64
	if err := db.Read().QueryRow(`SELECT is_deleted, remote_uid FROM message_folder_state WHERE message_id = ? AND folder_id = 'trash'`, messageID).Scan(&deleted, &uid); err != nil {
		t.Fatalf("query reset tombstone: %v", err)
	}
	if deleted != 1 || uid.Valid {
		t.Fatalf("reset tombstone deleted=%d uid=%v", deleted, uid)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "trash", RemoteUID: 99, MessageID: "<delete@example.com>",
		Subject: "Delete", FromEmail: "sender@example.com", DateSent: time.Now(), IsRead: true,
	}}); err != nil {
		t.Fatalf("stale post-reset sync: %v", err)
	}
	var sourceUIDValidity uint32
	if err := db.Read().QueryRow(`SELECT is_deleted, remote_uid FROM message_folder_state WHERE message_id = ? AND folder_id = 'trash'`, messageID).Scan(&deleted, &uid); err != nil {
		t.Fatalf("query synced tombstone: %v", err)
	}
	if err := db.Read().QueryRow(`SELECT source_uid_validity FROM message_mutations WHERE message_id = ? AND kind = 'delete'`, messageID).Scan(&sourceUIDValidity); err != nil {
		t.Fatalf("query refreshed delete identity: %v", err)
	}
	if deleted != 1 || !uid.Valid || uid.Int64 != 99 || sourceUIDValidity != 88 {
		t.Fatalf("synced tombstone deleted=%d uid=%v validity=%d", deleted, uid, sourceUIDValidity)
	}
}

func TestMessageMutationSurvivesRestartAndWaitsForRemoteConfirmation(t *testing.T) {
	db, messageID := seedMessageMutationTest(t, "imap", []UpsertFolderInput{{
		ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
	}})
	ctx := context.Background()
	if err := db.SetMessageReadAndQueue(ctx, messageID, false); err != nil {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimDueMessageMutations() = %#v, %v", claimed, err)
	}
	if recovered, err := db.MarkInterruptedMessageMutationsPending(ctx); err != nil || recovered != 1 {
		t.Fatalf("MarkInterruptedMessageMutationsPending() = %d, %v", recovered, err)
	}
	claimed, err = db.ClaimDueMessageMutations(ctx, time.Now(), 10)
	if err != nil || len(claimed) != 1 || claimed[0].AttemptCount != 2 {
		t.Fatalf("reclaimed mutations = %#v, %v", claimed, err)
	}
	if err := db.CompleteMessageMutation(ctx, claimed[0].ID); err != nil {
		t.Fatalf("CompleteMessageMutation() error = %v", err)
	}

	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "inbox", RemoteUID: 1, MessageID: "<mutation@example.com>",
		Subject: "Mutation", FromEmail: "sender@example.com", DateSent: time.Now(), IsRead: true,
	}}); err != nil {
		t.Fatalf("UpsertSyncMessages(stale) error = %v", err)
	}
	var isRead int
	var status string
	if err := db.Read().QueryRow(`
		SELECT mfs.is_read, mm.status
		FROM message_folder_state mfs JOIN message_mutations mm ON mm.message_id = mfs.message_id AND mm.folder_id = mfs.folder_id
		WHERE mfs.message_id = ?`, messageID).Scan(&isRead, &status); err != nil {
		t.Fatalf("query protected mutation: %v", err)
	}
	if isRead != 0 || status != MessageMutationApplied {
		t.Fatalf("stale sync read=%d status=%q", isRead, status)
	}

	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
		AccountID: "acc", FolderID: "inbox", RemoteUID: 1, MessageID: "<mutation@example.com>",
		Subject: "Mutation", FromEmail: "sender@example.com", DateSent: time.Now(), IsRead: false,
	}}); err != nil {
		t.Fatalf("UpsertSyncMessages(confirmed) error = %v", err)
	}
	var remaining int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE message_id = ?`, messageID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("confirmed mutation count = %d, %v", remaining, err)
	}
}

func TestNewMessageStateDoesNotGetLostBehindProcessingMutation(t *testing.T) {
	db, messageID := seedMessageMutationTest(t, "imap", []UpsertFolderInput{{
		ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
	}})
	ctx := context.Background()
	if err := db.SetMessageReadAndQueue(ctx, messageID, false); err != nil {
		t.Fatalf("SetMessageReadAndQueue(false) error = %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimDueMessageMutations() = %#v, %v", claimed, err)
	}
	if err := db.SetMessageReadAndQueue(ctx, messageID, true); err != nil {
		t.Fatalf("SetMessageReadAndQueue(true) error = %v", err)
	}
	if err := db.CompleteMessageMutation(ctx, claimed[0].ID); err != nil {
		t.Fatalf("CompleteMessageMutation(old state) error = %v", err)
	}
	mutation, err := db.GetMessageMutationInternal(ctx, claimed[0].ID)
	if err != nil || mutation.Status != MessageMutationPending || !mutation.TargetValue || mutation.AttemptCount != 0 {
		t.Fatalf("newer mutation = %#v, %v", mutation, err)
	}
}

func TestIMAPFlagRefreshConfirmsAppliedMutationWithoutRevertingIt(t *testing.T) {
	db, messageID := seedMessageMutationTest(t, "imap", []UpsertFolderInput{{
		ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
	}})
	ctx := context.Background()
	if err := db.SetMessageStarredAndQueue(ctx, messageID, true); err != nil {
		t.Fatalf("SetMessageStarredAndQueue() error = %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimDueMessageMutations() = %#v, %v", claimed, err)
	}
	if err := db.CompleteMessageMutation(ctx, claimed[0].ID); err != nil {
		t.Fatalf("CompleteMessageMutation() error = %v", err)
	}
	if _, err := db.BatchUpdateFlags(ctx, "inbox", []FlagUpdate{{UID: 1, IsRead: true, IsStarred: false}}); err != nil {
		t.Fatalf("BatchUpdateFlags(stale) error = %v", err)
	}
	var starred, remaining int
	if err := db.Read().QueryRow(`SELECT is_starred FROM message_folder_state WHERE message_id = ? AND folder_id = 'inbox'`, messageID).Scan(&starred); err != nil || starred != 1 {
		t.Fatalf("starred after stale refresh = %d, %v", starred, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("mutation after stale refresh = %d, %v", remaining, err)
	}
	if _, err := db.BatchUpdateFlags(ctx, "inbox", []FlagUpdate{{UID: 1, IsRead: true, IsStarred: true, KeywordSnapshot: []string{`\Flagged`}}}); err != nil {
		t.Fatalf("BatchUpdateFlags(confirmed) error = %v", err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("confirmed mutation count = %d, %v", remaining, err)
	}
}

func TestProviderSyncConfirmsAppliedMutationWithoutRevertingIt(t *testing.T) {
	db, messageID := seedMessageMutationTest(t, MessageMutationProviderGmail, []UpsertFolderInput{{
		ID: "inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
	}})
	ctx := context.Background()
	if err := db.SetMessageReadAndQueue(ctx, messageID, false); err != nil {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	claimed, err := db.ClaimDueMessageMutations(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimDueMessageMutations() = %#v, %v", claimed, err)
	}
	if err := db.CompleteMessageMutation(ctx, claimed[0].ID); err != nil {
		t.Fatalf("CompleteMessageMutation() error = %v", err)
	}
	upsert := func(read bool) error {
		_, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{
			AccountID: "acc", FolderID: "inbox", ProviderMessageID: "gmail-message",
			InternetMessageID: "<mutation@example.com>", Subject: "Mutation", FromEmail: "sender@example.com",
			DateSent: time.Now(), DateReceived: time.Now(), IsRead: read,
		}})
		return err
	}
	if err := upsert(true); err != nil {
		t.Fatalf("UpsertProviderSyncMessages(stale) error = %v", err)
	}
	var isRead, remaining int
	if err := db.Read().QueryRow(`SELECT is_read FROM message_folder_state WHERE message_id = ? AND folder_id = 'inbox'`, messageID).Scan(&isRead); err != nil || isRead != 0 {
		t.Fatalf("read after stale provider sync = %d, %v", isRead, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("provider mutation after stale sync = %d, %v", remaining, err)
	}
	if err := upsert(false); err != nil {
		t.Fatalf("UpsertProviderSyncMessages(confirmed) error = %v", err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE id = ?`, claimed[0].ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("confirmed provider mutation count = %d, %v", remaining, err)
	}
}

func TestMessageMutationQueueAndLocalStateAreAtomic(t *testing.T) {
	db, messageID := seedMessageMutationTest(t, "imap", []UpsertFolderInput{{
		ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
	}})
	if _, err := db.Write().Exec(`
		CREATE TRIGGER fail_message_mutation_insert
		BEFORE INSERT ON message_mutations
		BEGIN
			SELECT RAISE(ABORT, 'forced mutation queue failure');
		END;
	`); err != nil {
		t.Fatalf("create queue failure trigger: %v", err)
	}
	if err := db.SetMessageReadAndQueue(context.Background(), messageID, false); err == nil || !strings.Contains(err.Error(), "forced mutation queue failure") {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	var isRead int
	if err := db.Read().QueryRow(`SELECT is_read FROM message_folder_state WHERE message_id = ?`, messageID).Scan(&isRead); err != nil || isRead != 1 {
		t.Fatalf("local state after queue failure read=%d error=%v", isRead, err)
	}
	var mutationCount int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations`).Scan(&mutationCount); err != nil && err != sql.ErrNoRows {
		t.Fatalf("query mutation count: %v", err)
	}
	if mutationCount != 0 {
		t.Fatalf("mutation count after failed transaction = %d", mutationCount)
	}
}
