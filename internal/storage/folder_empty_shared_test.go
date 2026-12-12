package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
)

// seedSharedFolderEmptyTest adds to seedFolderEmptyTest's main account two
// shared mailboxes: support@example.com with Junk, Trash and a folder inside
// its Trash, and sales@example.com with Junk but no Trash. Each Junk and
// Trash holds two messages.
func seedSharedFolderEmptyTest(t *testing.T) *DB {
	t.Helper()
	ctx := context.Background()
	db := seedFolderEmptyTest(t, 1)
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "support-junk", AccountID: "main-acc", RemoteID: "Other Users/support/Junk", Name: "Junk", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "junk"},
		{ID: "support-trash", AccountID: "main-acc", RemoteID: "Other Users/support/Trash", Name: "Trash", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "trash"},
		{ID: "sales-junk", AccountID: "main-acc", RemoteID: "Other Users/sales/Junk", Name: "Junk", Role: "custom", Selectable: true, SharedMailbox: "sales@example.com", SharedRole: "junk"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "support-old", AccountID: "main-acc", ParentID: "support-trash", RemoteID: "Other Users/support/Trash/Old", Name: "Old", Role: "custom", Selectable: true, SharedMailbox: "support@example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "main-acc", []string{"support@example.com", "sales@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"support-junk", "support-trash", "sales-junk"} {
		var messages []SyncMessage
		for i := range 2 {
			messages = append(messages, SyncMessage{
				AccountID: "main-acc", FolderID: folder, RemoteUID: uint32(i + 1),
				MessageID: fmt.Sprintf("<%s-%d@example.com>", folder, i), Subject: "Pottery sale",
				FromEmail: "dara@example.com", DateSent: time.Now(),
			})
		}
		if err := db.UpsertSyncMessages(ctx, messages); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// A shared mailbox's Trash is emptied from its own folder, and its Junk goes
// to its own Trash: never to the account's, which the mailbox's other members
// don't see. Without a Trash its Junk stays, naming the mailbox.
func TestEmptyFolderEmptiesASharedMailboxsTrashAndSpam(t *testing.T) {
	ctx := context.Background()
	db := seedSharedFolderEmptyTest(t)

	result, err := db.EmptyFolderForUser(ctx, "support-trash", "default", nil)
	if err != nil || result.Removed != 2 || shownInFolder(t, db, "support-trash") != 0 {
		t.Fatalf("emptying the shared Trash = %#v, %v; %d left", result, err, shownInFolder(t, db, "support-trash"))
	}
	if shownInFolder(t, db, "main-acc-trash") != 1 {
		t.Fatal("emptying the shared Trash touched the account's own")
	}
	if folders, err := db.FoldersInTrash(ctx, "default", "support-trash"); err != nil || !slices.Equal(folders, []string{"support-old"}) {
		t.Fatalf("folders in the shared Trash = %v, %v", folders, err)
	}

	result, err = db.EmptyFolderForUser(ctx, "support-junk", "default", nil)
	if err != nil || result.Removed != 2 || shownInFolder(t, db, "support-trash") != 2 || shownInFolder(t, db, "main-acc-trash") != 1 {
		t.Fatalf("moving the shared Junk = %#v, %v; shared Trash %d, own Trash %d", result, err, shownInFolder(t, db, "support-trash"), shownInFolder(t, db, "main-acc-trash"))
	}

	result, err = db.EmptyFolderForUser(ctx, "sales-junk", "default", nil)
	if err != nil || result.Removed != 0 || !result.NoTrash || result.MissingTrash == nil || result.MissingTrash.Mailbox != "sales@example.com" || result.MissingTrashAccount != "main-acc" {
		t.Fatalf("moving Junk of a mailbox without Trash = %#v, %v", result, err)
	}
	if shownInFolder(t, db, "sales-junk") != 2 || shownInFolder(t, db, "main-acc-trash") != 1 {
		t.Fatal("Junk of a mailbox without Trash went somewhere")
	}
}

// Emptying the unified Trash leaves a shared mailbox's Trash alone, even
// while its mail shows there, unless the user chose to empty it too.
func TestEmptyingTheUnifiedTrashTakesSharedTrashOnlyWhenChosen(t *testing.T) {
	ctx := context.Background()
	db := seedSharedFolderEmptyTest(t)
	if err := db.SetUISettings(ctx, "default", map[string]string{sharedmailbox.KeyInUnified: "true"}); err != nil {
		t.Fatal(err)
	}
	result, err := db.EmptyFolderForUser(ctx, "trash", "default", nil)
	if err != nil || result.Removed != 1 || shownInFolder(t, db, "support-trash") != 2 {
		t.Fatalf("unified Trash = %#v, %v; shared Trash left %d", result, err, shownInFolder(t, db, "support-trash"))
	}
	if folders, err := db.FoldersInTrash(ctx, "default", "trash"); err != nil || slices.Contains(folders, "support-old") {
		t.Fatalf("folders in the unified Trash = %v, %v", folders, err)
	}

	if err := db.SetUISettings(ctx, "default", map[string]string{sharedmailbox.KeyInUnified: "true", sharedmailbox.KeyEmptyWithUnified: "true"}); err != nil {
		t.Fatal(err)
	}
	result, err = db.EmptyFolderForUser(ctx, "trash", "default", nil)
	if err != nil || result.Removed != 2 || shownInFolder(t, db, "support-trash") != 0 {
		t.Fatalf("unified Trash with shared = %#v, %v; shared Trash left %d", result, err, shownInFolder(t, db, "support-trash"))
	}
	if folders, err := db.FoldersInTrash(ctx, "default", "trash"); err != nil || !slices.Contains(folders, "support-old") {
		t.Fatalf("folders in the unified Trash with shared = %v, %v", folders, err)
	}
	if _, err := db.EmptyFolderForUser(ctx, "support-junk", "default", nil); errors.Is(err, ErrFolderNotEmptiable) {
		t.Fatal("a shared Junk can't be emptied")
	}
}
