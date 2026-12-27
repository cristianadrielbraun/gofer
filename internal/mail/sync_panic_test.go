package mail

import (
	"context"
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type panickingTokens struct{ labelSyncTestTokens }

func (panickingTokens) GetOAuthTokenForAccount(context.Context, string) (string, error) {
	panic("a bug in Gofer")
}

// A panic while syncing is that account's sync error, and Gofer keeps
// running.
func TestSyncPanicFailsOnlyTheAccount(t *testing.T) {
	db, orchestrator := newGmailResumeTestAccount(t)
	orchestrator.tokenProvider = panickingTokens{}
	accounts, err := db.GetAccounts(t.Context(), "default")
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	for name, sync := range map[string]func() error{
		"sync":   func() error { return orchestrator.syncAccount(t.Context(), accounts[0].ID, true) },
		"repair": func() error { return orchestrator.repairGmailAPIAccount(t.Context(), accounts[0].ID) },
	} {
		if err := sync(); !errors.Is(err, errSyncPanicked) {
			t.Errorf("%s error = %v, want %v", name, err, errSyncPanicked)
		}
	}
}

// A panic in one folder is that folder's sync error, so the account's other
// folders still sync. No connection stands in for a bug.
func TestSyncPanicFailsOnlyTheFolder(t *testing.T) {
	ctx := t.Context()
	db, orchestrator := newGmailResumeTestAccount(t)
	accounts, err := db.GetAccounts(ctx, "default")
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	account := accounts[0].ID
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "plans", AccountID: account, RemoteID: "Plans", Name: "Plans", Role: "custom", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	folder := storage.FolderSyncInfo{ID: "plans", AccountID: account, RemoteID: "Plans", Role: "custom"}
	if err := orchestrator.fullFolderSync(ctx, nil, account, "imap", folder, nil, 1, 2, 0); !errors.Is(err, errSyncPanicked) {
		t.Fatalf("folder sync error = %v, want %v", err, errSyncPanicked)
	}
	var stored string
	if err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(sync_error, '') FROM folders WHERE id = 'plans'`).Scan(&stored); err != nil || stored != errSyncPanicked.Error() {
		t.Fatalf("folder's saved error = %q, %v", stored, err)
	}
}
