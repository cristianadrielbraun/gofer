package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
)

func identityByEmail(t *testing.T, db *DB, email string) (models.Identity, int) {
	t.Helper()
	identities, err := db.ListAccountIdentitiesInternal(context.Background(), "work")
	if err != nil {
		t.Fatal(err)
	}
	var found models.Identity
	n := 0
	for _, identity := range identities {
		if identity.Email == email {
			found = identity
			n++
		}
	}
	return found, n
}

func sharedLinkState(t *testing.T, db *DB, email string) string {
	t.Helper()
	links, err := db.ListSharedMailboxIdentities(context.Background(), "work")
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.MailboxEmail == email {
			return link.State
		}
	}
	return ""
}

// sharedIdentitiesOn turns on, for the default user, the From addresses and
// sender check that are off until the user chooses them.
func sharedIdentitiesOn(t *testing.T, db *DB) {
	t.Helper()
	if err := db.MergeUISettings(context.Background(), "default", map[string]string{sharedmailbox.KeyAutoIdentities: "true", sharedmailbox.KeyVerifySender: "true"}); err != nil {
		t.Fatal(err)
	}
}

func TestSharedMailboxDiscoveryCreatesOneIdentityEach(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	seen := []string{"support@example.com", "sales@example.com", "Support@Example.com"}

	for i := 0; i < 100; i++ {
		mailboxes, identities, err := db.ApplySharedMailboxDiscovery(ctx, "work", seen, true, at)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(mailboxes.Added) != 2 || len(identities.Created) != 2 || len(identities.Unchecked) != 2) {
			t.Fatalf("first run: %+v %+v", mailboxes, identities)
		}
		if i > 0 && (mailboxes.Changed() || identities.Changed()) {
			t.Fatalf("run %d changed something: %+v %+v", i, mailboxes, identities)
		}
	}
	support, n := identityByEmail(t, db, "support@example.com")
	if n != 1 || support.Name != "Example Support" || support.Source != models.IdentitySourceManual {
		t.Fatalf("support identity = %+v (%d)", support, n)
	}
	// Other accounts get nothing.
	if others, _ := db.ListAccountIdentitiesInternal(ctx, "home"); len(others) != 0 {
		t.Fatalf("other account identities = %+v", others)
	}
}

func TestSharedMailboxDiscoveryKeepsWhatTheUserDid(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

	// An identity the user made for the address beforehand is left alone.
	manual, err := db.SaveAccountIdentityGuarded(ctx, "default", models.Identity{AccountID: "work", Name: "Our Sales", Email: "sales@example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com", "sales@example.com"}, true, at); err != nil {
		t.Fatal(err)
	}
	if sales, n := identityByEmail(t, db, "sales@example.com"); n != 1 || sales.ID != manual.ID || sales.Name != "Our Sales" {
		t.Fatalf("sales = %+v (%d)", sales, n)
	}

	// A name the user changed is kept, even when the naming rules change.
	support, _ := identityByEmail(t, db, "support@example.com")
	support.Name = "Help Desk"
	if _, err := db.SaveAccountIdentityGuarded(ctx, "default", support, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.MergeUISettings(ctx, "default", map[string]string{sharedmailbox.KeyPrefixMode: sharedmailbox.PrefixNone}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com", "sales@example.com", "team@example.com"}, true, at); err != nil {
		t.Fatal(err)
	}
	if got, _ := identityByEmail(t, db, "support@example.com"); got.Name != "Help Desk" {
		t.Fatalf("user's name replaced: %+v", got)
	}
	if team, _ := identityByEmail(t, db, "team@example.com"); team.Name != "Team" {
		t.Fatalf("new name under changed rules = %+v", team)
	}

	// A deleted identity is not made again.
	team, _ := identityByEmail(t, db, "team@example.com")
	if err := db.DeleteAccountIdentityGuarded(ctx, "default", "work", team.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com", "sales@example.com", "team@example.com"}, true, at); err != nil {
		t.Fatal(err)
	}
	if _, n := identityByEmail(t, db, "team@example.com"); n != 0 {
		t.Fatal("deleted identity came back")
	}
	if state := sharedLinkState(t, db, "team@example.com"); state != SharedIdentityDeleted {
		t.Fatalf("team state = %q", state)
	}

	// Turned off by the user, it stays off.
	if err := db.SetSharedIdentityActive(ctx, "default", "work", support.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com", "sales@example.com", "team@example.com"}, true, at); err != nil {
		t.Fatal(err)
	}
	if state := sharedLinkState(t, db, "support@example.com"); state != SharedIdentityDisabled {
		t.Fatalf("support state = %q", state)
	}
}

func TestSharedMailboxRemovalPutsIdentityAside(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	both := []string{"support@example.com", "sales@example.com"}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", both, true, at); err != nil {
		t.Fatal(err)
	}

	// A listing that can't be trusted to be complete removes nothing.
	mailboxes, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", nil, false, at)
	if err != nil || mailboxes.Changed() {
		t.Fatalf("incomplete listing: %+v, %v", mailboxes, err)
	}

	mailboxes, identities, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com"}, true, at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(mailboxes.Removed) != 1 || mailboxes.Removed[0] != "sales@example.com" || len(identities.Deactivated) != 1 {
		t.Fatalf("removal: %+v %+v", mailboxes, identities)
	}
	if _, n := identityByEmail(t, db, "sales@example.com"); n != 1 {
		t.Fatal("identity of a removed mailbox was deleted")
	}
	if state := sharedLinkState(t, db, "sales@example.com"); state != SharedIdentityInactive {
		t.Fatalf("sales state = %q", state)
	}
	if state := sharedLinkState(t, db, "support@example.com"); state != SharedIdentityActive {
		t.Fatalf("support state = %q", state)
	}

	// Shared again, it comes back with the same identity.
	before, _ := identityByEmail(t, db, "sales@example.com")
	mailboxes, identities, err = db.ApplySharedMailboxDiscovery(ctx, "work", both, true, at.Add(2*time.Hour))
	if err != nil || len(mailboxes.Restored) != 1 || len(identities.Reactivated) != 1 {
		t.Fatalf("restore: %+v %+v %v", mailboxes, identities, err)
	}
	if after, n := identityByEmail(t, db, "sales@example.com"); n != 1 || after.ID != before.ID {
		t.Fatalf("restored identity = %+v (%d)", after, n)
	}
}

// Until the user chooses them, shared mailboxes get no From address.
func TestSharedMailboxDiscoveryMakesNoIdentityByDefault(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	if _, identities, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com"}, true, time.Now()); err != nil || identities.Changed() {
		t.Fatalf("identities = %+v, %v", identities, err)
	}
	if _, n := identityByEmail(t, db, "support@example.com"); n != 0 {
		t.Fatal("identity made without the user choosing it")
	}
}

func TestSharedMailboxFolderFindsFolderByRole(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "own-sent", AccountID: "work", RemoteID: "Sent Items", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "root", AccountID: "work", RemoteID: "Shared Folders/support@example.com", Name: "support@example.com", Role: "custom", SharedMailbox: "support@example.com", SharedRole: "root"},
		{ID: "support-sent", AccountID: "work", RemoteID: "Shared Folders/support@example.com/Gesendet", Name: "Gesendet", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "sent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id, remote, ok, err := db.SharedMailboxFolder(ctx, "work", "Support@example.com", "sent")
	if err != nil || !ok || id != "support-sent" || remote != "Shared Folders/support@example.com/Gesendet" {
		t.Fatalf("shared sent = %q %q %v %v", id, remote, ok, err)
	}
	if _, _, ok, _ := db.SharedMailboxFolder(ctx, "work", "support@example.com", "drafts"); ok {
		t.Fatal("found a Drafts the mailbox does not have")
	}
	if mailbox, _ := db.FolderSharedMailbox(ctx, "support-sent"); mailbox != "support@example.com" {
		t.Fatalf("folder mailbox = %q", mailbox)
	}
	if mailbox, _ := db.FolderSharedMailbox(ctx, "own-sent"); mailbox != "" {
		t.Fatalf("own folder mailbox = %q", mailbox)
	}
}

func TestSharedMailboxNamedByUserNameGetsNoIdentity(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	mailboxes, identities, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support", "sales@example.com"}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(mailboxes.Added) != 2 || len(identities.Created) != 1 || identities.Created[0] != "sales@example.com" {
		t.Fatalf("mailboxes %+v identities %+v", mailboxes, identities)
	}
}

func TestSentAndDraftsFolderForASharedSender(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "own-sent", AccountID: "work", RemoteID: "Sent Items", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "own-drafts", AccountID: "work", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: "support-sent", AccountID: "work", RemoteID: "Shared/support@example.com/Sent Items", Name: "Sent Items", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "sent"},
		{ID: "support-drafts", AccountID: "work", RemoteID: "Shared/support@example.com/Drafts", Name: "Drafts", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "drafts"},
		// A shared mailbox without a Drafts folder.
		{ID: "sales-sent", AccountID: "work", RemoteID: "Shared/sales@example.com/Sent", Name: "Sent", Role: "custom", Selectable: true, SharedMailbox: "sales@example.com", SharedRole: "sent"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com", "sales@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	check := func(name string, got func() (string, string, error), wantID string) {
		t.Helper()
		id, _, err := got()
		if err != nil || id != wantID {
			t.Errorf("%s = %q, %v; want %q", name, id, err, wantID)
		}
	}
	check("own Sent", func() (string, string, error) { return db.SentFolderFor(ctx, "work", "ana@example.com") }, "own-sent")
	check("support Sent", func() (string, string, error) { return db.SentFolderFor(ctx, "work", "Support@Example.com") }, "support-sent")
	check("support Drafts", func() (string, string, error) { return db.DraftsFolderFor(ctx, "work", "support@example.com") }, "support-drafts")
	// A shared mailbox without the folder never borrows the account's own,
	// where its other members wouldn't see the draft or the sent copy.
	var missing *SharedFolderMissingError
	if id, _, err := db.DraftsFolderFor(ctx, "work", "sales@example.com"); !errors.As(err, &missing) || id != "" || missing.Mailbox != "sales@example.com" || missing.Role != "drafts" {
		t.Errorf("sales Drafts = %q, %v; want its missing Drafts", id, err)
	}
	var provider string
	if err := db.Read().QueryRow(`SELECT provider FROM accounts WHERE id = 'work'`).Scan(&provider); err != nil {
		t.Fatal(err)
	}
	if missing != nil && missing.Choosable != (provider == "imap") {
		t.Errorf("sales Drafts choosable = %v on a %s account", missing.Choosable, provider)
	}

	// Once the mailbox is no longer shared, its Sent is not written to.
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"sales@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	check("removed support Sent", func() (string, string, error) { return db.SentFolderFor(ctx, "work", "support@example.com") }, "own-sent")

	// What the server said is kept on the identity.
	if err := db.RecordSharedSenderResult(ctx, "work", "sales@example.com", false, "550 5.7.1 not allowed"); err != nil {
		t.Fatal(err)
	}
	sales, _ := identityByEmail(t, db, "sales@example.com")
	if sales.SharedMailbox != "sales@example.com" || sales.SenderCheck != SenderCheckRejected || sales.SenderCheckMessage != "550 5.7.1 not allowed" {
		t.Fatalf("sales identity = %+v", sales)
	}
	if support, _ := identityByEmail(t, db, "support@example.com"); support.SharedState != SharedIdentityInactive || support.Usable() {
		t.Fatalf("support identity = %+v", support)
	}
}

// A sync that finds the same shared mailboxes as the last one, or none, as
// for most accounts, writes nothing; one after the user asked for a search
// records that it looked.
func TestSharedMailboxDiscoveryWritesNothingWhenNothingChanged(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	writes := func() int64 {
		t.Helper()
		var n int64
		if err := db.Write().QueryRowContext(ctx, `SELECT total_changes()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	for _, seen := range [][]string{nil, {"support@example.com"}} {
		account := "home"
		if seen != nil {
			account = "work"
		}
		if _, _, err := db.ApplySharedMailboxDiscovery(ctx, account, seen, true, at); err != nil {
			t.Fatal(err)
		}
		before := writes()
		for i := 1; i <= 3; i++ {
			if _, _, err := db.ApplySharedMailboxDiscovery(ctx, account, seen, true, at.Add(time.Duration(i)*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		if after := writes(); after != before {
			t.Fatalf("%s: unchanged syncs wrote %d rows", account, after-before)
		}
	}
	asked := at.Add(10 * time.Minute)
	if err := db.RequestSharedMailboxCheck(ctx, "home", asked); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "home", nil, true, asked.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if checked, ok, err := db.SharedMailboxesCheckedAt(ctx, "home"); err != nil || !ok || checked.Before(asked) {
		t.Fatalf("checked at %v (%v), %v; want after the request", checked, ok, err)
	}
}

// An identity the provider lists for a shared mailbox's address, as a JMAP
// server does, becomes the mailbox's own: the same identity, with its name,
// its signature and its being the account's default. The provider's next
// identity sync doesn't make it again.
func TestSharedMailboxIdentityTakesOverTheProvidersIdentity(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	reported := []models.Identity{
		{ProviderIdentityID: "p-support-1", Name: "Support desk", Email: "support@example.com"},
		{ProviderIdentityID: "p-support-2", Name: "Support (old)", Email: "support@example.com"},
	}
	if err := db.ReplaceProviderIdentities(ctx, "work", reported); err != nil {
		t.Fatal(err)
	}
	identities, err := db.ListAccountIdentitiesInternal(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(identities) != 1 || identities[0].ProviderIdentityID != "p-support-1" {
		t.Fatalf("provider identities = %+v", identities)
	}
	provider := identities[0]
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO signatures (id, user_id, name, text_body) VALUES ('sig-support', 'default', 'Support', 'The support team')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE account_identities SET signature_id = 'sig-support' WHERE id = ?`, provider.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET default_identity_id = ? WHERE id = 'work'`, provider.ID); err != nil {
		t.Fatal(err)
	}

	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com"}, true, time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceProviderIdentities(ctx, "work", reported); err != nil {
		t.Fatal(err)
	}

	support, n := identityByEmail(t, db, "support@example.com")
	if n != 1 || support.ID != provider.ID || support.Name != "Support desk" || support.SignatureID != "sig-support" || support.Source != models.IdentitySourceManual {
		t.Fatalf("support identities = %d, %+v; want the provider's %s kept", n, support, provider.ID)
	}
	if state := sharedLinkState(t, db, "support@example.com"); state != SharedIdentityActive {
		t.Fatalf("shared identity state = %q", state)
	}
	var defaultID string
	if err := db.Read().QueryRowContext(ctx, `SELECT default_identity_id FROM accounts WHERE id = 'work'`).Scan(&defaultID); err != nil || defaultID != provider.ID {
		t.Fatalf("default identity = %q, %v; want %s", defaultID, err, provider.ID)
	}
}

// Recording what the server said after a send doesn't wait for the write
// lock when there is nothing to change: for an address that is no shared
// mailbox's, and for one already recorded the same way. A new answer is
// still recorded.
func TestSharedSenderResultWritesOnlyChanges(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com"}, true, time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordSharedSenderResult(ctx, "work", "Support@Example.com", true, ""); err != nil {
		t.Fatal(err)
	}
	links, err := db.ListSharedMailboxIdentities(ctx, "work")
	if err != nil || len(links) != 1 || links[0].SenderCheck != SenderCheckAccepted {
		t.Fatalf("after the first accepted send: %+v, %v", links, err)
	}

	// Another writer holds the lock while two sends that change nothing
	// are recorded.
	held, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback()
	for _, address := range []string{"alex@example.com", "support@example.com"} {
		quick, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		err := db.RecordSharedSenderResult(quick, "work", address, true, "")
		cancel()
		if err != nil {
			t.Errorf("recording an accepted send from %s waited for the write lock: %v", address, err)
		}
	}
}

// A sync that finds the same shared mailboxes as last time, or none again,
// doesn't wait for the write lock; one that finds a new mailbox still
// records it.
func TestSharedMailboxDiscoveryWithNothingNewTakesNoWriteLock(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	for account, seen := range map[string][]string{"work": {"support@example.com"}, "home": nil} {
		if _, _, err := db.ApplySharedMailboxDiscovery(ctx, account, seen, true, at); err != nil {
			t.Fatal(err)
		}
	}

	held, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for account, seen := range map[string][]string{"work": {"support@example.com"}, "home": nil} {
		quick, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, _, err := db.ApplySharedMailboxDiscovery(quick, account, seen, true, at.Add(time.Hour))
		cancel()
		if err != nil {
			t.Errorf("%s: a sync with nothing new waited for the write lock: %v", account, err)
		}
	}
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}

	mailboxes, identities, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"support@example.com", "sales@example.com"}, true, at.Add(2*time.Hour))
	if err != nil || len(mailboxes.Added) != 1 || mailboxes.Added[0] != "sales@example.com" || len(identities.Created) != 1 {
		t.Fatalf("new mailbox: %+v %+v, %v", mailboxes, identities, err)
	}
	if _, n := identityByEmail(t, db, "sales@example.com"); n != 1 {
		t.Fatalf("sales identities = %d", n)
	}
}

// An imported profile turns an existing shared mailbox identity on or off,
// but leaves one no longer shared or deleted as it is, and refuses one of
// another user's accounts.
func TestImportSharedIdentityState(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	all := []string{"support@example.com", "sales@example.com", "events@example.com", "team@example.com"}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", all, true, at); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", all[:2], true, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{all[0], all[1], all[3]}, true, at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	team, _ := identityByEmail(t, db, "team@example.com")
	if err := db.DeleteAccountIdentityGuarded(ctx, "default", "work", team.ID, nil); err != nil {
		t.Fatal(err)
	}
	// The next sync notes the deletion.
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{all[0], all[1], all[3]}, true, at.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	set := func(email string, off bool) {
		t.Helper()
		var id string
		links, err := db.ListSharedMailboxIdentities(ctx, "work")
		if err != nil {
			t.Fatal(err)
		}
		for _, link := range links {
			if link.MailboxEmail == email {
				id = link.IdentityID
			}
		}
		if err := db.ImportSharedIdentityState(ctx, "default", "work", id, off); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
	}
	set("support@example.com", true)
	set("sales@example.com", true)
	set("sales@example.com", false)
	set("events@example.com", false)
	set("events@example.com", true)
	set("team@example.com", false)
	for email, want := range map[string]string{
		"support@example.com": SharedIdentityDisabled,
		"sales@example.com":   SharedIdentityActive,
		"events@example.com":  SharedIdentityInactive,
		"team@example.com":    SharedIdentityDeleted,
	} {
		if got := sharedLinkState(t, db, email); got != want {
			t.Errorf("%s = %q, want %q", email, got, want)
		}
	}
	support, _ := identityByEmail(t, db, "support@example.com")
	if err := db.ImportSharedIdentityState(ctx, "someone-else", "work", support.ID, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another user's identity: %v", err)
	}
}

// A shared mailbox and its identity brought in by a profile, that a full
// listing of the server's shared mailboxes doesn't include, are put aside
// like any other no longer shared, not offered for good; an incomplete
// listing changes nothing, and a later listing brings them back.
func TestImportedSharedMailboxNeverListedIsPutAside(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	sharedIdentitiesOn(t, db)
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	if err := db.PresetSharedMailboxes(ctx, "work", map[string]bool{"support@example.com": true}); err != nil {
		t.Fatal(err)
	}
	identity, err := db.ImportSharedMailboxIdentity(ctx, "default", models.Identity{AccountID: "work", Name: "Support", Email: "support@example.com"}, "support@example.com", false)
	if err != nil {
		t.Fatal(err)
	}
	mailboxState := func() string {
		t.Helper()
		var state string
		if err := db.Read().QueryRow(`SELECT state FROM shared_mailboxes WHERE account_id = 'work' AND email = 'support@example.com'`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}

	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"sales@example.com"}, false, at); err != nil {
		t.Fatal(err)
	}
	if mailboxState() != SharedMailboxActive || sharedLinkState(t, db, "support@example.com") != SharedIdentityActive {
		t.Fatal("an incomplete listing put the imported mailbox aside")
	}

	mailboxes, identities, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"sales@example.com"}, true, at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(mailboxes.Removed) != 1 || mailboxes.Removed[0] != "support@example.com" || mailboxState() != SharedMailboxRemoved {
		t.Fatalf("full listing without it: %+v, state %s", mailboxes, mailboxState())
	}
	if state := sharedLinkState(t, db, "support@example.com"); state != SharedIdentityInactive || len(identities.Deactivated) != 1 {
		t.Fatalf("its identity = %s, %+v", state, identities)
	}

	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "work", []string{"sales@example.com", "support@example.com"}, true, at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if mailboxState() != SharedMailboxActive || sharedLinkState(t, db, "support@example.com") != SharedIdentityActive {
		t.Fatal("listed later, it did not come back")
	}
	if back, n := identityByEmail(t, db, "support@example.com"); n != 1 || back.ID != identity.ID {
		t.Fatalf("identity after coming back = %+v (%d)", back, n)
	}
}
