package config

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// setTestMaxAccounts sets the Default policy's most accounts.
func setTestMaxAccounts(t *testing.T, db *storage.DB, limit int) {
	t.Helper()
	inTestPolicyTx(t, db, func(ctx context.Context, tx *sql.Tx) error {
		current, err := policy.Get(ctx, tx, policy.DefaultID)
		if err != nil {
			return err
		}
		raw := json.RawMessage(fmt.Sprint(limit))
		_, err = policy.SetValues(ctx, tx, policy.DefaultID, current.Version, []policy.ValueChange{{Key: policy.MailMaxAccounts.Key, JSON: raw}}, "", time.Now())
		return err
	})
}

// requireAccountLimit fails unless err refuses an account for being past
// a limit of limit.
func requireAccountLimit(t *testing.T, err error, limit int) {
	t.Helper()
	var refusal *AccountLimitError
	if !errors.As(err, &refusal) || refusal.Max != limit || !IsAccountLimitError(err) {
		t.Fatalf("refused with %v, not a limit of %d", err, limit)
	}
	if want := fmt.Sprintf("You already have the most accounts your Gofer administrator allows (%d).", limit); err.Error() != want {
		t.Fatalf("refusal text = %q", err.Error())
	}
}

// A person can't add an account past their policies' maximum. Local
// folders and accounts being deleted don't count, and lowering the
// maximum takes no account away.
func TestAccountsStopAtThePolicysMaximum(t *testing.T) {
	db, store := newAccountStoreTestStore(t)
	ctx := t.Context()
	seedAccountStoreTestUser(t, ctx, db)
	if _, err := db.EnsureLocalFoldersAccount(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckAccountLimit(ctx, "default"); err != nil {
		t.Fatal("no maximum, but refused:", err)
	}
	setTestMaxAccounts(t, db, 2)
	first, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana@example.com"))
	if err != nil {
		t.Fatal("first account refused beside Local folders:", err)
	}
	if _, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana.work@example.com")); err != nil {
		t.Fatal("second account refused:", err)
	}
	if count, err := store.CountedAccounts(ctx, "default"); err != nil || count != 2 {
		t.Fatalf("counted %d, %v; Local folders counted", count, err)
	}
	requireAccountLimit(t, store.CheckAccountLimit(ctx, "default"), 2)
	_, err = store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana.home@example.com"))
	requireAccountLimit(t, err, 2)

	// One being deleted leaves its place.
	if err := store.MarkAccountDeleting(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana.home@example.com")); err != nil {
		t.Fatal("account refused while one is being deleted:", err)
	}

	// A lower maximum refuses new accounts and keeps the ones there.
	setTestMaxAccounts(t, db, 1)
	_, err = store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana.travel@example.com"))
	requireAccountLimit(t, err, 1)
	if count, err := store.CountedAccounts(ctx, "default"); err != nil || count != 2 {
		t.Fatalf("accounts after lowering the maximum = %d, %v", count, err)
	}
	setTestMaxAccounts(t, db, 0)
	if _, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana.travel@example.com")); err != nil {
		t.Fatal("no maximum again, but refused:", err)
	}
}

// Accounts added at once can't both take the last place: each passes the
// first check, and the count is checked again as the row goes in.
func TestAccountsAddedAtOnceKeepToTheMaximum(t *testing.T) {
	db, store := newAccountStoreTestStore(t)
	ctx := t.Context()
	seedAccountStoreTestUser(t, ctx, db)
	setTestMaxAccounts(t, db, 2)
	// Holding the only write connection lets every request pass the first
	// check, which only reads, before any of them can save.
	held, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.ExecContext(ctx, `UPDATE users SET name = name WHERE id = 'default'`); err != nil {
		t.Fatal(err)
	}
	const requests = 5
	before := db.Write().Stats().WaitCount
	errs := make([]error, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			_, errs[i] = store.CreateAccount(ctx, "default", secureAccountStoreTestRequest(fmt.Sprintf("ana.%d@example.com", i)))
		})
	}
	deadline := time.Now().Add(10 * time.Second)
	for db.Write().Stats().WaitCount-before < requests {
		if time.Now().After(deadline) {
			t.Fatal("the requests never reached the write connection")
		}
		time.Sleep(time.Millisecond)
	}
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	created := 0
	for _, err := range errs {
		switch {
		case err == nil:
			created++
		case !IsAccountLimitError(err):
			t.Fatal("refused for another reason:", err)
		}
	}
	if count, err := store.CountedAccounts(ctx, "default"); err != nil || created != 2 || count != 2 {
		t.Fatalf("%d of %d created, %d saved, %v; the maximum is 2", created, requests, count, err)
	}
}

// With an account store for each person, each one's maximum counts only
// their own accounts.
func TestUserAccountsStopAtEachPersonsMaximum(t *testing.T) {
	system, _, accounts := newUserAccountTestStore(t)
	ctx := t.Context()
	setTestMaxAccounts(t, system, 1)
	if _, err := accounts.CreateAccount(ctx, "alice", secureAccountStoreTestRequest("alice@example.com")); err != nil {
		t.Fatal(err)
	}
	requireAccountLimit(t, accounts.CheckAccountLimit(ctx, "alice"), 1)
	_, err := accounts.CreateAccount(ctx, "alice", secureAccountStoreTestRequest("alice.work@example.com"))
	requireAccountLimit(t, err, 1)
	var pending *PendingAccountCreationError
	if errors.As(err, &pending) {
		t.Fatal("refused only after reserving an account:", err)
	}
	if err := accounts.CheckAccountLimit(ctx, "bob"); err != nil {
		t.Fatal("bob refused for alice's account:", err)
	}
	if _, err := accounts.CreateAccount(ctx, "bob", secureAccountStoreTestRequest("bob@example.com")); err != nil {
		t.Fatal("bob's first account refused:", err)
	}
}
