package storage

import (
	"slices"
	"testing"
)

// Mail saved by an interrupted download counts as saved only under the
// UIDVALIDITY it was downloaded with.
func TestResumeFolderSync(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	resume := func(uidValidity uint32, want ...uint32) {
		t.Helper()
		saved, err := db.ResumeFolderSync(t.Context(), "inbox", uidValidity)
		if err != nil || !slices.Equal(saved, want) {
			t.Fatalf("saved under %d = %v, %v; want %v", uidValidity, saved, err, want)
		}
		if stored, err := db.GetStoredUIDValidity(t.Context(), "inbox"); err != nil || stored != uidValidity {
			t.Fatalf("UIDVALIDITY = %d, %v; want %d", stored, err, uidValidity)
		}
		if synced, err := db.FolderSyncedBefore(t.Context(), "inbox"); err != nil || synced {
			t.Fatalf("a download that only started counts as finished: %v, %v", synced, err)
		}
	}
	// An older version saved mail without saying under which UIDVALIDITY.
	upsertSync(t, db, invoiceCopy("inbox", 4))
	resume(7)
	upsertSync(t, db, invoiceCopy("inbox", 4))
	resume(7, 4)
	resume(8)

	if err := db.UpdateFolderSyncState(t.Context(), "inbox", 4, 8, 1); err != nil {
		t.Fatal(err)
	}
	if synced, err := db.FolderSyncedBefore(t.Context(), "inbox"); err != nil || !synced {
		t.Fatalf("finished sync = %v, %v", synced, err)
	}
}
